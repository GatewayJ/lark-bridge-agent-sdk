package cardkit

import (
	"cmp"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"

	"github.com/GatewayJ/lark-bridge-agent-sdk/internal/app/commands"
)

// Keep the original labels, credits and reset times, including unknown windows.
var usagePercent = regexp.MustCompile("已使用 ([0-9]+(?:[.][0-9]+)?)%")

func dashboardUsage(usage string) string {
	return usagePercent.ReplaceAllStringFunc(escapeMD(usage), func(label string) string {
		p, err := strconv.ParseFloat(strings.TrimSuffix(strings.TrimPrefix(label, "已使用 "), "%"), 64)
		if err != nil || p > 100 {
			return label
		}
		n := int(math.Round(p / 10))
		return label + "  " + strings.Repeat("▰", n) + strings.Repeat("▱", 10-n)
	})
}

func snapshotLabel(info commands.QueryInfo) string {
	label := "更新于 " + info.UpdatedAt.Format("01-02 15:04:05 MST")
	if info.Source == "stale" {
		if info.Failure != "" {
			return "刷新失败，显示缓存记录 · " + label
		}
		return "缓存记录 · " + label
	}
	return label
}

func dashboardStatus(d commands.Dashboard) []any {
	s := d.Status
	var lines []string
	add := func(label, value string) {
		lines = append(lines, "**"+label+"**　"+escapeMD(cmp.Or(value, "未设置")))
	}
	add("Agent", s.AgentName+"　·　"+s.ProfileName)
	model := cmp.Or(s.Model, "CLI 默认模型")
	if s.Effort != "" {
		model += "　·　推理级别 " + s.Effort
	}
	add("模型", model)
	switch d.Queries.Models.Source {
	case "stale":
		lines = append(lines, "模型列表 · "+snapshotLabel(d.Queries.Models))
	case "unavailable":
		lines = append(lines, "暂时无法获取模型列表，请点击「刷新状态」重试。")
	}
	if !d.Home.Group {
		lines = append(lines, "**工作目录**　`"+escapeCode(cmp.Or(s.CWD, "未设置"))+"`")
		id := cmp.Or(s.EmptySessionText, "未建立")
		if s.SessionID != "" {
			id = shortID(s.SessionID)
		}
		if s.SessionStale {
			id += "（目录已变更，下次将新建会话）"
		}
		add("会话 ID", id)
		add("运行权限", s.RuntimeAccess.Value)
	}
	q := s.Queue
	if q.Cap > 0 {
		add("任务队列", fmt.Sprintf("%d / %d 运行中　·　%d 等待", q.Active, q.Cap, q.Waiting))
	} else {
		add("任务队列", fmt.Sprintf("%d 运行中　·　%d 等待", q.Active, q.Waiting))
	}
	if d.Home.Codex && !d.Home.Group {
		lines = append(lines, "\n**Codex 账户额度**", dashboardUsage(cmp.Or(s.CodexUsage, "暂时无法获取")))
		if !d.Queries.Usage.UpdatedAt.IsZero() {
			lines = append(lines, snapshotLabel(d.Queries.Usage))
		} else if d.Queries.Usage.Source == "unavailable" {
			lines = append(lines, "请检查 Codex 登录状态和网络连接，点击「刷新状态」重试。")
		}
	}
	mode := map[commands.ChatMode]string{commands.ChatModeP2P: "私聊", commands.ChatModeGroup: "群聊", commands.ChatModeTopic: "话题"}[s.ChatMode]
	cli := map[commands.LarkCLIStatus]string{commands.LarkCLIStatusApp: "应用身份", commands.LarkCLIStatusUserReady: "用户已授权", commands.LarkCLIStatusUserMissing: "用户未授权", commands.LarkCLIStatusCheckFailed: "检查失败"}[s.LarkCLIStatus]
	lines = append(lines, "\n**飞书状态**")
	add("聊天类型", mode)
	add("Lark CLI", cmp.Or(cli, string(s.LarkCLIStatus), "暂时无法获取"))
	if d.Config != nil {
		identity := "仅应用身份"
		if d.Config.LarkCLIIdentity == "user-default" {
			identity = "允许用户身份"
		}
		add("身份策略", identity)
		add("Owner API", s.OwnerState)
	}
	elements := []any{markdown(strings.Join(lines, "\n"))}
	if d.Config != nil {
		scopes := fmt.Sprintf("当前会话　%s\n运行中的会话　%s\n运行中的评论　%s", s.Scope, cmp.Or(strings.Join(s.ActiveScopes, "、"), "无"), cmp.Or(strings.Join(s.ActiveCommentScopes, "、"), "无"))
		elements = append(elements, collapsedAccessPanel("查看任务范围", []any{markdown(escapeMD(scopes))}))
	}
	return append(elements, refreshButton("刷新状态", "status"))
}
