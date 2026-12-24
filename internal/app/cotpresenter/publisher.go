package cotpresenter

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"strings"
	"sync"
	"time"

	agentport "github.com/GatewayJ/lark-bridge-agent-sdk/internal/ports/agent"
)

const (
	defaultUpdateThrottle = 600 * time.Millisecond
	toolOutputMax         = 1200
	maxPendingEvents      = 512
)

type PublisherOptions struct {
	Client          Client
	ChatID          string
	OriginMessageID string
	RunID           string
	Scope           string
	InputPreview    string
	UpdateThrottle  time.Duration
	Now             func() time.Time
}

type Publisher struct {
	client          Client
	chatID          string
	originMessageID string
	runID           string
	scope           string
	inputPreview    string
	updateThrottle  time.Duration
	now             func() time.Time

	mu             sync.Mutex
	ref            Ref
	disabled       bool
	degradedReason string
	degraded       chan struct{}
	buffer         []Event
	timer          *time.Timer
	flushing       chan struct{}
	finishOnce     sync.Once
	finishErr      error
	finishing      bool
	cancelRequest  context.CancelFunc
}

func NewPublisher(opts PublisherOptions) *Publisher {
	throttle := opts.UpdateThrottle
	if throttle <= 0 {
		throttle = defaultUpdateThrottle
	}
	now := opts.Now
	if now == nil {
		now = time.Now
	}
	return &Publisher{
		client:          opts.Client,
		chatID:          opts.ChatID,
		originMessageID: opts.OriginMessageID,
		runID:           opts.RunID,
		scope:           opts.Scope,
		inputPreview:    opts.InputPreview,
		updateThrottle:  throttle,
		now:             now,
		degraded:        make(chan struct{}),
	}
}

func (p *Publisher) Start(ctx context.Context) bool {
	if p == nil || p.client == nil {
		return false
	}
	p.mu.Lock()
	if p.disabled || p.finishing || p.cancelRequest != nil || p.ref.COTID != "" {
		p.mu.Unlock()
		return false
	}
	create, cancel := context.WithCancel(ctx)
	p.cancelRequest = cancel
	p.mu.Unlock()
	var ref Ref
	err := retry(create, 3*time.Second, func(request context.Context) error {
		// 服务端可能已经创建消息。保留本次请求的截止时间，取消时停止后续重试。
		deadline, _ := request.Deadline()
		responseCtx, stop := context.WithDeadline(context.WithoutCancel(request), deadline)
		defer stop()
		var err error
		ref, err = p.client.CreateMessageCOT(responseCtx, CreateRequest{
			ReceiveID:       p.chatID,
			OriginMessageID: p.originMessageID,
		})
		return err
	})
	cancel()
	p.mu.Lock()
	p.cancelRequest = nil
	if err != nil || ref.COTID == "" || ref.MessageID == "" {
		if err != nil {
			p.disableLocked(err.Error())
		} else {
			p.disableLocked("CreateCOT missing ids")
		}
		p.mu.Unlock()
		return false
	}
	p.ref = ref
	p.mu.Unlock()
	if ctx.Err() != nil {
		// 调用方仍需使用刚收到的标识关闭消息。
		return true
	}
	p.Enqueue("RUN_STARTED", map[string]any{
		"threadId": p.scope,
		"runId":    p.runID,
		"input":    map[string]any{"query": p.inputPreview},
	})
	p.Enqueue("STEP_STARTED", map[string]any{
		"stepId":   "step-understand-" + p.runID,
		"stepName": "理解用户问题",
	})
	return true
}

func (p *Publisher) Disabled() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.disabled
}

func (p *Publisher) DegradedReason() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.degradedReason
}

// 无法继续发送 CoT 时通知普通消息发送方。
func (p *Publisher) Degraded() <-chan struct{} {
	return p.degraded
}

func (p *Publisher) Disable(reason string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.disableLocked(reason)
}

func (p *Publisher) disableLocked(reason string) {
	if p.disabled {
		return
	}
	p.disabled = true
	if p.timer != nil {
		p.timer.Stop()
		p.timer = nil
	}
	if p.cancelRequest != nil {
		p.cancelRequest()
	}
	p.degradedReason = reason
	p.buffer = nil
	close(p.degraded)
}

func (p *Publisher) Enqueue(eventType string, content any) {
	if p == nil {
		return
	}
	events, err := boundedEvents(eventType, content, p.now().UnixMilli())
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.finishing || p.disabled || p.ref.COTID == "" || p.ref.MessageID == "" {
		return
	}
	if err != nil {
		p.disableLocked(err.Error())
		return
	}
	if len(events) > maxPendingEvents-len(p.buffer) {
		p.disableLocked("CoT 事件队列已满")
		return
	}
	p.buffer = append(p.buffer, events...)
	if p.timer == nil && p.flushing == nil {
		p.timer = time.AfterFunc(p.updateThrottle, func() {
			_ = p.Flush(context.Background())
		})
	}
}

func (p *Publisher) Finish(ctx context.Context, reason string) error {
	if p == nil {
		return nil
	}
	p.finishOnce.Do(func() { p.finishErr = p.finish(ctx, reason) })
	return p.finishErr
}

func (p *Publisher) finish(ctx context.Context, reason string) error {
	p.mu.Lock()
	p.finishing = true
	if p.timer != nil {
		p.timer.Stop()
		p.timer = nil
	}
	p.mu.Unlock()
	// 为关闭 CoT 保留时间。更新请求终止后才能发送关闭请求。
	flushCtx := ctx
	if deadline, ok := ctx.Deadline(); ok {
		remaining := time.Until(deadline)
		reserve := min(2*time.Second, remaining/2)
		var cancel context.CancelFunc
		flushCtx, cancel = context.WithDeadline(ctx, deadline.Add(-reserve))
		defer cancel()
	}
	flushErr := p.Flush(flushCtx)
	if flushErr != nil {
		p.Disable(flushErr.Error())
		// 定时任务可能仍在发送更新。等待已经取消的请求返回。
		if err := p.Flush(ctx); err != nil {
			return errors.Join(flushErr, err)
		}
	}
	p.mu.Lock()
	ref, disabled := p.ref, p.disabled
	p.mu.Unlock()
	if ref.COTID == "" || ref.MessageID == "" {
		return nil
	}
	if strings.TrimSpace(reason) == "" {
		reason = "done"
	}
	if disabled {
		reason = "error"
	}
	completeErr := retry(ctx, 2*time.Second, func(request context.Context) error {
		// 关闭请求始终使用同一条消息的标识，超时后允许再次关闭。
		err := p.client.CompleteMessageCOT(request, CompleteRequest{Ref: ref, Reason: reason})
		var timeout net.Error
		if errors.As(err, &timeout) && timeout.Timeout() {
			return Retryable(err)
		}
		return err
	})
	return errors.Join(flushErr, completeErr)
}

func (p *Publisher) Flush(ctx context.Context) error {
	if p == nil || p.client == nil {
		return nil
	}
	for {
		p.mu.Lock()
		if pending := p.flushing; pending != nil {
			p.mu.Unlock()
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-pending:
				continue
			}
		}
		if p.disabled || p.ref.COTID == "" || len(p.buffer) == 0 {
			p.mu.Unlock()
			return nil
		}
		if p.timer != nil {
			p.timer.Stop()
			p.timer = nil
		}
		// 保留正在发送的事件直到收到确认，后续事件只能追加到队尾。
		p.flushing = make(chan struct{})
		batch, cancel := context.WithCancel(ctx)
		p.cancelRequest = cancel
		ref := p.ref
		count := min(len(p.buffer), updateEventLimit)
		events := append([]Event(nil), p.buffer[:count]...)
		p.mu.Unlock()
		err := retry(batch, 5*time.Second, func(request context.Context) error {
			return p.client.UpdateMessageCOT(request, UpdateRequest{Ref: ref, Events: events})
		})
		cancel()
		p.mu.Lock()
		close(p.flushing)
		p.flushing = nil
		p.cancelRequest = nil
		if err != nil {
			p.disableLocked(err.Error())
		} else if !p.disabled {
			clear(p.buffer[:count])
			p.buffer = p.buffer[count:]
		}
		more := len(p.buffer) > 0
		p.mu.Unlock()
		if !more || err != nil {
			return err
		}
	}
}

func ConsumeEvents(ctx context.Context, events <-chan agentport.AgentEvent, publisher *Publisher, mode Mode) error {
	if publisher == nil {
		return nil
	}
	reasoningOpen := false
	textStepOpen := false
	textMessageOpen := false
	textMessageIndex := 0
	textMessageID := ""
	actionStepID := ""
	actionIndex := 0
	sourceTextID := ""
	toolBrief := map[string]struct {
		name  string
		input any
	}{}
	reasoningMessageID := "reasoning-" + publisher.runID
	finalStepID := "step-process-" + publisher.runID

	closeReasoning := func() {
		if !reasoningOpen {
			return
		}
		reasoningOpen = false
		publisher.Enqueue("REASONING_MESSAGE_END", map[string]any{"messageId": reasoningMessageID})
		publisher.Enqueue("REASONING_END", map[string]any{"messageId": reasoningMessageID})
	}
	closeText := func() {
		if !textMessageOpen || textMessageID == "" {
			return
		}
		publisher.Enqueue("TEXT_MESSAGE_END", map[string]any{"messageId": textMessageID})
		textMessageOpen = false
		textMessageID = ""
	}

	closeAction := func() {
		if actionStepID != "" {
			publisher.Enqueue("STEP_FINISHED", map[string]any{"stepId": actionStepID, "stepName": "等待用户操作，请查看聊天中的提示"})
			actionStepID = ""
		}
	}
	finish := func(reason string) error {
		closeAction()
		// 最终回复发送完成后仍可关闭已经创建的进度消息。
		finishCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		return publisher.Finish(finishCtx, reason)
	}

	for {
		select {
		case <-ctx.Done():
			closeReasoning()
			closeText()
			_ = finish("error")
			return ctx.Err()
		case <-publisher.Degraded():
			return finish("error")
		case evt, ok := <-events:
			if !ok {
				closeReasoning()
				closeText()
				return finish("done")
			}
			switch evt.Type {
			case agentport.EventSystem, agentport.EventUsage:
				continue
			case agentport.EventUserAction:
				closeReasoning()
				closeText()
				closeAction()
				actionIndex++
				actionStepID = fmt.Sprintf("user-action-%s-%d", publisher.runID, actionIndex)
				publisher.Enqueue("STEP_STARTED", map[string]any{"stepId": actionStepID, "stepName": "等待用户操作，请查看聊天中的提示"})
			case agentport.EventThinking:
				closeText()
				if !reasoningOpen {
					reasoningOpen = true
					publisher.Enqueue("REASONING_START", map[string]any{"messageId": reasoningMessageID})
					publisher.Enqueue("REASONING_MESSAGE_START", map[string]any{
						"messageId": reasoningMessageID,
						"role":      "reasoning",
					})
				}
				publisher.Enqueue("REASONING_MESSAGE_CONTENT", map[string]any{
					"messageId": reasoningMessageID,
					"delta":     value(evt.Delta),
				})
			case agentport.EventToolUse:
				closeReasoning()
				closeText()
				id := value(evt.ID)
				name := value(evt.Name)
				detailed := mode == ModeDetailed
				showSummary := mode == ModeBrief || detailed
				title := "正在调用工具"
				toolCallName := "tool"
				icon := "default"
				if showSummary {
					title = briefToolTitle(name, evt.Input, "running")
					toolCallName = name
					icon = toolIcon(name)
				}
				toolBrief[id] = struct {
					name  string
					input any
				}{name: name, input: evt.Input}
				publisher.Enqueue("TOOL_CALL_START", map[string]any{
					"toolCallId":   id,
					"icon":         icon,
					"title":        title,
					"toolCallName": toolCallName,
				})
				if detailed && evt.Input != nil {
					inputJSON, _ := json.Marshal(evt.Input)
					publisher.Enqueue("TOOL_CALL_ARGS", map[string]any{
						"toolCallId": id,
						"delta":      string(inputJSON),
					})
				}
				publisher.Enqueue("TOOL_CALL_END", map[string]any{"toolCallId": id})
			case agentport.EventToolResult:
				closeAction()
				id := value(evt.ID)
				content := "工具调用已完成"
				if mode == ModeDetailed {
					content = truncate(value(evt.Output), toolOutputMax)
				} else if brief, ok := toolBrief[id]; ok {
					status := "done"
					if boolValue(evt.IsError) {
						status = "error"
					}
					content = briefToolTitle(brief.name, brief.input, status)
				}
				publisher.Enqueue("TOOL_CALL_RESULT", map[string]any{
					"messageId":  "tool-result-" + id,
					"toolCallId": id,
					"role":       "tool",
					"content":    content,
				})
				delete(toolBrief, id)
			case agentport.EventText:
				closeAction()
				closeReasoning()
				if evt.Phase == agentport.TextFinalAnswer {
					closeText()
					continue
				}
				if sourceTextID != value(evt.ID) {
					closeText()
				}
				sourceTextID = value(evt.ID)
				if !textStepOpen {
					textStepOpen = true
					publisher.Enqueue("STEP_STARTED", map[string]any{
						"stepId":   finalStepID,
						"stepName": "输出过程",
					})
				}
				if !textMessageOpen {
					textMessageOpen = true
					textMessageIndex++
					textMessageID = fmt.Sprintf("text-%s-%d", publisher.runID, textMessageIndex)
					publisher.Enqueue("TEXT_MESSAGE_START", map[string]any{
						"messageId": textMessageID,
						"role":      "assistant",
					})
				}
				publisher.Enqueue("TEXT_MESSAGE_CONTENT", map[string]any{
					"messageId": textMessageID,
					"delta":     value(evt.Delta),
				})
			case agentport.EventDone, agentport.EventError:
				closeReasoning()
				closeText()
				if textStepOpen {
					publisher.Enqueue("STEP_FINISHED", map[string]any{
						"stepId":   finalStepID,
						"stepName": "输出过程",
					})
				}
				if evt.Type == agentport.EventError {
					publisher.Enqueue("RUN_ERROR", map[string]any{
						"message": value(evt.Message),
						"code":    string(evt.TerminationReason),
					})
					return finish("error")
				}
				status := string(evt.TerminationReason)
				if status == "" || evt.TerminationReason == agentport.TerminationNormal {
					status = "done"
				}
				publisher.Enqueue("RUN_FINISHED", map[string]any{
					"threadId": publisher.scope,
					"runId":    publisher.runID,
					"status":   status,
				})
				if status == "done" {
					return finish("done")
				}
				return finish("error")
			}
		}
	}
}

func truncate(input string, max int) string {
	if max <= 0 {
		return ""
	}
	runes := []rune(input)
	if len(runes) <= max {
		return input
	}
	return string(runes[:max]) + "..."
}

func value(input *string) string {
	if input == nil {
		return ""
	}
	return *input
}

func boolValue(input *bool) bool {
	return input != nil && *input
}

func briefToolTitle(name string, input any, status string) string {
	icon := "⏳"
	if status == "done" {
		icon = "✅"
	} else if status == "error" {
		icon = "❌"
	}
	summary := summarizeInput(name, input)
	if summary != "" {
		return fmt.Sprintf("%s %s — %s", icon, name, summary)
	}
	if name == "" {
		name = "tool"
	}
	return fmt.Sprintf("%s %s", icon, name)
}

func summarizeInput(name string, input any) string {
	rec, ok := input.(map[string]any)
	if !ok {
		return ""
	}
	str := func(key string) string {
		if v, ok := rec[key].(string); ok {
			return v
		}
		return ""
	}
	switch name {
	case "Bash", "command_execution":
		return truncate(str("command"), 80)
	case "Read", "Edit", "Write", "NotebookEdit":
		return str("file_path")
	case "Grep":
		parts := []string{}
		if pattern := str("pattern"); pattern != "" {
			parts = append(parts, "pattern="+pattern)
		}
		if path := str("path"); path != "" {
			parts = append(parts, "path="+path)
		}
		return truncate(strings.Join(parts, " "), 80)
	case "WebFetch":
		return str("url")
	case "WebSearch":
		return truncate(str("query"), 80)
	default:
		return ""
	}
}

func toolIcon(name string) string {
	lower := strings.ToLower(name)
	switch {
	case strings.Contains(lower, "search"), strings.Contains(lower, "grep"), strings.Contains(lower, "rg"):
		return "search"
	case strings.Contains(lower, "read"):
		return "read"
	case strings.Contains(lower, "write"), strings.Contains(lower, "edit"):
		return "write"
	case strings.Contains(lower, "doc"):
		return "doc"
	case strings.Contains(lower, "calendar"):
		return "calendar"
	case strings.Contains(lower, "task"):
		return "task"
	case strings.Contains(lower, "command"), strings.Contains(lower, "bash"):
		return "bash"
	default:
		return "default"
	}
}
