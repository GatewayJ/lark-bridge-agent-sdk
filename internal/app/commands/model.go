package commands

import (
	"regexp"
	"strings"
)

const modelUsage = "发送 `/model <模型名称>` 指定当前会话的模型，发送 `/model default` 恢复默认设置。"

var modelNamePattern = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._:/@+\[\]-]*$`)

func (s *Service) handleModel(req Request) (Response, error) {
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
	if model == "" {
		current := s.opts.SessionCatalog.CurrentFor(identity)
		return message(req.Command, "当前会话使用 "+modelLabel(current.Model)+"。\n"+modelUsage), nil
	}
	if strings.EqualFold(model, "default") {
		model = ""
	} else if !modelNamePattern.MatchString(model) {
		return message(req.Command, "模型名称格式无效。"+modelUsage), nil
	}
	if err := s.opts.SessionCatalog.SetModel(identity, model); err != nil {
		return message(req.Command, "保存模型设置失败，当前会话的模型设置保持不变。"), nil
	}
	return message(req.Command, "当前会话从下一轮开始使用 "+modelLabel(model)+"。"), nil
}

func modelLabel(model string) string {
	if model == "" {
		return "CLI 默认模型"
	}
	return "`" + model + "`"
}
