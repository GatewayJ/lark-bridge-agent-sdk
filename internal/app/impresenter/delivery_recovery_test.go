package impresenter

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/GatewayJ/lark-bridge-agent-sdk/internal/app/cardrender"
)

type slowMarkdownEdit struct {
	fakeChannel
	edits int
}

func (c *slowMarkdownEdit) UpdateMessage(ctx context.Context, _ UpdateMessageRequest) error {
	c.edits++
	<-ctx.Done()
	return ctx.Err()
}

func (c *slowMarkdownEdit) SendMessage(ctx context.Context, req SendMessageRequest) (SendMessageResult, error) {
	if err := ctx.Err(); err != nil {
		return SendMessageResult{}, err
	}
	return c.fakeChannel.SendMessage(ctx, req)
}

func TestFinalMarkdownReservesTimeForUnpublishedContent(t *testing.T) {
	channel := &slowMarkdownEdit{}
	input := Input{Channel: channel, ReplyMode: ReplyMarkdown}
	state := cardrender.NewRunState(cardrender.RunStateInput{})
	state.Blocks = []cardrender.Block{{Kind: cardrender.BlockText, Content: "visible"}}
	stream := &markdownStreamState{messageID: "old", published: state}
	state.Status = cardrender.StatusSucceeded
	state.Blocks = []cardrender.Block{{Kind: cardrender.BlockText, Content: "visible answer"}}
	ctx, cancel := context.WithTimeout(context.Background(), 600*time.Millisecond)
	defer cancel()
	if err := sendFinal(ctx, input, state, "", stream, false); err != nil {
		t.Fatal(err)
	}
	if channel.edits != 2 || len(channel.messages) != 1 || strings.TrimSpace(channel.messages[0].Content.Markdown) != "answer" {
		t.Fatalf("edits=%d, messages=%+v", channel.edits, channel.messages)
	}
}

type failedProgressEdit struct {
	fakeChannel
	edits int
}

func (c *failedProgressEdit) UpdateMessage(ctx context.Context, req UpdateMessageRequest) error {
	c.edits++
	if c.edits == 1 {
		return errors.New("temporary update failure")
	}
	return c.fakeChannel.UpdateMessage(ctx, req)
}

func (c *failedProgressEdit) UpdateCard(ctx context.Context, req UpdateCardRequest) error {
	c.edits++
	if c.edits == 1 {
		return errors.New("temporary update failure")
	}
	return c.fakeChannel.UpdateCard(ctx, req)
}

func TestFailedProgressUpdateStillClearsRunningStatus(t *testing.T) {
	for _, mode := range []ReplyMode{ReplyCard, ReplyMarkdown} {
		t.Run(string(mode), func(t *testing.T) {
			channel := &failedProgressEdit{}
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			visible, failed, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
			p := startLiveProgress(ctx, Input{
				Channel: channel, ReplyMode: mode, StreamThrottle: time.Nanosecond,
				StartProgressTask: func(fn func()) bool {
					go func() { defer close(done); fn() }()
					return true
				},
				OnProgressStarted: func(context.Context) { close(visible) },
				OnProgressError:   func(context.Context, error) { close(failed) },
			})
			state := cardrender.Reduce(cardrender.NewRunState(cardrender.RunStateInput{}), cardrender.Event{Type: cardrender.EventSystem})
			p.update(state)
			select {
			case <-visible:
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			text := "progress"
			state = cardrender.Reduce(state, cardrender.Event{Type: cardrender.EventText, Phase: cardrender.TextCommentary, Delta: &text})
			p.update(state)
			select {
			case <-failed:
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			p.finish(cardrender.FinalizeIfRunning(state))
			select {
			case <-done:
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			if channel.edits != 2 || len(channel.updates)+len(channel.messageUpdates) != 1 || len(channel.cards)+len(channel.messages) != 1 {
				t.Fatalf("failed to settle existing progress: %+v", channel)
			}
			var body string
			if mode == ReplyCard {
				body = mustCardBody(channel.updates[0].Card)
			} else {
				body = channel.messageUpdates[0].Content.Markdown
			}
			if !strings.Contains(body, "progress") || strings.Contains(body, "正在输出") || strings.Contains(body, "正在思考") {
				t.Fatalf("progress after completion: %s", body)
			}
		})
	}
}
