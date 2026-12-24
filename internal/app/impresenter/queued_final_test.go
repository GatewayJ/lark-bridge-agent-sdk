package impresenter

import (
	"context"
	"strings"
	"testing"

	"github.com/GatewayJ/lark-bridge-agent-sdk/internal/app/cardrender"
	agentport "github.com/GatewayJ/lark-bridge-agent-sdk/internal/ports/agent"
)

func TestProgressFailureWithQueuedFinal(t *testing.T) {
	for _, mode := range []ReplyMode{ReplyMarkdown, ReplyCard} {
		t.Run(string(mode), func(t *testing.T) {
			ch := &fakeChannel{}
			events := make(chan agentport.AgentEvent, 4)
			events <- toolUseEvent("tool-1", "Bash")
			events <- toolResultEvent("tool-1", "output")
			events <- textEvent("answer")
			events <- agentport.AgentEvent{Type: agentport.EventDone}
			close(events)
			resume := make(chan struct{})
			close(resume)
			notices := 0
			_, err := Present(context.Background(), Input{
				Run: fallbackFinalRun{events}, Channel: ch, ChatID: "chat", ReplyMode: mode,
				DeferUntilDone: true, FinalAnswerOnly: true, ResumeProgress: resume,
				OnResumeProgress: func(context.Context) { notices++ },
			})
			if err != nil {
				t.Fatal(err)
			}
			if notices != 1 || len(ch.cards)+len(ch.messages) != 1 || len(ch.updates)+len(ch.messageUpdates) != 0 {
				t.Fatalf("notices=%d outbound=%#v", notices, ch)
			}
			var body string
			if mode == ReplyMarkdown {
				body = ch.messages[0].Content.Markdown
			} else {
				body = mustCardBody(ch.cards[0].Card)
			}
			if !strings.Contains(body, "answer") || strings.Contains(body, "Bash") {
				t.Fatalf("final reply=%s", body)
			}
		})
	}
}

func TestProgressCardRetainsOnlyCurrentSegment(t *testing.T) {
	ch := &fakeChannel{}
	input := Input{Channel: ch, ChatID: "chat", ReplyMode: ReplyCard, CardRollover: CardRolloverPolicy{MaxUpdates: 1}}
	var card progressCard
	state := cardrender.NewRunState(cardrender.RunStateInput{})
	for _, content := range []string{"first", "first two", "first two three", "first two three four"} {
		state.Blocks = []cardrender.Block{{Kind: cardrender.BlockText, Phase: cardrender.TextCommentary, Content: content}}
		if err := card.publish(context.Background(), input, state); err != nil {
			t.Fatal(err)
		}
	}
	if len(ch.cards) != 2 || len(ch.updates) != 3 {
		t.Fatalf("cards=%d updates=%d", len(ch.cards), len(ch.updates))
	}
	if last := mustCardBody(ch.updates[2].Card); strings.Contains(last, "first") || !strings.Contains(last, "three four") {
		t.Fatalf("unexpected card content: %s", last)
	}
}
