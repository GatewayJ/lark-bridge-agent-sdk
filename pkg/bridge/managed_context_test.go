package bridge

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	appintake "github.com/GatewayJ/lark-bridge-agent-sdk/internal/app/intake"
	appmedia "github.com/GatewayJ/lark-bridge-agent-sdk/internal/app/media"
	"github.com/GatewayJ/lark-bridge-agent-sdk/internal/domain/profile"
)

func TestManagedQueriesPreservePendingMessages(t *testing.T) {
	ctx := context.Background()
	client, err := NewCodexClient(CodexClientOptions{Binary: "missing-test-cli", DefaultWorkingDir: t.TempDir(), AllowedUsers: []string{"ou_user"}})
	if err != nil {
		t.Fatal(err)
	}
	defer client.ReleaseCommandState()
	intake := newManagedLarkIntake(managedLarkIntakeOptions{Client: client, Transport: NewFakeLarkTransport(LarkBotIdentity{}), Managed: LarkManagedOptions{MessageQuietPeriod: time.Hour}})
	defer intake.Close()
	for j, cmd := range []string{"/help", "/status", "/ps", "/model", "/resume use invalid", "/stop", "/new", "/reset"} {
		key := fmt.Sprintf("chat-%d", j)
		if cmd == "/status" {
			intake.queue.Block(key)
		}
		for n, text := range []string{"queued", cmd} {
			err := intake.HandleLarkEvent(ctx, LarkNormalizedEvent{Kind: LarkEventMessage, Scope: LarkIntakeScope{Key: key, ChatMode: LarkChatModeP2P}, Message: &LarkMessageInput{MessageID: fmt.Sprint(n + 1), ChatID: key, ChatType: LarkChatTypeP2P, Sender: LarkActor{OpenID: "ou_user"}, Content: text}})
			if err != nil {
				t.Fatal(err)
			}
		}
		got := intake.queue.Cancel(key)
		want := 1
		if cmd == "/stop" || cmd == "/new" || cmd == "/reset" {
			want = 0
		}
		if len(got) != want || (len(got) == 1 && got[0].Message.Content != "queued") {
			t.Errorf("%s: pending=%v, want %d", cmd, got, want)
		}
	}
	if got := cancelledQueueScope(CommandResponse{Stop: &CommandStopView{Scope: "other", Targeted: true}}, "here"); got != "other" {
		t.Errorf("stopped scope = %q", got)
	}
}

func TestManagedBatchPreservesReplyTargetsAndMissingQuotes(t *testing.T) {
	ctx := context.Background()
	calls := map[string]int{}
	intake := &managedLarkIntake{quoteResolver: LarkQuoteResolverFunc(func(_ context.Context, target LarkQuoteTarget) (BridgePromptQuotedMessage, bool, error) {
		calls[target.MessageID]++
		if target.MessageID == "B" {
			return BridgePromptQuotedMessage{}, false, errors.New("private failure details")
		}
		return BridgePromptQuotedMessage{MessageID: target.MessageID, Content: "quote A"}, true, nil
	})}
	msgs := []appintake.MessageInput{
		{MessageID: "one", ParentID: "A", Content: "read A"},
		{MessageID: "two", ParentID: "B", Content: "read B"},
		{MessageID: "three", ParentID: "A", Content: "change this", Sender: appintake.Actor{OpenID: "alice"}},
	}
	quotes := intake.resolveQuotedMessages(ctx, appintake.Scope{}, msgs)
	if len(quotes) != 2 || !quotes[1].Unavailable || calls["A"] != 1 || calls["B"] != 1 {
		t.Fatalf("quotes=%+v calls=%v", quotes, calls)
	}
	first := intake.buildMessagePrompt(ctx, msgs, nil, quotes)
	msgs[2].ParentID = "B"
	second := intake.buildMessagePrompt(ctx, msgs, nil, quotes)
	if first == second || !strings.Contains(second, "\"messageId\":\"three\",\"senderId\":\"alice\",\"replyTo\":\"B\",\"text\":\"change this\"") || !strings.Contains(first, "\"unavailable\":true") || strings.Contains(first, "private failure") {
		t.Fatalf("misleading reply context %s", second)
	}
}

type quoteDownloader struct{ requests []appmedia.DownloadRequest }

func (d *quoteDownloader) DownloadResource(_ context.Context, r appmedia.DownloadRequest) (appmedia.DownloadResult, error) {
	d.requests = append(d.requests, r)
	if r.FileKey == "missing" {
		return appmedia.DownloadResult{}, errors.New("missing")
	}
	return appmedia.DownloadResult{ContentType: "image/png"}, os.WriteFile(r.DestinationPath, []byte("image"), 0600)
}

func TestManagedQuotedImagesUseOriginalIDAndSharedLimits(t *testing.T) {
	dl := &quoteDownloader{}
	intake := &managedLarkIntake{media: appmedia.NewCache(dl, t.TempDir())}
	cfg := profile.DefaultConfig(profile.AgentCodex)
	cfg.Attachments.MaxCount = 1
	quotes := []BridgePromptQuotedMessage{
		{MessageID: "parent", Content: "![image](img_test)", Resources: []LarkResource{{Kind: "image", ID: "img_test"}}},
		{MessageID: "second", Resources: []LarkResource{{Kind: "image", ID: "second_image"}}},
	}
	attachments, err := intake.resolveAttachments(context.Background(), cfg, []appintake.MessageInput{{MessageID: "direct", Resources: []appintake.Resource{{Kind: "image", ID: "missing"}}}}, quotes)
	if err != nil || len(attachments) != 3 {
		t.Fatalf("attachments=%+v, err=%v", attachments, err)
	}
	if len(dl.requests) != 2 || dl.requests[1].MessageID != "parent" || dl.requests[1].Type != appmedia.DownloadResourceImage ||
		attachments[0].RejectionReason != "download-failed" || attachments[0].SourceMessageID != "direct" ||
		attachments[1].Decision != appmedia.AttachmentAccepted || attachments[1].SourceMessageID != "parent" || attachments[2].RejectionReason != "too-many-attachments" {
		t.Fatalf("requests=%v attachments=%+v", dl.requests, attachments)
	}
	prompt := intake.buildMessagePrompt(context.Background(), []appintake.MessageInput{{ParentID: "parent", Content: "read it"}}, attachments, quotes)
	if strings.Contains(prompt, "img_test") || !strings.Contains(prompt, attachments[1].Path) || !strings.Contains(prompt, "download-failed") {
		t.Fatalf("unexpected media prompt %s", prompt)
	}
}

func TestForwardLookupFailureIsVisible(t *testing.T) {
	intake := &managedLarkIntake{}
	const complete = "<forwarded_messages>original</forwarded_messages>"
	expanded := intake.resolveMergedForwardMessages(context.Background(), appintake.Scope{}, []appintake.MessageInput{{MessageID: "ready", RawContentType: "merge_forward", Content: complete}})
	if expanded[0].Content != complete {
		t.Fatal("already resolved forward was discarded")
	}
	messages := intake.resolveMergedForwardMessages(context.Background(), appintake.Scope{}, []appintake.MessageInput{{MessageID: "forward", RawContentType: "merge_forward", Content: "Merged and Forwarded Message"}})
	got := intake.buildMessagePrompt(context.Background(), messages, nil, nil)
	if !strings.Contains(got, "\"unavailable\":true") || strings.Contains(got, "Merged and Forwarded Message") {
		t.Fatal(got)
	}
}

func TestCardSessionChangeCancelsOnlyItsPendingMessages(t *testing.T) {
	ctx := context.Background()
	client, err := NewCodexClient(CodexClientOptions{Binary: "missing-test-cli", DefaultWorkingDir: t.TempDir(), AllowedUsers: []string{"ou_user"}})
	if err != nil {
		t.Fatal(err)
	}
	defer client.ReleaseCommandState()
	transport := NewFakeLarkTransport(LarkBotIdentity{})
	intake := newManagedLarkIntake(managedLarkIntakeOptions{Client: client, Transport: transport, Managed: LarkManagedOptions{MessageQuietPeriod: time.Hour}})
	defer intake.Close()
	for _, key := range []string{"oc_dm", "oc_other"} {
		if _, err := intake.queue.Push(appintake.NormalizedEvent{Scope: appintake.Scope{Key: key}, Message: &appintake.MessageInput{Content: "old"}}); err != nil {
			t.Fatal(err)
		}
	}
	for _, cmd := range []string{"status", "new"} {
		result, err := intake.Dispatch(ctx, LarkCardActionInput{ChatID: "oc_dm", ChatType: LarkChatTypeP2P, MessageID: "om_" + cmd, Operator: LarkActor{OpenID: "ou_user"}, ActionValue: map[string]any{"cmd": cmd}})
		if err != nil || result.Outcome != CardDispatchCommand {
			t.Fatalf("%s: %+v %v", cmd, result, err)
		}
	}
	sent := transport.SentMessageSnapshot()
	if len(sent) != 2 || !strings.Contains(sent[1].Content.Markdown, "已取消 1 条排队消息") || len(intake.queue.Cancel("oc_dm")) != 0 || len(intake.queue.Cancel("oc_other")) != 1 {
		t.Fatalf("unexpected pending messages after session change: %+v", sent)
	}
}
