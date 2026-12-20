package commands

import (
	"cmp"
	"context"
	"regexp"
	"slices"
	"strings"
	"time"

	appsession "github.com/GatewayJ/lark-bridge-agent-sdk/internal/app/session"
	"github.com/GatewayJ/lark-bridge-agent-sdk/internal/domain/capability"
	agentport "github.com/GatewayJ/lark-bridge-agent-sdk/internal/ports/agent"
)

const modelUsage = "发送 `/model <模型名称>` 指定当前会话的模型，发送 `/model default` 恢复默认设置。"

var modelNamePattern = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._:/@+\[\]-]*$`)

func (s *Service) handleModel(ctx context.Context, req Request) (Response, error) {
	if req.ScopeID == "" || s.opts.SessionCatalog == nil {
		return message(req.Command, "当前会话无法保存模型设置。"), nil
	}
	identity, _, ok, explanation, err := s.catalogIdentity(req)
	if err != nil {
		return Response{}, err
	}
	if !ok {
		return message(req.Command, explanation), nil
	}
	model := strings.TrimSpace(req.Args)
	current := s.opts.SessionCatalog.CurrentFor(identity)
	preview := false
	effort := ""
	if req.FromCard && model != "" {
		action, arg, _ := strings.Cut(model, " ")
		if action != "submit" && action != "pick" {
			return message(req.Command, "无效的模型操作。"), nil
		}
		preview = action == "pick"
		model = arg
		if model == "" {
			model, _ = req.FormValue["model"].(string)
		}
		if model == "" {
			return message(req.Command, "请选择模型。"), nil
		}
		if v, ok := req.FormValue["effort"]; ok {
			effort, _ = v.(string)
			if effort == "" {
				return message(req.Command, "请选择推理级别。"), nil
			}
			if effort == "default" {
				effort = ""
			}
		}
	} else if model == "" {
		return modelResponse(req.Command, s.modelPicker(ctx, identity.CWDRealpath, current)), nil
	}
	if strings.EqualFold(model, "default") {
		model = ""
	} else if !modelNamePattern.MatchString(model) {
		return message(req.Command, "模型名称格式无效。"+modelUsage), nil
	}
	if preview || effort != "" {
		if current.Model != model {
			current.Effort = ""
			current.ReportedModel = ""
		}
		current.Model = model
		view := s.modelPicker(ctx, identity.CWDRealpath, current)
		if preview {
			return modelResponse(req.Command, view), nil
		}
		if !slices.Contains(view.Efforts, effort) {
			return message(req.Command, "所选模型不支持该推理级别，请重新选择。"), nil
		}
	}
	if err := s.opts.SessionCatalog.SetModelAndEffort(identity, model, effort); err != nil {
		return message(req.Command, "保存模型设置失败，当前会话的模型设置保持不变。"), nil
	}
	reply := "当前会话从下一轮开始使用 " + modelLabel(model) + "。"
	if s.opts.Capability.AgentID == capability.IDCodex {
		reply += "推理级别为 " + cmp.Or(effort, "跟随默认") + "。"
	}
	return message(req.Command, reply), nil
}

func modelResponse(command string, view *ModelView) Response {
	resp := message(command, "当前会话使用 "+modelLabel(view.Selected)+"。\n"+modelUsage)
	resp.Kind, resp.Model = ResponseModel, view
	return resp
}

func modelLabel(model string) string {
	if model == "" {
		return "CLI 默认模型"
	}
	return "`" + model + "`"
}

type ModelProvider interface {
	Models(ctx context.Context, cwd string) agentport.ModelCatalog
}

func (s *Service) modelPicker(ctx context.Context, cwd string, current appsession.CatalogEntry) *ModelView {
	view := &ModelView{Selected: current.Model, Codex: s.opts.Capability.AgentID == capability.IDCodex}
	var catalog agentport.ModelCatalog
	if view.Codex && s.opts.Models != nil {
		query, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		catalog = s.opts.Models.Models(query, cwd)
	}
	view.Default = catalog.DefaultModel
	if view.Default == "" && current.Model == "" {
		view.Default = current.ReportedModel
	}
	var models []string
	for _, info := range catalog.Models {
		models = append(models, info.Model)
	}
	if view.Codex {
		view.Dynamic = len(models) > 0
		view.Efforts, view.DefaultEffort = catalog.Efforts(cmp.Or(view.Selected, view.Default))
		if !view.Dynamic {
			models = []string{"gpt-5.2", "gpt-5-codex", "gpt-5"}
			view.Efforts = []string{"low", "medium", "high", "xhigh"}
			if current.Effort != "" && !slices.Contains(view.Efforts, current.Effort) {
				view.Efforts = append(view.Efforts, current.Effort)
			}
		}
		if slices.Contains(view.Efforts, current.Effort) {
			view.Effort = current.Effort
		}
	} else {
		models = []string{"sonnet", "opus", "haiku", "opusplan"}
	}
	for _, id := range append([]string{current.Model, view.Default}, models...) {
		if modelNamePattern.MatchString(id) && !strings.EqualFold(id, "default") && !slices.Contains(view.Options, id) {
			view.Options = append(view.Options, id)
		}
	}
	return view
}
