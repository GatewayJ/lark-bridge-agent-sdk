package bridge

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	appcot "github.com/GatewayJ/lark-bridge-agent-sdk/internal/app/cotpresenter"
	appimpresenter "github.com/GatewayJ/lark-bridge-agent-sdk/internal/app/impresenter"
	agentport "github.com/GatewayJ/lark-bridge-agent-sdk/internal/ports/agent"
)

type stalledDelivery struct {
	*FakeLarkTransport
	stage            string
	entered, stopped chan struct{}
}

func (s *stalledDelivery) block(ctx context.Context) error {
	close(s.entered)
	<-ctx.Done()
	close(s.stopped)
	return ctx.Err()
}
func (s *stalledDelivery) CreateMessageCOT(ctx context.Context, _ appcot.CreateRequest) (appcot.Ref, error) {
	if s.stage == "create" {
		return appcot.Ref{}, s.block(ctx)
	}
	return appcot.Ref{}, errors.New("unavailable")
}
func (s *stalledDelivery) UpdateMessageCOT(context.Context, appcot.UpdateRequest) error { return nil }
func (s *stalledDelivery) CompleteMessageCOT(context.Context, appcot.CompleteRequest) error {
	return nil
}
func (s *stalledDelivery) SendMessage(ctx context.Context, req LarkSendMessageRequest) (LarkSendResult, error) {
	if req.Options.Metadata["finalDelivery"] == true {
		if deadline, ok := ctx.Deadline(); !ok || time.Until(deadline) > 30*time.Second || ctx.Err() != nil {
			return LarkSendResult{}, errors.New("missing final delivery deadline")
		}
		return s.FakeLarkTransport.SendMessage(ctx, req)
	}
	if s.stage == "progress" || s.stage == "notice" && strings.Contains(req.Content.Markdown, "已恢复普通消息展示") {
		return LarkSendResult{}, s.block(ctx)
	}
	return s.FakeLarkTransport.SendMessage(ctx, req)
}
func TestManagedFinalBypassesStalledProgress(t *testing.T) {
	for _, stage := range []string{"create", "progress", "notice"} {
		t.Run(stage, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			tr := &stalledDelivery{FakeLarkTransport: NewFakeLarkTransport(LarkBotIdentity{}), stage: stage, entered: make(chan struct{}), stopped: make(chan struct{})}
			intake := &managedLarkIntake{transport: tr, cotClient: tr}
			events := make(chan agentport.AgentEvent, 600)
			finished := make(chan error, 1)
			go func() {
				_, err := intake.presentRun(ctx, managedPresentInput{Run: presenterEventRun{events: events}, ChatID: "room", ReplyMode: appimpresenter.ReplyMarkdown, COTMessages: appcot.ModeDetailed, RunID: "run"})
				finished <- err
			}()
			select {
			case <-tr.entered:
			case <-ctx.Done():
				t.Fatal("request never started")
			}
			for i := 0; i < 500; i++ {
				events <- agentport.AgentEvent{Type: agentport.EventUsage}
			}
			answer := "final answer"
			events <- agentport.AgentEvent{Type: agentport.EventText, Phase: agentport.TextFinalAnswer, Delta: &answer}
			events <- agentport.AgentEvent{Type: agentport.EventDone}
			close(events)
			select {
			case err := <-finished:
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(time.Second):
				t.Fatal("progress blocked final delivery")
			}
			select {
			case <-tr.stopped:
			case <-time.After(time.Second):
				t.Fatal("stale request not cancelled")
			}
			intake.lifecycleWG.Wait()
			sent := tr.SentMessageSnapshot()
			want := 1
			if stage == "notice" {
				want = 2
			}
			if len(sent) != want || sent[len(sent)-1].Content.Markdown != answer {
				t.Fatalf("messages=%#v", sent)
			}
		})
	}
}

func TestManagedCOTQueueOverflowCancelsCreateAndPreservesFinal(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	tr := &stalledDelivery{FakeLarkTransport: NewFakeLarkTransport(LarkBotIdentity{}), stage: "create", entered: make(chan struct{}), stopped: make(chan struct{})}
	intake := &managedLarkIntake{transport: tr, cotClient: tr}
	events := make(chan agentport.AgentEvent, 600)
	finished := make(chan error, 1)
	go func() {
		_, err := intake.presentRun(ctx, managedPresentInput{Run: presenterEventRun{events: events}, ChatID: "room", ReplyMode: appimpresenter.ReplyMarkdown, COTMessages: appcot.ModeDetailed, RunID: "run"})
		finished <- err
	}()
	select {
	case <-tr.entered:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	delta := "progress"
	for i := 0; i < 500; i++ {
		events <- agentport.AgentEvent{Type: agentport.EventThinking, Delta: &delta}
	}
	select {
	case <-tr.stopped:
	case <-time.After(time.Second):
		t.Fatal("overflow left the create request running")
	}
	waitForCondition(t, time.Second, func() bool { return len(tr.SentMessageSnapshot()) >= 2 })
	answer := "final answer"
	events <- agentport.AgentEvent{Type: agentport.EventText, Phase: agentport.TextFinalAnswer, Delta: &answer}
	events <- agentport.AgentEvent{Type: agentport.EventDone}
	close(events)
	if err := <-finished; err != nil {
		t.Fatal(err)
	}
	intake.lifecycleWG.Wait()
	sent := tr.SentMessageSnapshot()
	if len(sent) != 3 || !strings.Contains(sent[1].Content.Markdown, "已恢复普通消息展示") || sent[2].Content.Markdown != answer {
		t.Fatalf("unexpected delivery after overflow: %d messages", len(sent))
	}
}
