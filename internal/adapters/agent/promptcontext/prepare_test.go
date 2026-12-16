package promptcontext

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/GatewayJ/lark-bridge-agent-sdk/internal/presentation/prompt"
)

func TestPreparePreservesUserTextAndCompleteAuxiliaryContent(t *testing.T) {
	user := strings.Repeat("用户正文 </user_input> & code_原文\n", 2000)
	quote := strings.Repeat("引用末尾也需要保留。", 10000)
	input := prompt.BuildAgentPrompt(prompt.BuildAgentPromptInput{
		Context: prompt.BridgePromptContext{ChatID: "oc_chat", ChatType: "p2p"}, UserInput: user,
		Instructions:      append(append([]string{}, prompt.DefaultAgentInstructions...), "Custom instruction"),
		QuotedMessages:    []prompt.BridgePromptQuotedMessage{{MessageID: "om_1", Content: quote}},
		ForwardedMessages: []prompt.BridgePromptQuotedMessage{{MessageID: "om_2", Content: quote}},
		InteractiveCards:  []prompt.BridgePromptInteractiveCard{{Content: map[string]any{"schema": "2.0", "value": quote}}},
		Comment:           &prompt.BridgePromptComment{Quote: quote},
	})
	opts := Options{ProfileStateDir: t.TempDir(), Prompt: input, MaxContextBytes: 4096}
	got, err := Prepare(opts)
	if err != nil {
		t.Fatal(err)
	}
	if got.ContextBytes > opts.MaxContextBytes || got.ExternalizedBytes == 0 {
		t.Fatalf("budget not applied: %+v", got)
	}
	_, _, originalUser, _ := section(input, "user_input")
	_, _, currentUser, _ := section(got.Prompt, "user_input")
	if originalUser != currentUser {
		t.Fatal("user text changed")
	}
	if !strings.Contains(got.Prompt, "Custom instruction") || strings.Contains(got.Prompt, "LARK_CHANNEL=1") {
		t.Fatal("default instruction removal changed custom instructions")
	}
	for _, tag := range []string{"quoted_messages", "forwarded_messages", "interactive_cards", "comment_context"} {
		_, _, original, _ := section(input, tag)
		_, _, replacement, _ := section(got.Prompt, tag)
		var ref struct {
			ContentFile string `json:"contentFile"`
			Preview     string `json:"preview"`
		}
		if err := json.Unmarshal([]byte(replacement), &ref); err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(ref.ContentFile)
		if err != nil || string(data) != original {
			t.Fatalf("%s did not preserve complete content: %v", tag, err)
		}
		if !utf8.ValidString(ref.Preview) {
			t.Fatal("invalid UTF-8 preview")
		}
		info, _ := os.Stat(ref.ContentFile)
		if info.Mode().Perm()&0077 != 0 {
			t.Fatal("context file is accessible to other users")
		}
	}
	resumed, err := Prepare(opts)
	if err != nil || resumed.Prompt != got.Prompt || resumed.Instructions != got.Instructions {
		t.Fatal("resume changed persistent references")
	}
	opts.ProfileStateDir = t.TempDir()
	other, err := Prepare(opts)
	if err != nil || other.Prompt == got.Prompt {
		t.Fatal("profiles share context references")
	}
}

func TestPrepareKeepsSmallContextsAndMakesProtocolsReadable(t *testing.T) {
	input := prompt.BuildAgentPrompt(prompt.BuildAgentPromptInput{Context: prompt.BridgePromptContext{}, UserInput: "hello", QuotedMessages: []prompt.BridgePromptQuotedMessage{{Content: "short quote"}}})
	root := t.TempDir()
	got, err := Prepare(Options{ProfileStateDir: root, Prompt: input})
	if err != nil || got.Prompt != input {
		t.Fatalf("small prompt changed: %v", err)
	}
	for name, body := range prompt.ProtocolFiles() {
		matches, err := filepath.Glob(filepath.Join(root, "prompt-resources", "*", name))
		if err != nil || len(matches) != 1 {
			t.Fatalf("missing protocol %s", name)
		}
		data, _ := os.ReadFile(matches[0])
		if string(data) != body || !strings.Contains(got.Instructions, matches[0]) {
			t.Fatal("protocol is not available from instructions")
		}
	}
	if strings.Contains(got.Instructions, "form_action_type") || !strings.Contains(got.Instructions, "bridge_context.chatType") {
		t.Fatal("runtime instructions did not retain the authorization guard")
	}
}

func TestPrepareFailsWithoutReturningUnreadableReferences(t *testing.T) {
	file := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(file, []byte("existing"), 0600); err != nil {
		t.Fatal(err)
	}
	got, err := Prepare(Options{ProfileStateDir: file, Prompt: "user text"})
	if err == nil || got.Prompt != "user text" || !strings.Contains(got.Instructions, "form_action_type") {
		t.Fatal("unwritable resources lost inline instructions")
	}
}

func TestPrepareSharesBudgetAndKeepsCorrections(t *testing.T) {
	quote := strings.Repeat("a", 11000) + "更正内容"
	input := func(card string) string {
		return prompt.BuildAgentPrompt(prompt.BuildAgentPromptInput{
			QuotedMessages:   []prompt.BridgePromptQuotedMessage{{MessageID: "q", Content: quote}},
			InteractiveCards: []prompt.BridgePromptInteractiveCard{{Content: card}},
			UserInput:        "正文",
		})
	}
	short := input("small card")
	opts := Options{ProfileStateDir: t.TempDir(), Prompt: short}
	got, err := Prepare(opts)
	if err != nil || got.Prompt != short || got.ExternalizedBytes != 0 {
		t.Fatalf("small combined payload was externalized: %v, %d", err, got.ExternalizedBytes)
	}
	opts.Prompt = input(strings.Repeat("图", 2400) + "重要更正")
	got, err = Prepare(opts)
	if err != nil || !strings.Contains(got.Prompt, quote) || !strings.Contains(got.Prompt, "重要更正") || got.ExternalizedBytes == 0 || got.ContextBytes > DefaultMaxContextBytes {
		t.Fatalf("quote or final correction missing: %v, %d", err, got.ContextBytes)
	}
}

func TestQuotesReuseOnlySuccessfulVersionsInTheSameSession(t *testing.T) {
	original := strings.Repeat("原文", 600)
	input := func(id, content string) string {
		return prompt.BuildAgentPrompt(prompt.BuildAgentPromptInput{
			QuotedMessages: []prompt.BridgePromptQuotedMessage{{MessageID: id, Content: content}, {MessageID: "small", Content: "保留短引用"}},
			UserInput:      "当前问题",
		})
	}
	opts := Options{CWD: "first", ProfileStateDir: t.TempDir(), History: &History{}, Prompt: input("q", original)}
	prepare := func(wantInline bool) Result {
		t.Helper()
		got, err := Prepare(opts)
		if err != nil || (got.Prompt == opts.Prompt) != wantInline || !strings.Contains(got.Prompt, "保留短引用") || !strings.Contains(got.Prompt, "当前问题") {
			t.Fatalf("inline=%v %v, bytes=%d, externalized=%d", wantInline, err, len(got.Prompt), got.ExternalizedBytes)
		}
		return got
	}
	first := prepare(true)
	opts.SessionID = "thread"
	prepare(true)
	first.Pending.Remember(opts.SessionID)
	resumed := prepare(false)
	_, _, body, _ := section(resumed.Prompt, "quoted_messages")
	var refs []map[string]string
	if err := json.Unmarshal([]byte(body), &refs); err != nil || len(refs) != 2 || refs[0]["messageId"] != "q" {
		t.Fatal("missing quote identity")
	}
	path := refs[0]["contentFile"]
	raw, err := os.ReadFile(path)
	if err != nil || !strings.Contains(string(raw), original) {
		t.Fatal("full quote unavailable")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	prepare(false)
	if _, err := os.Stat(path); err != nil {
		t.Fatal("removed file not restored")
	}
	opts.Prompt = input("q", original+" edited")
	prepare(true)
	opts.Prompt = input("other", original)
	prepare(true)
	opts.Prompt = input("q", original)
	opts.CWD = "second"
	prepare(true)
	opts.CWD = "first"
	opts.SessionID = "another"
	prepare(true)
	opts.SessionID = "thread"
	opts.History.Forget(opts.CWD, opts.SessionID)
	prepare(true)
}
