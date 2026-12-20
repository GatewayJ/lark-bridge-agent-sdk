package bridge

import (
	"context"
	"errors"
	"time"

	"github.com/GatewayJ/lark-bridge-agent-sdk/internal/app/cardkit"
	"github.com/GatewayJ/lark-bridge-agent-sdk/internal/app/commands"
	"github.com/GatewayJ/lark-bridge-agent-sdk/internal/app/intake"
)

// Rebuild from the saved profile after each action. Never reuse the permissions
// or the configuration embedded in a previously rendered card.
func (i *managedLarkIntake) sendDashboard(ctx context.Context, msg intake.MessageInput, scope intake.Scope, op *dashboardOperation, response CommandResponse) error {
	if op == nil {
		start := time.Now()
		op = &dashboardOperation{command: "open", section: "status", mode: commands.DashboardOpen, submitted: start, started: start}
		defer op.record(ctx, i)
	}
	delivery, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	start := time.Now()
	card, err := i.buildDashboard(delivery, msg, scope, op, response)
	if err == nil {
		err = cardkit.ValidateDashboard(card)
	}
	op.render = time.Since(start)
	if err != nil {
		op.failure = "render"
	} else {
		if msg.RawContentType == "card_action" {
			start = time.Now()
			i.waitCardActionSettle(delivery, op.submitted)
			op.settle = time.Since(start)
		}
		start = time.Now()
		err = i.sendCommandCardResponse(delivery, msg, scope, card, op)
		op.update = time.Since(start)
		if err != nil {
			op.failure = "delivery"
		}
	}
	if err == nil {
		return nil
	}
	hint := "操作面板暂时无法显示。可以发送 /status 查看状态，或使用 /model 和 /timeout 调整当前会话。"
	if msg.RawContentType == "card_action" {
		hint = "面板刷新失败，请重新发送 /config 查看最新状态。"
		if response.Config != nil && response.Config.Saved || response.Account != nil && response.Account.Saved {
			hint = "配置已保存。" + hint
		}
	}
	fallback, stop := context.WithTimeout(ctx, 5*time.Second)
	defer stop()
	op.delivery = "text-fallback"
	return errors.Join(err, i.sendMarkdown(fallback, msg.ChatID, hint, managedReplyOptions(msg, scope)))
}

func (i *managedLarkIntake) buildDashboard(ctx context.Context, msg intake.MessageInput, scope intake.Scope, op *dashboardOperation, response CommandResponse) (cardkit.JSONCard, error) {
	runtime, err := i.loadRuntimeConfig()
	if err != nil {
		return nil, err
	}
	opts := i.currentCommandOptions()
	opts.GlobalIdleTimeout = runtime.idleTimeout
	service := commandServiceWithState(i.client, commandServiceStateForClient(i.client), opts, runtime.profile)
	req := commands.Request{
		ChatID: msg.ChatID, ScopeID: scope.Key, ThreadID: scope.ThreadID,
		ActorID: msg.Sender.OpenID, SenderID: msg.Sender.OpenID,
		ChatMode: commands.ChatMode(scope.ChatMode), WorkingDir: i.cwdFor(scope.Key),
	}
	data, err := service.DashboardForAction(ctx, req, op.mode)
	op.queries = data.Queries
	if err != nil {
		return nil, err
	}
	view := cardkit.DashboardOptions{Data: data, Focus: op.section, Feedback: response.Markdown}
	if data.Config != nil {
		view.Known = managedKnownChats(opts.KnownChats)
	}
	switch {
	case response.Panel != nil && response.Panel.Page == "home":
		view.Feedback = ""
	case response.Model != nil:
		// A dynamic model selection previews its supported reasoning levels.
		view.Data.Model = (*commands.ModelView)(response.Model)
		view.Feedback = "请选择推理级别并保存，模型会从下一轮开始生效。"
	case response.Account != nil && response.Account.Failure != "":
		view.Feedback = "应用凭据校验失败，请检查后重新提交。"
	case response.Config != nil && response.Config.Saved, response.Timeout != nil && !response.Timeout.Invalid, response.Resume != nil && response.Resume.Applied:
		view.Focus = "status"
	case response.Command == "/model" && response.applied:
		view.Focus = "status"
	}
	return cardkit.DashboardCard(view), nil
}
