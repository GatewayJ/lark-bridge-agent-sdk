package cardkit

import "cmp"

type ModelFormOptions struct {
	Effort        string
	DefaultEffort string
	Efforts       []string
	Dynamic       bool
	Codex         bool
	Selected      string
	Default       string
	Options       []string
}

func modelSelect(name, selected, label, defaultValue string, values []string) map[string]any {
	if defaultValue != "" {
		label += "（" + defaultValue + "）"
	}
	options := []any{option(label, "default")}
	for _, id := range values {
		options = append(options, option(id, id))
	}
	return selectStatic(name, cmp.Or(selected, "default"), options)
}

func ModelFormCard(view ModelFormOptions) JSONCard {
	picker := modelSelect("model", view.Selected, "CLI 默认模型", view.Default, view.Options)
	elements := []any{markdown("**选择当前会话的模型**\n提交后从下一轮开始生效。")}
	submit := map[string]any{"cmd": "model.submit"}
	var fields []any
	if view.Dynamic {
		// Standalone selects trigger callbacks immediately. Form fields are sent on submit.
		picker["behaviors"] = []any{map[string]any{"type": "callback", "value": map[string]any{"cmd": "model.pick"}}}
		elements = append(elements, picker)
		submit["arg"] = cmp.Or(view.Selected, "default")
	} else {
		picker["required"] = true
		fields = append(fields, picker)
	}
	if view.Codex {
		effort := modelSelect("effort", view.Effort, "跟随默认", view.DefaultEffort, view.Efforts)
		effort["required"] = true
		fields = append(fields, markdown("**推理级别**"), effort)
	}
	fields = append(fields, callbackButton("确认选择", "primary", submit, "submit_btn", true))
	elements = append(elements, map[string]any{"tag": "form", "name": "model_form", "elements": fields})
	return card2("选择会话模型", elements)
}
