package profile

import (
	"encoding/json"
	"math"
	"testing"
	"time"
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

func TestCodexSetupTimeout(t *testing.T) {
	for _, tc := range []struct {
		in   any
		want time.Duration
	}{
		{nil, 0}, {-1, 0}, {math.Inf(1), 0}, {float64(60), time.Minute}, {json.Number("180"), 3 * time.Minute}, {99999, time.Hour},
	} {
		if got := CodexSetupTimeout(map[string]any{"codexSetupTimeoutSeconds": tc.in}); got != tc.want {
			t.Errorf("%v: %v", tc.in, got)
		}
	}
}
