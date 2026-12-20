package cardkit

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/GatewayJ/lark-bridge-agent-sdk/internal/app/commands"
	"github.com/GatewayJ/lark-bridge-agent-sdk/internal/app/panel"
)

func TestDashboardAdminSectionsAndBudget(t *testing.T) {
	d := commands.Dashboard{
		Home:    panel.View{Admin: true, Codex: true, Profile: "codex", CanCreateChat: true},
		Status:  &commands.StatusView{ActiveRun: true, ChatMode: commands.ChatModeP2P, Model: "model-1", Effort: "high", CodexUsage: "5 小时额度：已使用 28%；重置时间 2026-12-24 19:00 UTC\ncredits 余额：12.45", LarkCLIStatus: commands.LarkCLIStatusUserReady},
		Model:   &commands.ModelView{Dynamic: true, Codex: true, Default: "model-1", Efforts: []string{"high", "low"}},
		History: &commands.ResumeView{Entries: []commands.ResumeEntry{{Token: "nonce", Preview: "测试项目"}}},
		Timeout: panel.View{Page: "timeout"}, Config: &commands.ConfigSnapshotView{MessageReply: "markdown", CotMessages: "brief", LarkCLIIdentity: "bot-only"},
		Account: &commands.AccountView{AppID: "cli_test"}, CanChangeAccount: true,
		Access: &panel.View{CanSaveAccess: true}, Services: &panel.View{Page: "services"}, Workspaces: &panel.View{Page: "workspaces"}, Comments: &panel.View{Page: "comments"},
	}
	for n := 0; n < 18; n++ {
		id := fmt.Sprintf("model-%d", n)
		d.Model.Options = append(d.Model.Options, id)
		choice := panel.Choice{Label: id, Value: id}
		d.Workspaces.Choices = append(d.Workspaces.Choices, choice)
		d.Comments.Choices = append(d.Comments.Choices, choice)
		d.Services.Choices = append(d.Services.Choices, choice)
	}
	for key, cmd := range map[string]string{"status": "config", "model": "model.pick", "history": "panel.resume", "comments": "panel.commentTimeout", "workspaces": "panel.use", "services": "panel.exit", "account": "account.submit", "access": "panel.grant", "messages": "config.submit", "runtime": "config.submit", "chat": "panel.chatCreate", "timeout": "panel.timeoutSave"} {
		t.Run(key, func(t *testing.T) {
			card := DashboardCard(DashboardOptions{Data: d, Focus: key})
			raw, err := json.Marshal(card)
			if err != nil || len(raw) > 29000 || strings.Count(string(raw), `"tag":`) > 200 {
				t.Fatalf("invalid card: %v, bytes %d tags %d", err, len(raw), strings.Count(string(raw), `"tag":`))
			}
			if err := ValidateDashboard(card); err != nil {
				t.Fatal(err)
			}
			open := 0
			for _, v := range cardElements(card) {
				block := v.(map[string]any)
				if block["tag"] == "form" {
					if key == "model" && block["name"] == "model_form" {
						if !strings.Contains(string(raw), `"cmd":"model.pick"`) || !strings.Contains(string(raw), `"cmd":"model.submit"`) {
							t.Fatal("missing dynamic controls")
						}
						open++
						continue
					}
					block = block["elements"].([]any)[0].(map[string]any)
				}
				if block["expanded"] != true {
					continue
				}
				open++
				b, _ := json.Marshal(block)
				if !strings.Contains(string(b), `"dashboard":"`+key+`"`) || !strings.Contains(string(b), `"cmd":"`+cmd+`"`) {
					t.Fatalf("missing action %s in %s", cmd, key)
				}
			}
			if open != 1 {
				t.Fatalf("expanded sections: %d", open)
			}
			for _, part := range []string{"运行状态", "运行中", "5 小时额度", "▰▰▰▱", "2026-12-24 19:00 UTC", "credits 余额：12.45", "用户已授权", "工作目录", "消息设置", "应用账号", "服务管理", "评论任务"} {
				if !strings.Contains(string(raw), part) {
					t.Errorf("missing %q", part)
				}
			}
		})
	}
}

func TestDashboardGroupPrivacy(t *testing.T) {
	data := commands.Dashboard{Home: panel.View{Group: true, Admin: true}, Model: &commands.ModelView{}, Status: &commands.StatusView{ChatMode: commands.ChatModeGroup, CodexUsage: "private quota", SessionID: "session_private", CWD: "/private", ActiveScopes: []string{"oc_private"}}, Access: &panel.View{Group: true, CanSaveAccess: true}, Timeout: panel.View{Page: "timeout"}}
	card := DashboardCard(DashboardOptions{Data: data})
	if err := ValidateDashboard(card); err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(card)
	if cardElements(card)[0].(map[string]any)["expanded"] != true || !strings.Contains(string(raw), "panel.addGroup") {
		t.Fatal("missing group controls")
	}
	for _, secret := range []string{"private", "恢复会话", "访问控制", "管理员设置", "应用账号", "panel.grant", "compact", "推理级别"} {
		if strings.Contains(string(raw), secret) {
			t.Fatalf("unexpected %q", secret)
		}
	}
}

func TestDashboardRejectsInvalidCardKitStructure(t *testing.T) {
	form := panelForm("test", panelSubmit("保存", "save"))
	for name, card := range map[string]JSONCard{
		"nested form":    card2("config", []any{collapsedAccessPanel("settings", []any{form})}),
		"duplicate form": card2("config", []any{form, form}),
		"missing form":   card2("config", []any{panelSubmit("保存", "save")}),
		"oversized":      card2("config", []any{markdown(strings.Repeat("x", dashboardBytes))}),
		"empty":          {},
	} {
		if err := ValidateDashboard(card); err == nil {
			t.Errorf("accepted %s", name)
		}
	}
}

func TestDashboardRefreshAndStaleData(t *testing.T) {
	info := commands.QueryInfo{Source: "stale", Failure: "timeout", UpdatedAt: time.Date(2026, 12, 20, 12, 30, 5, 0, time.UTC)}
	d := commands.Dashboard{Home: panel.View{Codex: true}, Status: &commands.StatusView{CodexUsage: "已使用 25%"}, Model: &commands.ModelView{Codex: true}, Timeout: panel.View{Page: "timeout"}, Queries: commands.DashboardQueries{Usage: info, History: commands.QueryInfo{Source: "unavailable"}}}
	card := DashboardCard(DashboardOptions{Data: d})
	if err := ValidateDashboard(card); err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(card)
	for _, want := range []string{"刷新失败", "12-20 12:30:05 UTC", "已使用 25%", "暂时无法获取历史会话", `"refresh":"status"`, `"refresh":"history"`} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("missing %q", want)
		}
	}
	if strings.Contains(string(raw), "暂无可用的历史会话") {
		t.Fatal("query failure shown as empty history")
	}
}
