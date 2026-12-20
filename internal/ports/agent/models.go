package agent

import "slices"

type ModelCatalog struct {
	DefaultModel     string
	ConfiguredEffort string
	Models           []ModelInfo
}

type ModelInfo struct {
	Model                     string
	IsDefault                 bool
	DefaultReasoningEffort    string
	SupportedReasoningEfforts []struct{ ReasoningEffort string }
}

func (c ModelCatalog) Efforts(model string) ([]string, string) {
	if model == "" {
		model = c.DefaultModel
	}
	for _, info := range c.Models {
		if info.Model != model {
			continue
		}
		var levels []string
		for _, opt := range info.SupportedReasoningEfforts {
			if opt.ReasoningEffort != "" && !slices.Contains(levels, opt.ReasoningEffort) {
				levels = append(levels, opt.ReasoningEffort)
			}
		}
		if slices.Contains(levels, c.ConfiguredEffort) {
			return levels, c.ConfiguredEffort
		}
		return levels, info.DefaultReasoningEffort
	}
	return nil, c.ConfiguredEffort
}
