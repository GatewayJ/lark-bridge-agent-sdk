package profile

import (
	"encoding/json"
	"math"
	"testing"
)

func TestPromptContextMaxBytes(t *testing.T) {
	for _, tc := range []struct {
		name  string
		value any
		want  int
	}{
		{"default", nil, 16384},
		{"JSON", float64(8192), 8192},
		{"JSON number", json.Number("32768"), 32768},
		{"minimum", 1, 4096},
		{"maximum", int64(1 << 40), 4 * 1024 * 1024},
		{"negative", -1, 16384},
		{"infinite", math.Inf(1), 16384},
		{"invalid", json.Number("invalid"), 16384},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := PromptContextMaxBytes(map[string]any{"promptContextMaxBytes": tc.value}); got != tc.want {
				t.Fatalf("got %d, want %d", got, tc.want)
			}
		})
	}
}
