package cardkit

import (
	"cmp"
	"fmt"
	"strings"
	"time"

	"github.com/GatewayJ/lark-bridge-agent-sdk/internal/app/commands"
	"github.com/GatewayJ/lark-bridge-agent-sdk/internal/app/panel"
)

type DashboardOptions struct {
	Data     commands.Dashboard
	Known    []KnownChat
	Feedback string
	Focus    string
}

func cardElements(card JSONCard) []any {
	return card["body"].(map[string]any)["elements"].([]any)
}

// Keep command payloads compatible with standalone cards. The section is a
// presentation hint only. Permissions are always checked by the command handler.
func markSection(node any, section string) {
	switch x := node.(type) {
	case []any:
		for _, child := range x {
			markSection(child, section)
		}
	case map[string]any:
		if x["type"] == "callback" {
			if v, ok := x["value"].(map[string]any); ok {
				v["dashboard"] = section
			}
			return
		}
		for _, child := range x {
			markSection(child, section)
		}
	}
}

func DashboardCard(o DashboardOptions) JSONCard {
	d := o.Data
	var elements []any
	rows := make(map[string]dashboardRow)
	if o.Feedback != "" {
		elements = append(elements, markdown(o.Feedback))
	}
	section := func(key, title, summary string, body []any) {
		label := "**" + title + "**"
		if summary != "" {
			label += "　" + escapeMD(summary)
		}
		rows[key] = dashboardRow{index: len(elements), label: strings.TrimSpace(title + "　" + summary)}
		markSection(body, key)
		expanded := o.Focus == key || key == "status" && o.Focus == ""
		// Dynamic selects must send their own callbacks outside a form.
		if key == "model" && d.Model.Dynamic {
			if expanded {
				elements = append(elements, dashboardButton(rows[key].label, "status", true))
				elements = append(elements, body...)
			} else {
				elements = append(elements, dashboardButton(rows[key].label, key, false))
			}
			return
		}
		elements = append(elements, dashboardSection(label, body, expanded))
	}
	state := "空闲"
	if d.Status.ActiveRun {
		state = "🟢 运行中"
	}
	section("status", "运行状态", state, dashboardStatus(d))
	buttons := []map[string]any{confirmAction(panelButton("新建会话", "new"), "将停止当前任务、取消排队消息并开始新会话。")}
	buttons[0]["type"] = "default"
	if d.Home.Codex {
		buttons = append(buttons, panelButton("压缩会话", "compact"))
	}
	buttons = append(buttons, confirmAction(panelButton("停止任务", "panel.stop"), "确认停止当前会话的任务？"))
	row := buttonRow(buttons...)
	markSection(row, "status")
	elements = append(elements, row, markdown("**当前会话**"))
	model := cmp.Or(d.Status.Model, "CLI 默认模型")
	title := "模型"
	if d.Home.Codex {
		title += "与推理级别"
		model += " · " + d.Status.Effort
	}
	section("model", title, model, cardElements(ModelFormCard(ModelFormOptions(*d.Model))))
	timeout := "跟随默认 · " + runIdleTimeoutLabel(d.Timeout.GlobalMinutes)
	if d.Timeout.Minutes != nil {
		timeout = runIdleTimeoutLabel(*d.Timeout.Minutes)
	}
	section("timeout", "会话超时", timeout, cardElements(timeoutCard(d.Timeout)))
	if !d.Home.Group {
		section("history", "恢复会话", "选择历史会话", dashboardHistory(d.History, d.Queries.History))
	}
	if d.Home.CanCreateChat {
		section("chat", "新建群聊", "沿用当前工作目录", cardElements(renderPanel(panel.View{Page: "chat"}, nil)))
	}
	section("docs", "文档使用说明", "", []any{markdown("在飞书云文档评论中 @ 机器人并说明任务。完成后，机器人会在同一条评论下回复。")})
	if a := d.Access; a != nil && d.Home.Group {
		section("access", "当前群访问设置", map[bool]string{true: "已启用", false: "未启用"}[a.GroupAllowed], cardElements(accessPanel(*a, nil)))
		elements = append(elements, markdown("请在私聊中打开 /config 管理其他设置。"))
	}
	if c := d.Config; c != nil {
		elements = append(elements, markdown("**管理员设置**"))
		section("workspaces", "工作目录", shortLabel(d.Workspaces.CWD, 32), cardElements(workspacePanel(*d.Workspaces)))
		settings := ConfigFormOptions{
			DefaultWorkspace: c.DefaultWorkspace, MessageReply: MessageReplyMode(c.MessageReply),
			ShowToolCalls: c.ShowToolCalls, CotMessages: CotMessagesMode(c.CotMessages),
			MaxConcurrentRuns: c.MaxConcurrentRuns, RunIdleTimeoutMinutes: c.RunIdleTimeoutMinutes,
			RequireMentionInGroup: c.RequireMentionInGroup, LarkCLIIdentity: LarkCLIIdentityPreset(c.LarkCLIIdentity),
		}
		if settings.LarkCLIIdentity == "" {
			settings.LarkCLIIdentity = LarkCLIIdentityBotOnly
		}
		reply := "消息卡片"
		if settings.MessageReply == MessageReplyText {
			reply = "纯文本"
		}
		section("messages", "消息设置", reply+" · "+cotMessagesLabel(settings.CotMessages), settingsForm("messages", messageFields(settings), d.Access.CanSaveAccess))
		section("runtime", "运行设置", fmt.Sprintf("并发 %d · 默认超时%s", c.MaxConcurrentRuns, runIdleTimeoutLabel(c.RunIdleTimeoutMinutes)), settingsForm("runtime", runtimeFields(settings), d.Access.CanSaveAccess))
		a := d.Access
		section("access", "访问控制", fmt.Sprintf("%d 位用户 · %d 个群聊", len(a.Users), len(a.Groups)), cardElements(accessPanel(*a, o.Known)))
		account := []any{markdown("未配置凭据存储，无法更换应用账号。")}
		if d.CanChangeAccount {
			account = accountFields(AccountFormOptions{InitialTenant: TenantBrand(d.Account.Tenant), PrefillAppID: d.Account.AppID}, true)
		}
		section("account", "应用账号", maskAppID(d.Account.AppID), account)
		section("comments", "评论任务", fmt.Sprintf("%d 个运行中", len(d.Comments.Choices)), cardElements(timeoutCard(*d.Comments)))
		section("services", "服务管理", fmt.Sprintf("%d 个进程", len(d.Services.Choices)), cardElements(servicePanel(*d.Services)))
	}
	elements = append(elements, markdown("快捷命令　/config · /status · /stop"))
	card := card2("操作面板", elements)
	card["header"] = map[string]any{"title": plainText("操作面板 · " + d.Home.Profile), "template": "blue"}
	fitDashboard(card, rows, o.Focus)
	return card
}

func settingsForm(name string, fields []any, writable bool) []any {
	if !writable {
		return []any{markdown("未配置 ConfigPath，无法保存设置。")}
	}
	fields = append(fields, callbackButton("保存设置", "primary", map[string]any{"cmd": "config.submit"}, name+"_submit", true))
	return []any{panelForm(name, fields...)}
}

func shortLabel(s string, limit int) string {
	r := []rune(strings.Join(strings.Fields(s), " "))
	if len(r) > limit {
		return string(r[:limit-1]) + "…"
	}
	return string(r)
}

func refreshButton(label, section string) map[string]any {
	return callbackButton(label, "default", map[string]any{"cmd": "config", "refresh": section}, "", false)
}

func dashboardHistory(history *commands.ResumeView, info commands.QueryInfo) []any {
	var choices []panel.Choice
	if history != nil {
		for _, e := range history.Entries {
			label := shortLabel(cmp.Or(e.Preview, e.DisplayID, "历史会话"), 42)
			if e.UpdatedAt > 0 {
				label = time.UnixMilli(e.UpdatedAt).Format("01-02 15:04") + " · " + label
			}
			if e.Current {
				label = "当前 · " + label
			}
			choices = append(choices, panel.Choice{Label: label, Value: e.Token})
		}
	}
	var body []any
	if info.Source == "unavailable" {
		body = append(body, markdown("暂时无法获取历史会话，请点击下方按钮刷新。"))
	} else if info.Source == "stale" {
		body = append(body, markdown(snapshotLabel(info)))
	} else if len(choices) == 0 {
		body = append(body, markdown("当前目录暂无可用的历史会话。"))
	}
	if len(choices) > 0 {
		body = append(body, panelForm("history", panelSelect("session", "选择历史会话", choices), confirmAction(panelSubmit("恢复会话", "resume"), "将停止当前任务并恢复选中的会话。")))
	}
	return append(body, refreshButton("刷新历史会话", "history"))
}

// CardKit accepts a collapsible panel as a child of a top-level form.
// Its inverse (a form inside the panel) is rejected with 200621.
func dashboardSection(label string, body []any, expanded bool) map[string]any {
	var outer map[string]any
	var children []any
	for _, element := range body {
		node, _ := element.(map[string]any)
		if node["tag"] == "form" {
			outer = node
			children = append(children, node["elements"].([]any)...)
		} else {
			children = append(children, element)
		}
	}
	block := collapsedAccessPanel(label, children)
	block["expanded"] = expanded
	if outer == nil {
		return block
	}
	outer["elements"] = []any{block}
	return outer
}

func dashboardButton(label, key string, open bool) map[string]any {
	icon := "　⌄"
	if open {
		icon = "　⌃"
	}
	b := callbackButton(label+icon, "default", map[string]any{"cmd": "config", "dashboard": key, "navigate": true}, "", false)
	b["width"] = "fill"
	return b
}
