package cardkit

import (
	"fmt"
	"strconv"

	"github.com/GatewayJ/lark-bridge-agent-sdk/internal/app/panel"
)

func panelButton(label, command string) map[string]any {
	return callbackButton(label, "default", map[string]any{"cmd": command}, "", false)
}

func panelSubmit(label, action string) map[string]any {
	return callbackButton(label, "primary", map[string]any{"cmd": "panel." + action}, action+"_btn", true)
}

func confirmAction(button map[string]any, text string) map[string]any {
	button["confirm"] = map[string]any{"title": plainText("确认操作"), "text": plainText(text)}
	button["type"] = "danger"
	return button
}

func buttonRow(buttons ...map[string]any) map[string]any {
	cols := make([]any, 0, len(buttons))
	for _, b := range buttons {
		cols = append(cols, buttonColumn(b))
	}
	return columnSet(cols)
}

func panelForm(name string, fields ...any) map[string]any {
	return map[string]any{"tag": "form", "name": name + "_form", "elements": fields}
}

func panelSelect(name, placeholder string, choices []panel.Choice) map[string]any {
	options := make([]any, 0, len(choices))
	for _, choice := range choices {
		options = append(options, option(choice.Label, choice.Value))
	}
	return map[string]any{"tag": "select_static", "name": name, "placeholder": plainText(placeholder), "options": options}
}

// WithPanelBack adds navigation outside the form so it never submits edited fields.
func WithPanelBack(card JSONCard) JSONCard {
	body, ok := card["body"].(map[string]any)
	if ok {
		elements, _ := body["elements"].([]any)
		body["elements"] = append(elements, hr(), panelButton("返回操作面板", "config"))
	}
	return card
}

func PanelCard(view panel.View, known []KnownChat, feedback string) JSONCard {
	card := renderPanel(view, known)
	if feedback != "" && view.Page != "home" {
		body := card["body"].(map[string]any)
		body["elements"] = append([]any{markdown(feedback), hr()}, body["elements"].([]any)...)
	}
	return card
}

func renderPanel(view panel.View, known []KnownChat) JSONCard {
	switch view.Page {
	case "home":
		return panelHome(view)
	case "chat":
		return card2("新建群聊", []any{
			markdown("**新建群聊**\n邀请你加入新群，并在当前工作目录开始新会话。"),
			panelForm("chat", textInput("chat_name", "", "群名称（选填）"), panelSubmit("创建群聊", "chatCreate")),
		})
	case "timeout", "comments":
		return timeoutCard(view)
	case "workspaces":
		return workspacePanel(view)
	case "services":
		return servicePanel(view)
	case "access":
		return accessPanel(view, known)
	default:
		return card2("操作已失效", []any{markdown("请返回操作面板重新选择。")})
	}
}

func panelHome(view panel.View) JSONCard {
	title := "**操作面板**"
	if view.Profile != "" {
		title += " · " + escapeMD(view.Profile)
	}
	model := "选择模型"
	if view.Codex {
		model = "模型与推理级别"
	}
	session := []map[string]any{confirmAction(panelButton("新会话", "new"), "将停止当前任务、取消排队消息并开始新会话。")}
	if !view.Group {
		session = append(session, panelButton("恢复会话", "resume"))
	}
	if view.Codex {
		session = append(session, panelButton("压缩会话", "compact"))
	}
	elements := []any{
		markdown(title + "\n当前会话"),
		buttonRow(panelButton(model, "model"), panelButton("超时设置", "panel.timeout")),
		buttonRow(panelButton("查看状态", "status"), panelButton("停止任务", "panel.stop")),
	}
	more := []map[string]any{panelButton("文档使用说明", "doc")}
	if view.CanCreateChat {
		more = append(more, panelButton("新建群聊", "panel.chat"))
	}
	elements = append(elements, collapsedAccessPanel("**会话管理**", []any{buttonRow(session...), buttonRow(more...)}))
	if view.Admin && view.Group {
		elements = append(elements, panelButton("当前群访问设置", "panel.access"), markdown("其他管理功能请在私聊中打开 `/config`。"))
	} else if view.Admin {
		elements = append(elements, collapsedAccessPanel("**管理员设置**", []any{
			buttonRow(panelButton("工作目录", "panel.workspaces"), panelButton("消息与运行设置", "config.form")),
			buttonRow(panelButton("访问控制", "panel.access"), panelButton("应用账号", "account")),
			buttonRow(panelButton("服务管理", "panel.services"), panelButton("评论任务", "panel.comments")),
		}))
	}
	elements = append(elements, markdown("`/config` 打开面板 · `/status` 查看状态 · `/stop` 停止任务"))
	return card2("操作面板", elements)
}

func timeoutCard(v panel.View) JSONCard {
	title := "会话超时"
	mode, minutes := "default", ""
	global := "关闭"
	if v.GlobalMinutes > 0 {
		global = fmt.Sprintf("%d 分钟", v.GlobalMinutes)
	}
	if v.Minutes != nil {
		mode = "off"
		if *v.Minutes > 0 {
			mode, minutes = "custom", strconv.Itoa(*v.Minutes)
		}
	}
	var fields []any
	buttons := buttonRow(panelSubmit("保存设置", "timeoutSave"))
	if v.Page == "comments" {
		title = "评论任务"
		if len(v.Choices) == 0 {
			return card2(title, []any{markdown("当前没有运行中的评论任务。"), panelButton("刷新列表", "panel.comments")})
		}
		fields = append(fields, markdown("超时设置适用于同一条评论的当前任务和后续回复。停止操作仅影响选中的任务。"), panelSelect("comment", "选择正在运行的评论任务", v.Choices))
		buttons = buttonRow(panelSubmit("保存超时设置", "commentTimeout"), confirmAction(panelSubmit("停止任务", "commentStop"), "停止选中的评论任务？"))
	}
	fields = append(fields, selectStatic("timeout_mode", mode, []any{option("跟随全局设置", "default"), option("关闭超时", "off"), option("自定义时长", "custom")}),
		textInput("minutes", minutes, "自定义时填写 1 至 120 分钟"), buttons)
	return card2(title, []any{markdown("**" + title + "**\n超过指定时间没有输出时，自动停止任务。全局设置为" + global + "。"), panelForm("timeout", fields...)})
}

func workspacePanel(v panel.View) JSONCard {
	fields := []any{markdown("**切换工作目录**"), textInput("path", "", "绝对路径或 ~/目录"),
		confirmAction(panelSubmit("切换目录", "directory"), "切换目录将停止当前任务并开始新会话。"),
		hr(), markdown("**保存当前目录**"), textInput("name", "", "填写目录名称"), panelSubmit("保存名称", "save")}
	if len(v.Choices) > 0 {
		fields = append(fields, hr(), markdown("**已保存的目录**"), panelSelect("workspace", "选择目录", v.Choices),
			buttonRow(confirmAction(panelSubmit("使用目录", "use"), "切换目录将停止当前任务并开始新会话。"),
				confirmAction(panelSubmit("移除名称", "remove"), "只移除目录名称，保留本地文件。")))
	}
	return card2("工作目录", []any{markdown("**当前目录**\n`" + escapeCode(v.CWD) + "`"), panelForm("workspace", fields...)})
}

func servicePanel(v panel.View) JSONCard {
	elements := []any{markdown("**服务管理**"), buttonRow(panelButton("进程列表", "ps"), panelButton("运行诊断", "doctor")),
		markdown("**重新连接当前服务**"), buttonRow(panelButton("任务结束后重连", "reconnect.--wait"), confirmAction(panelButton("立即重连", "reconnect"), "将停止当前服务中的所有任务并重新连接。"))}
	if len(v.Choices) > 0 {
		elements = append(elements, hr(), panelForm("process", panelSelect("process", "选择要停止的服务", v.Choices),
			confirmAction(panelSubmit("停止服务", "exit"), "服务停止后将无法接收消息。确认停止所选服务？")))
	}
	return card2("服务管理", elements)
}

func accessPanel(v panel.View, known []KnownChat) JSONCard {
	if v.Group {
		info := "当前群尚未启用机器人。"
		action := panelButton("添加当前群", "panel.addGroup")
		if v.GroupAllowed {
			info = "当前群已启用机器人。"
			action = confirmAction(panelButton("移除当前群", "panel.removeGroup"), "停止响应当前群的普通成员？")
		}
		elements := []any{markdown("**当前群访问设置**\n" + info)}
		if v.CanSaveAccess {
			elements = append(elements, action)
		} else {
			elements = append(elements, markdown("未配置 ConfigPath，无法保存访问名单。"))
		}
		return card2("当前群访问设置", elements)
	}
	elements := []any{markdown("**访问控制**"),
		collapsedAccessPanel("**当前名单**", []any{
			markdown(fmt.Sprintf("**允许私聊（%d）**\n%s\n**管理员（%d）**\n%s", len(v.Users), atMentionLine(v.Users), len(v.Admins), atMentionLine(v.Admins))),
			markdown(fmt.Sprintf("**响应群聊（%d）**\n%s", len(v.Groups), chatList(v.Groups, known))),
		})}
	if !v.CanSaveAccess {
		return card2("访问控制", append(elements, markdown("未配置 ConfigPath，访问名单仅供查看。")))
	}
	elements = append(elements, panelForm("membership", selectStatic("role", "user", []any{option("允许私聊的用户", "user"), option("管理员", "admin")}),
		map[string]any{"tag": "select_person", "name": "person", "placeholder": plainText("选择成员")},
		textInput("open_id", "", "也可以填写成员的 Open ID"),
		buttonRow(panelSubmit("添加成员", "grant"), confirmAction(panelSubmit("移除成员", "revoke"), "从所选名单移除该成员？"))), hr(), markdown("在目标群里打开操作面板，可以添加或移除该群。"),
		confirmAction(panelButton("添加全部群聊", "panel.allGroups"), "允许机器人所在的全部群聊使用服务？"))
	return card2("访问控制", elements)
}
