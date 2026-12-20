//go:build cardkit_integration

package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/GatewayJ/lark-bridge-agent-sdk/internal/adapters/lark"
	"github.com/GatewayJ/lark-bridge-agent-sdk/internal/app/cardkit"
	"github.com/GatewayJ/lark-bridge-agent-sdk/internal/app/commands"
	"github.com/GatewayJ/lark-bridge-agent-sdk/internal/app/configstore"
	"github.com/GatewayJ/lark-bridge-agent-sdk/internal/app/larkcli"
	"github.com/GatewayJ/lark-bridge-agent-sdk/internal/app/panel"
)

// TestDashboardCardKit creates one unposted card and updates it with synthetic
// data. No chat IDs, conversation content or user credentials go in the card.
// Run with LARK_BRIDGE_CARDKIT_PROFILE set and -tags=cardkit_integration -count=1.
func TestDashboardCardKit(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(home, ".lark-channel")
	profile := os.Getenv("LARK_BRIDGE_CARDKIT_PROFILE")
	if profile == "" {
		t.Skip("set LARK_BRIDGE_CARDKIT_PROFILE to validate an unposted card")
	}
	paths, err := resolveSecretProfilePaths(root, profile)
	if err != nil {
		t.Fatal(err)
	}
	s, err := configstore.Load(filepath.Join(root, "config.json"), configstore.LoadOptions{Profile: profile})
	if err != nil {
		t.Fatal(err)
	}
	cfg := larkcli.AppConfig{Accounts: s.Runtime.Accounts, Secrets: s.Runtime.Secrets}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Second)
	defer cancel()
	secret, err := resolveStartAppSecret(ctx, cfg, paths)
	if err != nil {
		t.Fatal("credential read failed")
	}
	tr, err := lark.NewOAPITransport(lark.OAPITransportOptions{AppID: cfg.Accounts.App.ID, AppSecret: secret, Tenant: string(cfg.Accounts.App.Tenant), DisableWebSocket: true})
	if err != nil {
		t.Fatal("transport init")
	}
	cached := commands.QueryInfo{Source: "stale", Failure: "timeout", UpdatedAt: time.Now()}
	d := commands.Dashboard{
		Queries: commands.DashboardQueries{Models: cached, Usage: cached, History: cached},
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

	var id string
	for n, focus := range []string{"status", "model", "timeout", "services", "workspaces", "access", "account", "comments", "messages", "runtime", "history", "chat", "group", "static"} {
		if focus == "group" {
			focus = "access"
			d.Home.Group = true
			d.Config = nil
			d.Access.Group = true
			d.Access.GroupAllowed = true
		}
		if focus == "static" {
			focus = "model"
			d.Home.Group = false
			d.Access = nil
			d.Model.Dynamic = false
			d.Home.Admin = false
		}
		card := cardkit.DashboardCard(cardkit.DashboardOptions{Data: d, Focus: focus})
		if err = cardkit.ValidateDashboard(card); err != nil {
			t.Fatal(err)
		}
		if n == 0 {
			id, err = tr.CreateCard(ctx, card)
		} else {
			err = tr.UpdateCardByID(ctx, id, card, n+1)
		}
		if err != nil {
			t.Fatalf("section %s %v", focus, err)
		}
		t.Log("validated", focus)
		time.Sleep(160 * time.Millisecond)
	}
}
