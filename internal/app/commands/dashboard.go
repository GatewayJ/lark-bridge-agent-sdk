package commands

import (
	"context"
	"sync"

	"github.com/GatewayJ/lark-bridge-agent-sdk/internal/app/configstore"
	"github.com/GatewayJ/lark-bridge-agent-sdk/internal/app/panel"
)

// Dashboard is a request-scoped snapshot. Only include data the operator may
// display in the destination chat, even when a previously sent card is stale.
type Dashboard struct {
	Home                                   panel.View
	Queries                                DashboardQueries
	Status                                 *StatusView
	Model                                  *ModelView
	Timeout                                panel.View
	History                                *ResumeView
	Config                                 *ConfigSnapshotView
	Account                                *AccountView
	Access, Workspaces, Comments, Services *panel.View
	CanChangeAccount                       bool
}

type DashboardMode int

const (
	DashboardOpen DashboardMode = iota
	DashboardEdit
	DashboardRefreshStatus
	DashboardRefreshHistory
	DashboardWorkspace
	DashboardModel
)

type queryPlan struct {
	models, usage, history queryMode
}

func (mode DashboardMode) plan() queryPlan {
	plan := queryPlan{models: queryCached, usage: queryCached, history: queryCached}
	switch mode {
	case DashboardOpen:
		return queryPlan{}
	case DashboardRefreshStatus:
		plan.models, plan.usage = queryRefresh, queryRefresh
	case DashboardRefreshHistory:
		plan.history = queryRefresh
	case DashboardWorkspace:
		plan.models, plan.history = queryNormal, queryNormal
	case DashboardModel:
		plan.models = queryNormal
	}
	return plan
}

func (s *Service) Dashboard(ctx context.Context, req Request) (Dashboard, error) {
	return s.DashboardForAction(ctx, req, DashboardOpen)
}

func (s *Service) DashboardForAction(ctx context.Context, req Request, mode DashboardMode) (Dashboard, error) {
	home := s.panelPermissions(req)
	d := Dashboard{Home: home, Timeout: panel.View{Page: "timeout", GlobalMinutes: int(s.opts.GlobalIdleTimeout.Minutes())}}
	if s.opts.Sessions != nil {
		if m, ok := s.opts.Sessions.GetIdleTimeoutMinutes(req.ScopeID); ok {
			d.Timeout.Minutes = &m
		}
	}
	plan := mode.plan()
	var wg sync.WaitGroup
	if !home.Group {
		wg.Add(1)
		go func() {
			defer wg.Done()
			history, err := s.resumeList(ctx, req, 5, plan.history, &d.Queries.History)
			if err != nil {
				d.Queries.History = QueryInfo{Source: "unavailable", Failure: "history"}
			}
			d.History = history.Resume
		}()
	}
	var err error
	d.Status, d.Model, err = s.statusSnapshot(ctx, req, !home.Group, plan, &d.Queries)
	wg.Wait()
	if err != nil {
		return Dashboard{}, err
	}
	if !home.Admin {
		return d, nil
	}
	d.Access = s.adminPanel(req, "access")
	if home.Group {
		return d, nil
	}
	d.Workspaces = s.adminPanel(req, "workspaces")
	d.Comments = s.adminPanel(req, "comments")
	d.Services = s.adminPanel(req, "services")
	settings := configSnapshotFromDomain(s.opts.ProfileConfig)
	d.Config = &settings
	d.Account = &AccountView{SecretRedacted: true}
	if s.opts.ConfigPath != "" {
		snapshot, err := configstore.Load(s.opts.ConfigPath, s.configLoadOptions())
		if err != nil {
			return Dashboard{}, err
		}
		settings = configSnapshotFromStore(snapshot.Profile)
		app := snapshot.Profile.Accounts.App
		d.Account.AppID = app.ID
		d.Account.Tenant = string(app.Tenant)
		d.CanChangeAccount = s.opts.Keystore != nil
	}
	return d, nil
}
