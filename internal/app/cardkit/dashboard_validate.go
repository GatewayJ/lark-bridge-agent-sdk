package cardkit

import (
	"encoding/json"
	"fmt"
)

// ValidateDashboard checks the serialized CardKit tree, including controls
// nested in columns. Fail locally instead of retrying an invalid request.
func ValidateDashboard(card JSONCard) error {
	raw, err := json.Marshal(card)
	if err != nil {
		return err
	}
	if len(raw) > dashboardBytes {
		return fmt.Errorf("dashboard too large: %d bytes", len(raw))
	}
	if count := tagCount(map[string]any(card)); count > dashboardTags {
		return fmt.Errorf("dashboard contains %d elements", count)
	}
	names := map[string]bool{}
	var visit func(any, bool, bool) error
	visit = func(value any, top, inForm bool) error {
		switch node := value.(type) {
		case []any:
			for _, child := range node {
				if err := visit(child, top, inForm); err != nil {
					return err
				}
			}
		case map[string]any:
			switch node["tag"] {
			case "form":
				if !top {
					return fmt.Errorf("dashboard form must be a top-level element")
				}
				name, _ := node["name"].(string)
				if name == "" || names[name] {
					return fmt.Errorf("missing or duplicate dashboard form name")
				}
				names[name] = true
				inForm = true
			case "button":
				if node["form_action_type"] == "submit" && !inForm {
					return fmt.Errorf("dashboard submit button outside form")
				}
			case "select_static":
				if opts, ok := node["options"].([]any); !ok || len(opts) == 0 {
					return fmt.Errorf("dashboard select has no options")
				}
			}
			for _, child := range node {
				if err := visit(child, false, inForm); err != nil {
					return err
				}
			}
		}
		return nil
	}
	body, _ := card["body"].(map[string]any)
	elements, _ := body["elements"].([]any)
	if len(elements) == 0 {
		return fmt.Errorf("empty dashboard")
	}
	return visit(elements, true, false)
}
