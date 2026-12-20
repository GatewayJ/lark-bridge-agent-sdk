package commands

import (
	"context"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/GatewayJ/lark-bridge-agent-sdk/internal/app/intake"
	"github.com/GatewayJ/lark-bridge-agent-sdk/internal/app/panel"
	"github.com/GatewayJ/lark-bridge-agent-sdk/internal/domain/capability"
)

const (
	privateSettingsHint = "请在与机器人的私聊中打开 /config 使用此功能。"
	accessReadOnlyHint  = "未配置 ConfigPath，无法保存访问名单。"
)

// Shared chats only expose controls scoped to that chat.
func groupAdminCommand(cmd, args string) bool {
	switch cmd {
	case "/invite", "/remove":
		return strings.EqualFold(strings.TrimSpace(args), "group")
	case "/cd", "/ws":
		return true
	}
	return false
}

var openIDPattern = regexp.MustCompile(`^ou_[a-zA-Z0-9_-]+$`)

func (s *Service) panelPermissions(req Request) panel.View {
	return panel.View{
		Page:          "home",
		Admin:         s.canAdmin(req),
		Group:         req.ChatMode != ChatModeP2P,
		Codex:         s.opts.Capability.AgentID == capability.IDCodex,
		CanCreateChat: s.opts.ChatCreator != nil,
		Profile:       s.opts.ProfileName,
	}
}
func (s *Service) panelHome(req Request) Response {
	view := s.panelPermissions(req)
	help := &HelpView{Commands: []HelpCommand{
		{Command: "/config", Description: "打开操作面板", Supported: true},
		{Command: "/status", Description: "查看当前状态", Supported: true},
		{Command: "/stop", Description: "停止当前任务", Supported: true},
	}}
	var lines []string
	for _, item := range help.Commands {
		lines = append(lines, fmt.Sprintf("`%s` %s", item.Command, item.Description))
	}
	return Response{Handled: true, Command: req.Command, Kind: ResponseHelp, Help: help, Panel: &view, Markdown: strings.Join(lines, "\n")}
}

// Panel actions translate form fields into the same validated commands as text input.
// Only explicitly listed actions can dispatch a command.
func (s *Service) handlePanel(ctx context.Context, req Request) (Response, error) {
	action := req.Args
	invalid := func(text string) (Response, error) { return message("/config", text), nil }
	field := func(key string) string {
		value, _ := req.FormValue[key].(string)
		return strings.TrimSpace(value)
	}
	run := func(command, args string) (Response, error) {
		next := req
		next.CommandText, next.Command, next.Args = "", command, args
		resp, err := s.Handle(ctx, next)
		if err == nil && s.canAdmin(req) {
			switch {
			case resp.Workspace != nil:
				resp.Panel = s.adminPanel(req, "workspaces")
			case resp.Access != nil:
				resp.Panel = s.adminPanel(req, "access")
			}
		}
		return resp, err
	}
	view := &panel.View{Page: action, Group: req.ChatMode != ChatModeP2P}
	show := func() (Response, error) {
		return Response{Handled: true, Command: "/config", Kind: ResponsePanel, Panel: view}, nil
	}
	switch action {
	case "resume":
		token := field("session")
		if view.Group || token == "" || len(strings.Fields(token)) != 1 {
			return invalid("请在私聊中选择有效的历史会话。")
		}
		return run("/resume", "use "+token)
	case "timeout":
		state, err := run("/timeout", "")
		if err != nil {
			return Response{}, err
		}
		view.Minutes, view.GlobalMinutes = state.Timeout.ValueMinutes, state.Timeout.GlobalMinutes
		return show()
	case "timeoutSave":
		value := panelTimeout(req.FormValue, "")
		if value == "" {
			return invalid("请选择超时模式，自定义时长需要填写 1 至 120 之间的整数。")
		}
		return run("/timeout", value)
	case "chat":
		return show()
	case "chatCreate":
		return run("/new", "chat "+field("chat_name"))
	case "stop":
		resp, err := run("/stop", "")
		if resp.Stop != nil {
			resp.NoReply = false
			resp.Markdown = "当前没有运行中的任务。"
			if resp.Stop.Interrupted {
				resp.Markdown = "已请求停止当前任务。"
			}
		}
		return resp, err
	}
	// Every page and action below exposes or changes administrator settings.
	if !s.canAdmin(req) {
		return invalid("❌ 此操作仅管理员可用。")
	}
	if view.Group {
		switch action {
		case "access", "addGroup", "removeGroup":
		default:
			return invalid(privateSettingsHint)
		}
	}
	switch action {
	case "directory":
		if field("path") == "" {
			return invalid("请填写工作目录。")
		}
		return run("/cd", field("path"))
	case "save":
		if field("name") == "" {
			return invalid("请填写目录名称。")
		}
		return run("/ws", "save "+field("name"))
	case "use", "remove":
		name := field("workspace")
		if _, ok := s.listScopedWorkspaces(req)[name]; !ok {
			return invalid("请选择有效的工作目录。")
		}
		return run("/ws", action+" "+name)
	case "addGroup":
		return run("/invite", "group")
	case "removeGroup":
		return run("/remove", "group")
	case "allGroups":
		return run("/invite", "all group")
	case "grant", "revoke":
		role := field("role")
		if role != "user" && role != "admin" {
			return invalid("请选择用户或管理员。")
		}
		id := field("open_id")
		person := field("person")
		if id != "" && person != "" && id != person {
			return invalid("所选成员与填写的 Open ID 不一致。")
		}
		if id == "" {
			id = person
		}
		if !openIDPattern.MatchString(id) {
			return invalid("请选择成员或填写有效的 Open ID。")
		}
		req.Mentions = []Mention{{OpenID: id}}
		if action == "grant" {
			return run("/invite", role)
		}
		return run("/remove", role)
	case "exit":
		id := field("process")
		if id == "" {
			return invalid("请选择要停止的服务。")
		}
		return run("/exit", id)
	case "commentStop", "commentTimeout":
		target := field("comment")
		if !strings.HasPrefix(target, "comment:") || !contains(s.activeScopes(), target) {
			return invalid("该评论任务已经结束，请刷新列表。")
		}
		if action == "commentStop" {
			return run("/stop", target)
		}
		value := panelTimeout(req.FormValue, "comment_")
		if value == "" {
			return invalid("请选择超时模式，自定义时长需要填写 1 至 120 之间的整数。")
		}
		resp, err := run("/timeout", target+" "+value)
		if err == nil && resp.Timeout != nil && !resp.Timeout.Invalid {
			resp.Panel = s.adminPanel(req, "comments")
			resp.Markdown = "已更新这条评论的超时设置，当前任务和后续回复都会使用该设置。"
		}
		return resp, err
	}
	view = s.adminPanel(req, action)
	if view == nil {
		return invalid("操作已失效，请重新打开操作面板。")
	}
	return show()
}

func (s *Service) adminPanel(req Request, page string) *panel.View {
	view := &panel.View{Page: page, Group: req.ChatMode != ChatModeP2P, Admin: true}
	switch page {
	case "workspaces":
		view.CWD = s.effectiveCWD(req)
		for name, path := range s.listScopedWorkspaces(req) {
			view.Choices = append(view.Choices, panel.Choice{Value: name, Label: name + " · " + path})
		}
		sort.Slice(view.Choices, func(i, j int) bool { return view.Choices[i].Value < view.Choices[j].Value })
	case "access":
		a := s.opts.ProfileConfig.Access
		view.CanSaveAccess = s.opts.ConfigPath != ""
		if !view.Group {
			view.Users, view.Admins, view.Groups = a.AllowedUsers, a.Admins, a.AllowedChats
		}
		view.GroupAllowed = contains(a.AllowedChats, req.ChatID)
	case "services":
		for _, p := range s.handlePS(req).PS.Processes {
			if p.ID == "" {
				continue
			}
			label := fmt.Sprintf("%s · %s · PID %d", p.BotName, p.ID, p.PID)
			if p.Current {
				label += "（当前）"
			}
			view.Choices = append(view.Choices, panel.Choice{Value: p.ID, Label: label})
		}
	case "comments":
		view.GlobalMinutes = int(s.opts.GlobalIdleTimeout.Minutes())
		_, scopes := splitScopes(s.activeScopes())
		for _, scope := range scopes {
			label := "跟随全局设置"
			if s.opts.Sessions != nil {
				if m, ok := s.opts.Sessions.GetIdleTimeoutMinutes(intake.CommentThreadKey(scope)); ok {
					label = fmt.Sprintf("%d 分钟", m)
					if m == 0 {
						label = "已关闭超时"
					}
				}
			}
			view.Choices = append(view.Choices, panel.Choice{Value: scope, Label: scope + " · " + label})
		}
	default:
		return nil
	}
	return view
}

func panelTimeout(values map[string]any, prefix string) string {
	if _, ok := values[prefix+"timeout_mode"]; !ok {
		prefix = ""
	}
	mode, _ := values[prefix+"timeout_mode"].(string)
	switch mode {
	case "off", "default":
		return mode
	case "custom":
		minutes, err := strconv.Atoi(strings.TrimSpace(formString(values, prefix+"minutes")))
		if err == nil && minutes >= 1 && minutes <= 120 {
			return strconv.Itoa(minutes)
		}
	}
	return ""
}
