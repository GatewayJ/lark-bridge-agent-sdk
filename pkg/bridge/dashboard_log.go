package bridge

import (
	"context"
	"strings"
	"time"

	"github.com/GatewayJ/lark-bridge-agent-sdk/internal/app/commands"
)

// Keep telemetry independent of form values, reply text and provider errors.
type dashboardOperation struct {
	command, section                  string
	mode                              commands.DashboardMode
	submitted, started                time.Time
	execution, render, settle, update time.Duration
	queries                           commands.DashboardQueries
	failure, delivery                 string
}

func dashboardCommand(value string) string {
	switch value {
	case "config", "config.submit", "account.submit", "model.pick", "model.submit",
		"new", "compact", "doctor", "ps", "reconnect", "reconnect.--wait",
		"panel.stop", "panel.resume", "panel.timeoutSave", "panel.chatCreate",
		"panel.directory", "panel.use", "panel.remove", "panel.save",
		"panel.grant", "panel.revoke", "panel.allGroups", "panel.addGroup", "panel.removeGroup",
		"panel.comments", "panel.commentTimeout", "panel.commentStop", "panel.exit":
		return value
	}
	return "unknown"
}

func newDashboardOperation(input CardActionDispatchInput, submitted time.Time) *dashboardOperation {
	section, _ := input.ActionValue["dashboard"].(string)
	switch section {
	case "":
		return nil
	case "status", "model", "timeout", "history", "chat", "docs", "workspaces", "messages", "runtime", "access", "account", "comments", "services":
	default:
		section = "unknown"
	}
	cmd, _ := input.ActionValue["cmd"].(string)
	op := &dashboardOperation{command: dashboardCommand(cmd), section: section, mode: commands.DashboardEdit, submitted: submitted, started: time.Now()}
	if op.submitted.IsZero() {
		op.submitted = op.started
	}
	switch op.command {
	case "config":
		refresh, _ := input.ActionValue["refresh"].(string)
		// Cards sent before navigation and refresh were distinct only have a section.
		if navigate, _ := input.ActionValue["navigate"].(bool); !navigate && refresh == "" {
			refresh = section
		}
		switch {
		case section == "status" && refresh == section:
			op.mode, op.command = commands.DashboardRefreshStatus, "refresh.status"
		case section == "history" && refresh == section:
			op.mode, op.command = commands.DashboardRefreshHistory, "refresh.history"
		case section == "model":
			op.mode = commands.DashboardModel
		}
	case "panel.directory", "panel.use":
		op.mode = commands.DashboardWorkspace
	}
	return op
}

func (op *dashboardOperation) result(r CommandResponse, previousWorkspace string) {
	if r.Config != nil && r.Config.Saved && r.Config.Snapshot.DefaultWorkspace != previousWorkspace {
		op.mode = commands.DashboardWorkspace
	}
	switch {
	case r.Kind == CommandResponseMessage && !r.applied:
		op.failure = "not-applied"
	case r.Timeout != nil && r.Timeout.Invalid,
		r.Config != nil && (r.Config.Failure != "" || r.Config.Unsupported),
		r.Account != nil && (r.Account.Failure != "" || r.Account.Unsupported):
		op.failure = "validation"
	case r.Workspace != nil && (r.Workspace.Failure != "" || r.Workspace.Unsupported),
		r.Session != nil && (r.Session.Failure != "" || r.Session.Unsupported),
		r.Exit != nil && (r.Exit.Failure != "" || !r.Exit.Found || r.Exit.StillAlive),
		r.Reconnect != nil && (r.Reconnect.Failure != "" || r.Reconnect.Unsupported):
		op.failure = "command"
	case r.Doctor != nil && !strings.EqualFold(strings.TrimSpace(r.Doctor.EchoCheck), "ok"):
		op.failure = "diagnostic"
	}
}

func (i *managedLarkIntake) reportDashboardRejection(ctx context.Context, input CardActionDispatchInput, at time.Time, reason string) {
	if op := newDashboardOperation(input, at); op != nil {
		op.failure = reason
		op.record(ctx, i)
	}
}

func (op *dashboardOperation) record(ctx context.Context, i *managedLarkIntake) {
	fields := map[string]any{
		"command": op.command, "section": op.section,
		"queueMs":     op.started.Sub(op.submitted).Milliseconds(),
		"executionMs": op.execution.Milliseconds(), "renderMs": op.render.Milliseconds(),
		"settleMs": op.settle.Milliseconds(), "updateMs": op.update.Milliseconds(),
		"totalMs": time.Since(op.submitted).Milliseconds(), "delivery": op.delivery,
	}
	for name, info := range map[string]commands.QueryInfo{"models": op.queries.Models, "usage": op.queries.Usage, "history": op.queries.History} {
		if info.Source == "" {
			continue
		}
		fields[name+"Source"], fields[name+"Ms"] = info.Source, info.Duration.Milliseconds()
		if info.Failure != "" {
			fields[name+"Failure"] = info.Failure
		}
	}
	fields["outcome"] = "success"
	if op.failure != "" {
		fields["outcome"], fields["failureReason"] = "failed", op.failure
	} else if op.delivery == "send-after-update-failure" {
		fields["outcome"], fields["failureReason"] = "partial", "update"
	} else {
		statusFailed := op.queries.Models.Failure != "" || op.queries.Usage.Failure != ""
		historyFailed := op.queries.History.Failure != ""
		if (op.mode == commands.DashboardOpen && (statusFailed || historyFailed)) ||
			(op.mode == commands.DashboardRefreshStatus && statusFailed) ||
			(op.mode == commands.DashboardRefreshHistory && historyFailed) {
			fields["outcome"], fields["failureReason"] = "partial", "query"
		}
	}
	i.recordInfo(ctx, "dashboard.action", fields)
}
