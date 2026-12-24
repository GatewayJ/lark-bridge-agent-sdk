package impresenter

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/GatewayJ/lark-bridge-agent-sdk/internal/app/cardkit"
	"github.com/GatewayJ/lark-bridge-agent-sdk/internal/app/cardrender"
	agentport "github.com/GatewayJ/lark-bridge-agent-sdk/internal/ports/agent"
)

type ReplyMode string

const (
	ReplyMarkdown ReplyMode = "markdown"
	ReplyText     ReplyMode = "text"
	ReplyCard     ReplyMode = "card"
)

const (
	defaultStreamThrottle    = 400 * time.Millisecond
	defaultIdleStopTimeout   = 5 * time.Second
	defaultMaxMessageUpdates = 18   // Keep headroom below Feishu's 20-edit limit.
	defaultMaxLiveMarkdown   = 3000 // Stay below the OAPI channel's 3500-byte auto-split threshold.
)

type SendOptions struct {
	ReplyTo       string
	ReplyInThread bool
	ThreadID      string
	Metadata      map[string]any
}

type MessageContent struct {
	Text     string
	Markdown string
	Card     map[string]any
}

type SendMessageRequest struct {
	ChatID  string
	Content MessageContent
	Options SendOptions
}

type SendMessageResult struct {
	MessageID string
}

type SendCardRequest struct {
	ChatID  string
	Card    map[string]any
	Options SendOptions
}

type UpdateCardRequest struct {
	MessageID string
	Card      map[string]any
}

type SendCardResult struct {
	MessageID string
}

type Channel interface {
	SendMessage(ctx context.Context, req SendMessageRequest) (SendMessageResult, error)
	SendCard(ctx context.Context, req SendCardRequest) (SendCardResult, error)
}

type CardUpdater interface {
	UpdateCard(ctx context.Context, req UpdateCardRequest) error
}

type MessageUpdater interface {
	UpdateMessage(ctx context.Context, req UpdateMessageRequest) error
}

type UpdateMessageRequest struct {
	MessageID string
	Content   MessageContent
}

type Run interface {
	Events(ctx context.Context) <-chan agentport.AgentEvent
}

type RunStopper interface {
	Stop(ctx context.Context) error
}

type Input struct {
	Run               Run
	Channel           Channel
	ChatID            string
	Options           SendOptions
	ReplyMode         ReplyMode
	RenderOptions     cardrender.RenderOptions
	StartedAt         time.Time
	StreamThrottle    time.Duration
	MaxMessageUpdates int
	HideToolCalls     bool
	CardRollover      CardRolloverPolicy
	IdleTimeout       time.Duration
	DeferUntilDone    bool
	FinalAnswerOnly   bool
	PrivateChat       bool
	OnUserActionError func(context.Context, error)
	OnProgressError   func(context.Context, error)
	SendAgentCard     func(context.Context, map[string]any) error
	BeforeFinal       func(context.Context, cardrender.RunState) error
	// ResumeProgress restores ordinary progress rendering if a separate process
	// presenter fails. OnResumeProgress runs once before the restored output.
	ResumeProgress    <-chan struct{}
	OnResumeProgress  func(context.Context)
	StartProgressTask func(func()) bool
	OnProgressStarted func(context.Context)
}

// CardRolloverPolicy controls when a streaming card continues in a new
// message. Zero values disable the corresponding limit.
type CardRolloverPolicy struct {
	MaxBytes   int
	MaxUpdates int
}

func Present(ctx context.Context, input Input) (cardrender.RunState, error) {
	separateFinal := input.FinalAnswerOnly
	state := cardrender.NewRunState(cardrender.RunStateInput{StartedAt: input.StartedAt})
	cardStream := newCardStreamState(state)
	markdownStream := newMarkdownStreamState()
	var actions actionDelivery
	actionPending := false
	var markdownUpdateFailed bool
	lastCardUpdate := time.Time{}
	lastMarkdownUpdate := time.Time{}
	startProgress := func() error {
		progressState := state
		if separateFinal {
			progressState = progressOnlyState(state)
		}
		if normalizeReplyMode(input.ReplyMode) == ReplyCard {
			result, err := sendCard(ctx, input, progressState)
			if err != nil {
				return err
			}
			cardStream.markSent(result.MessageID)
			lastCardUpdate = time.Now()
		}
		if normalizeReplyMode(input.ReplyMode) == ReplyMarkdown {
			state = cardrender.Reduce(state, cardrender.Event{Type: cardrender.EventSystem})
			progressState = state
			if separateFinal {
				progressState = progressOnlyState(state)
			}
			if err := markdownStream.start(ctx, input, progressState); err != nil {
				return err
			}
			lastMarkdownUpdate = time.Now()
		}
		return nil
	}
	if !input.DeferUntilDone {
		if err := startProgress(); err != nil {
			if input.OnProgressError != nil {
				input.OnProgressError(ctx, err)
			}
			input.DeferUntilDone = true
		}
	}
	var progress *liveProgress
	defer func() {
		if progress != nil {
			progress.cancel()
		}
	}()
	resumeProgress := func(live bool) error {
		input.ResumeProgress = nil
		if input.OnResumeProgress != nil {
			input.OnResumeProgress(ctx)
		}
		if input.StartProgressTask != nil && separateFinal {
			if live {
				progress = startLiveProgress(ctx, input)
				progress.update(cardrender.Reduce(state, cardrender.Event{Type: cardrender.EventSystem}))
			}
			return nil
		}
		input.FinalAnswerOnly = false
		if live && input.DeferUntilDone {
			input.DeferUntilDone = false
			if err := startProgress(); err != nil {
				if input.OnProgressError != nil {
					input.OnProgressError(ctx, err)
				}
				input.DeferUntilDone = true
			}
		}
		return nil
	}
	idleFired := false
	if input.Run != nil {
		events := input.Run.Events(ctx)
		inFlightTools := map[string]struct{}{}
		var idleTimer *time.Timer
		var idleC <-chan time.Time
		stopIdleTimer := func() {
			if idleTimer == nil {
				return
			}
			if !idleTimer.Stop() {
				select {
				case <-idleTimer.C:
				default:
				}
			}
			idleTimer = nil
			idleC = nil
		}
		armIdleTimer := func() {
			if input.IdleTimeout <= 0 {
				return
			}
			stopIdleTimer()
			if len(inFlightTools) > 0 {
				return
			}
			idleTimer = time.NewTimer(input.IdleTimeout)
			idleC = idleTimer.C
		}
		armIdleTimer()
		resumeSignal := input.ResumeProgress
		resumePending := false
		var queued int
		for {
			if resumePending && queued == 0 {
				resumePending = false
				if err := resumeProgress(true); err != nil {
					stopIdleTimer()
					return state, err
				}
			}
			select {
			case <-ctx.Done():
				stopIdleTimer()
				return state, ctx.Err()
			case <-idleC:
				idleFired = true
				stopRunAfterIdle(input.Run)
				goto done
			case <-resumeSignal:
				// 最后一批 CoT 更新可能在结束事件进入队列后失败。
				// 处理通知到达时已排队的事件，再决定是否需要发送进度消息。
				resumeSignal = nil
				resumePending = true
				queued = len(events)
			case event, ok := <-events:
				if !ok {
					goto done
				}
				if queued > 0 {
					queued--
				}
				trackToolFlight(inFlightTools, event)
				if event.Type == agentport.EventUserAction {
					actions.send(ctx, input, event)
					actionPending = true
				} else if event.Type == agentport.EventText || event.Type == agentport.EventThinking || event.Type == agentport.EventToolUse || event.Type == agentport.EventToolResult {
					actionPending = false
				}
				armIdleTimer()
				cardEvent := toCardEvent(event)
				state = cardrender.Reduce(state, cardEvent)
				if separateFinal && event.Type == agentport.EventText && event.Phase == agentport.TextFinalAnswer {
					continue
				}
				cardStream.reduce(cardEvent)
				progressState := state
				if separateFinal {
					progressState = progressOnlyState(state)
				}
				if separateFinal && !isActive(state) {
					goto done
				}
				progress.update(state)
				if !input.DeferUntilDone && shouldStreamCardUpdate(input, cardStream.messageID, lastCardUpdate) {
					if err := cardStream.flush(ctx, input); err == nil {
						lastCardUpdate = time.Now()
					}
				}
				if !input.DeferUntilDone && !markdownUpdateFailed && shouldStreamMarkdownUpdate(input, markdownStream.messageID, lastMarkdownUpdate, progressState) {
					if err := markdownStream.flush(ctx, input, progressState); err == nil {
						lastMarkdownUpdate = time.Now()
					} else if markdownStream.messageID != "" {
						markdownUpdateFailed = true
					}
				}
				if !isActive(state) {
					goto done
				}
			}
		}
	done:
		stopIdleTimer()
	}
	if isActive(state) {
		if idleFired {
			state = cardrender.MarkTimeout(state, idleTimeoutMinutes(input.IdleTimeout))
		} else {
			state = cardrender.FinalizeIfRunning(state)
		}
	}
	progress.finish(state)
	if input.BeforeFinal != nil {
		if err := input.BeforeFinal(ctx, state); err != nil {
			return state, err
		}
	}
	// The process presenter may fail while flushing its final batch.
	select {
	case <-input.ResumeProgress:
		if err := resumeProgress(false); err != nil {
			return state, err
		}
	default:
	}
	if separateFinal && !input.FinalAnswerOnly {
		progress := progressOnlyState(state)
		if markdownStream.messageID != "" {
			settleMarkdownMessage(ctx, input, markdownStream.messageID, markdownStateDelta(markdownStream.segmentBase, progress))
		}
		if cardStream.messageID != "" {
			_ = updateRunCard(ctx, input, progress, cardStream.messageID)
		}
		input.FinalAnswerOnly = true
		input.DeferUntilDone = true
		cardStream = newCardStreamState(state)
		markdownStream = newMarkdownStreamState()
	}
	ctx, cancelFinal := context.WithTimeout(ctx, 30*time.Second)
	defer cancelFinal()
	metadata := make(map[string]any, len(input.Options.Metadata)+1)
	for key, value := range input.Options.Metadata {
		metadata[key] = value
	}
	metadata["finalDelivery"] = true
	input.Options.Metadata = metadata
	finalCardState := state
	if input.FinalAnswerOnly && state.Status == cardrender.StatusSucceeded && !hasCardContent(finalAnswerOnlyState(state)) {
		if actionPending && len(actions.delivered) > 0 {
			return state, actions.err()
		}
		state.Blocks = append(state.Blocks, cardrender.Block{Kind: cardrender.BlockText, Phase: cardrender.TextFinalAnswer, Content: "本轮未返回最终回复。"})
		finalCardState = state
	}
	if normalizeReplyMode(input.ReplyMode) == ReplyCard {
		if input.DeferUntilDone && shouldSplitFinalCard(input, state) {
			return state, errors.Join(sendSplitFinalCards(ctx, input, renderRunState(input, state)), actions.err())
		}
		if !input.DeferUntilDone {
			var err error
			finalCardState, err = cardStream.prepareFinal(ctx, input, state)
			if err != nil {
				return state, err
			}
		}
	}
	return state, errors.Join(sendFinal(ctx, input, finalCardState, cardStream.messageID, markdownStream, markdownUpdateFailed), actions.err())
}

func trackToolFlight(inFlight map[string]struct{}, event agentport.AgentEvent) {
	id := ""
	if event.ID != nil {
		id = *event.ID
	}
	if id == "" {
		return
	}
	switch event.Type {
	case agentport.EventToolUse:
		inFlight[id] = struct{}{}
	case agentport.EventToolResult:
		delete(inFlight, id)
	}
}

func stopRunAfterIdle(run Run) {
	stopper, ok := run.(RunStopper)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), defaultIdleStopTimeout)
	defer cancel()
	_ = stopper.Stop(ctx)
}

func idleTimeoutMinutes(timeout time.Duration) int {
	if timeout <= 0 {
		return 0
	}
	minutes := int((timeout + time.Minute - 1) / time.Minute)
	if minutes < 1 {
		return 1
	}
	return minutes
}

func isActive(state cardrender.RunState) bool {
	return state.Status == "" || state.Status == cardrender.StatusQueued || state.Status == cardrender.StatusRunning
}

func shouldStreamCardUpdate(input Input, cardMessageID string, lastUpdate time.Time) bool {
	if cardMessageID == "" || normalizeReplyMode(input.ReplyMode) != ReplyCard {
		return false
	}
	if _, ok := input.Channel.(CardUpdater); !ok {
		return false
	}
	if lastUpdate.IsZero() {
		return true
	}
	return time.Since(lastUpdate) >= streamThrottle(input.StreamThrottle)
}

func shouldStreamMarkdownUpdate(input Input, messageID string, lastUpdate time.Time, state cardrender.RunState) bool {
	if normalizeReplyMode(input.ReplyMode) != ReplyMarkdown {
		return false
	}
	if _, ok := input.Channel.(MessageUpdater); !ok {
		return false
	}
	if strings.TrimSpace(renderRunMarkdown(input, state)) == "" {
		return false
	}
	if messageID == "" || lastUpdate.IsZero() {
		return true
	}
	return time.Since(lastUpdate) >= streamThrottle(input.StreamThrottle)
}

func sendFinal(ctx context.Context, input Input, state cardrender.RunState, cardMessageID string, markdownStream *markdownStreamState, markdownUpdateFailed bool) error {
	if input.Channel == nil {
		return nil
	}
	if normalizeReplyMode(input.ReplyMode) == ReplyCard {
		if cardMessageID != "" {
			if _, ok := input.Channel.(CardUpdater); ok {
				return updateRunCard(ctx, input, state, cardMessageID)
			}
		}
		_, err := sendCardWithCard(ctx, input, renderRunCard(input, state))
		return err
	}
	if normalizeReplyMode(input.ReplyMode) == ReplyMarkdown && markdownStream != nil && markdownStream.messageID != "" {
		if markdownUpdateFailed {
			return markdownStream.sendFallback(ctx, input, state)
		}
		if _, ok := input.Channel.(MessageUpdater); ok {
			if err := markdownStream.finish(ctx, input, state); err == nil {
				return nil
			}
			return markdownStream.sendFallback(ctx, input, state)
		}
	}
	_, err := sendMarkdown(ctx, input, state)
	return err
}

func sendMarkdown(ctx context.Context, input Input, state cardrender.RunState) (SendMessageResult, error) {
	body := renderRunMarkdown(input, state)
	if strings.TrimSpace(body) == "" {
		return SendMessageResult{}, nil
	}
	return input.Channel.SendMessage(ctx, SendMessageRequest{
		ChatID: input.ChatID,
		Content: MessageContent{
			Markdown: body,
		},
		Options: input.Options,
	})
}

func updateRunCard(ctx context.Context, input Input, state cardrender.RunState, messageID string) error {
	updater, ok := input.Channel.(CardUpdater)
	if !ok || messageID == "" {
		return nil
	}
	return updater.UpdateCard(ctx, UpdateCardRequest{
		MessageID: messageID,
		Card:      renderRunCard(input, state),
	})
}

func sendCard(ctx context.Context, input Input, state cardrender.RunState) (SendCardResult, error) {
	return sendCardWithCard(ctx, input, renderRunCard(input, state))
}

func sendCardWithCard(ctx context.Context, input Input, card map[string]any) (SendCardResult, error) {
	if input.Channel == nil {
		return SendCardResult{}, nil
	}
	return input.Channel.SendCard(ctx, SendCardRequest{
		ChatID:  input.ChatID,
		Card:    card,
		Options: input.Options,
	})
}

func renderRunCard(input Input, state cardrender.RunState) map[string]any {
	return cardkit.RenderRunCardKit(renderRunState(input, state), input.RenderOptions)
}

func renderRunMarkdown(input Input, state cardrender.RunState) string {
	return cardrender.RenderText(renderRunState(input, state)).Content
}

func renderSettledRunMarkdown(input Input, state cardrender.RunState) string {
	state = renderRunState(input, state)
	state.Footer = ""
	return cardrender.RenderText(state).Content
}

func renderRunState(input Input, state cardrender.RunState) cardrender.RunState {
	if input.FinalAnswerOnly {
		state = finalAnswerOnlyState(state)
	}
	if !input.HideToolCalls || len(state.Blocks) == 0 {
		return state
	}
	filtered := state
	filtered.Blocks = make([]cardrender.Block, 0, len(state.Blocks))
	for _, block := range state.Blocks {
		if block.Kind == cardrender.BlockTool {
			continue
		}
		filtered.Blocks = append(filtered.Blocks, block)
	}
	return filtered
}

func progressOnlyState(state cardrender.RunState) cardrender.RunState {
	filtered := state
	filtered.Blocks = make([]cardrender.Block, 0, len(state.Blocks))
	for _, block := range state.Blocks {
		if block.Kind == cardrender.BlockText && block.Phase != cardrender.TextCommentary {
			continue
		}
		filtered.Blocks = append(filtered.Blocks, block)
	}
	return filtered
}

func finalAnswerOnlyState(state cardrender.RunState) cardrender.RunState {
	filtered := state
	filtered.Reasoning.Content = ""
	filtered.Reasoning.Active = false
	filtered.Footer = ""
	filtered.Blocks = make([]cardrender.Block, 0, len(state.Blocks))
	hasFinal := false
	for _, block := range state.Blocks {
		if block.Kind == cardrender.BlockText && block.Phase == cardrender.TextFinalAnswer {
			hasFinal = true
		}
	}
	for _, block := range state.Blocks {
		if block.Kind == cardrender.BlockText && (block.Phase == cardrender.TextFinalAnswer || (!hasFinal && block.Phase == "")) {
			filtered.Blocks = append(filtered.Blocks, block)
		}
	}
	return filtered
}

func normalizeReplyMode(mode ReplyMode) ReplyMode {
	switch mode {
	case ReplyCard, ReplyText, ReplyMarkdown:
		return mode
	default:
		return ReplyMarkdown
	}
}

func streamThrottle(delay time.Duration) time.Duration {
	if delay <= 0 {
		return defaultStreamThrottle
	}
	return delay
}

func maxMessageUpdates(limit int) int {
	if limit <= 0 {
		return defaultMaxMessageUpdates
	}
	return limit
}

func toCardEvent(event agentport.AgentEvent) cardrender.Event {
	return cardrender.Event{
		Type:                  cardrender.EventType(event.Type),
		SessionID:             event.SessionID,
		ThreadID:              event.ThreadID,
		CWD:                   event.CWD,
		Model:                 event.Model,
		Delta:                 event.Delta,
		Phase:                 cardrender.TextPhase(event.Phase),
		ID:                    event.ID,
		Name:                  event.Name,
		Input:                 event.Input,
		Output:                event.Output,
		IsError:               event.IsError,
		InputTokens:           event.InputTokens,
		OutputTokens:          event.OutputTokens,
		CachedInputTokens:     event.CachedInputTokens,
		ReasoningOutputTokens: event.ReasoningOutputTokens,
		CostUSD:               event.CostUSD,
		Message:               event.Message,
		TerminationReason:     cardrender.TerminationReason(event.TerminationReason),
	}
}
