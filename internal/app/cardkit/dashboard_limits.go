package cardkit

import "encoding/json"

// CardKit counts text nodes as well as controls. On large cards, render
// less frequently used sections on the same message when their row is clicked.
const (
	dashboardBytes = 29000
	dashboardTags  = 200
)

type dashboardRow struct {
	index int
	label string
}

func tagCount(node any) int {
	n := 0
	switch x := node.(type) {
	case []any:
		for _, v := range x {
			n += tagCount(v)
		}
	case map[string]any:
		if _, found := x["tag"]; found {
			n++
		}
		for _, v := range x {
			n += tagCount(v)
		}
	}
	return n
}

func fitDashboard(card JSONCard, rows map[string]dashboardRow, focus string) {
	body := cardElements(card)
	for _, key := range []string{"services", "account", "comments", "workspaces", "access", "runtime", "messages", "history", "chat", "timeout", "model", "docs"} {
		row, ok := rows[key]
		if !ok || key == focus {
			continue
		}
		if tagCount(map[string]any(card)) <= dashboardTags {
			raw, _ := json.Marshal(card)
			if len(raw) <= dashboardBytes {
				return
			}
		}
		body[row.index] = dashboardButton(row.label, key, false)
	}
}
