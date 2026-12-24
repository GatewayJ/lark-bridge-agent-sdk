package impresenter

import (
	"context"
	"time"

	"github.com/GatewayJ/lark-bridge-agent-sdk/internal/app/cardrender"
)

// 只保留最新状态。发送进度的协程独占消息 ID，最终回复使用独立的请求。
type liveProgress struct {
	updates  chan cardrender.RunState
	finished chan cardrender.RunState
	cancel   context.CancelFunc
}

func startLiveProgress(parent context.Context, input Input) *liveProgress {
	if normalizeReplyMode(input.ReplyMode) == ReplyText {
		return nil
	}
	ctx, cancel := context.WithCancel(parent)
	p := &liveProgress{updates: make(chan cardrender.RunState, 1), finished: make(chan cardrender.RunState, 1), cancel: cancel}
	input.FinalAnswerOnly = false
	if !input.StartProgressTask(func() { p.run(ctx, input) }) {
		cancel()
		return nil
	}
	return p
}

func (p *liveProgress) update(state cardrender.RunState) {
	if p == nil {
		return
	}
	select {
	case <-p.updates:
	default:
	}
	p.updates <- progressOnlyState(state)
}

func (p *liveProgress) finish(state cardrender.RunState) {
	if p == nil {
		return
	}
	p.finished <- progressOnlyState(state)
	p.cancel()
}

func (p *liveProgress) run(ctx context.Context, input Input) {
	markdown := newMarkdownStreamState()
	var card progressCard
	defer func() {
		// 结束已显示的进度消息，不创建新消息。
		select {
		case final := <-p.finished:
			closeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
			defer cancel()
			if markdown.messageID != "" {
				last := markdownStateDelta(markdown.segmentBase, final)
				if renderSettledRunMarkdown(input, last) == "" {
					last.Blocks = []cardrender.Block{{Kind: cardrender.BlockText, Content: "进度展示已结束。"}}
				}
				settleMarkdownMessage(closeCtx, input, markdown.messageID, last)
			}
			if card.messageID != "" {
				_ = updateRunCard(closeCtx, input, card.remaining(final), card.messageID)
			}
		default:
		}
	}()
	notified := false
	for {
		select {
		case <-ctx.Done():
			return
		case state := <-p.updates:
			if ctx.Err() != nil {
				return
			}
			request, cancel := context.WithTimeout(ctx, 4*time.Second)
			var err error
			if normalizeReplyMode(input.ReplyMode) == ReplyCard {
				err = card.publish(request, input, state)
			} else {
				err = markdown.flush(request, input, state)
			}
			cancel()
			if ctx.Err() != nil {
				return
			}
			if err != nil {
				if input.OnProgressError != nil {
					input.OnProgressError(ctx, err)
				}
				if markdown.messageID != "" || card.messageID != "" {
					// 保留已发送的消息，任务结束时仍需清除运行状态。
					<-ctx.Done()
				}
				return
			}
			if !notified && (card.messageID != "" || markdown.messageID != "") {
				notified = true
				if input.OnProgressStarted != nil {
					input.OnProgressStarted(ctx)
				}
			}
			timer := time.NewTimer(streamThrottle(input.StreamThrottle))
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
			}
		}
	}
}

// 进度协程收到每次更新时的完整内容。续发卡片后，需要排除已经显示的部分。
type progressCard struct {
	cardStreamState
	closed []cardrender.RunState
}

func (c *progressCard) remaining(state cardrender.RunState) cardrender.RunState {
	for _, previous := range c.closed {
		state = cardStateDelta(previous, state)
	}
	return state
}

func (c *progressCard) publish(ctx context.Context, input Input, state cardrender.RunState) error {
	c.state = c.remaining(state)
	if c.messageID == "" {
		sent, err := sendCard(ctx, input, c.state)
		if err == nil {
			c.markSent(sent.MessageID)
		}
		return err
	}
	if !c.shouldRollover(input) {
		return c.flush(ctx, input)
	}
	for c.shouldRollover(input) {
		previous := c.published
		if err := c.rollover(ctx, input); err != nil {
			return err
		}
		c.closed = append(c.closed, previous)
	}
	return nil
}
