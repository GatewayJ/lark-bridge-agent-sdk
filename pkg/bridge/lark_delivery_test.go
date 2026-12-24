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
			t.Parallel()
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
			wait := time.Second
			if stage == "create" {
				wait = 4 * time.Second
			}
			select {
			case <-tr.stopped:
			case <-time.After(wait):
				t.Fatal("request exceeded its deadline")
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

func TestManagedCOTQueueOverflowRestoresProgressAndPreservesFinal(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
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
	waitForCondition(t, time.Second, func() bool { return len(tr.SentMessageSnapshot()) >= 2 })
	answer := "final answer"
	events <- agentport.AgentEvent{Type: agentport.EventText, Phase: agentport.TextFinalAnswer, Delta: &answer}
	events <- agentport.AgentEvent{Type: agentport.EventDone}
	close(events)
	if err := <-finished; err != nil {
		t.Fatal(err)
	}
	select {
	case <-tr.stopped:
	case <-time.After(4 * time.Second):
		t.Fatal("overflow left the create request running")
	}
	intake.lifecycleWG.Wait()
	sent := tr.SentMessageSnapshot()
	if len(sent) != 3 || !strings.Contains(sent[1].Content.Markdown, "已恢复普通消息展示") || sent[2].Content.Markdown != answer {
		t.Fatalf("unexpected delivery after overflow: %d messages", len(sent))
	}
}

type delayedCreate struct {
	*FakeLarkTransport
	accepted, reply chan struct{}
	completed       chan appcot.CompleteRequest
	updates         int
}

func (d *delayedCreate) CreateMessageCOT(ctx context.Context, _ appcot.CreateRequest) (appcot.Ref, error) {
	close(d.accepted)
	select {
	case <-d.reply:
		return appcot.Ref{COTID: "late", MessageID: "message"}, ctx.Err()
	case <-ctx.Done():
		return appcot.Ref{}, ctx.Err()
	}
}

func (d *delayedCreate) UpdateMessageCOT(context.Context, appcot.UpdateRequest) error {
	d.updates++
	return nil
}

func (d *delayedCreate) CompleteMessageCOT(ctx context.Context, req appcot.CompleteRequest) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	d.completed <- req
	return nil
}

func TestManagedClosesLateCOTWithoutHoldingFinal(t *testing.T) {
	for _, failed := range []bool{false, true} {
		t.Run(map[bool]string{false: "done", true: "error"}[failed], func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			tr := &delayedCreate{FakeLarkTransport: NewFakeLarkTransport(LarkBotIdentity{}), accepted: make(chan struct{}), reply: make(chan struct{}), completed: make(chan appcot.CompleteRequest, 2)}
			i := &managedLarkIntake{transport: tr, cotClient: tr}
			events := make(chan agentport.AgentEvent, 2)
			finished := make(chan error, 1)
			go func() {
				_, err := i.presentRun(ctx, managedPresentInput{Run: presenterEventRun{events: events}, ChatID: "room", ReplyMode: appimpresenter.ReplyMarkdown, COTMessages: appcot.ModeDetailed, RunID: "run"})
				finished <- err
			}()
			select {
			case <-tr.accepted:
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			text := "answer"
			reason := "done"
			if failed {
				reason = "error"
				events <- agentport.AgentEvent{Type: agentport.EventError, Message: &text}
			} else {
				events <- agentport.AgentEvent{Type: agentport.EventText, Phase: agentport.TextFinalAnswer, Delta: &text}
				events <- agentport.AgentEvent{Type: agentport.EventDone}
			}
			close(events)
			select {
			case err := <-finished:
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(time.Second):
				t.Fatal("final delivery waited for the create response")
			}
			if sent := tr.SentMessageSnapshot(); len(sent) != 1 || sent[0].Options.Metadata["finalDelivery"] != true {
				t.Fatalf("sent=%+v", sent)
			}
			close(tr.reply)
			i.lifecycleWG.Wait()
			if tr.updates != 0 || len(tr.completed) != 1 {
				t.Fatalf("updates=%d completions=%d", tr.updates, len(tr.completed))
			}
			if req := <-tr.completed; req.Ref.COTID != "late" || req.Ref.MessageID != "message" || req.Reason != reason {
				t.Fatalf("completion=%+v", req)
			}
		})
	}
}
