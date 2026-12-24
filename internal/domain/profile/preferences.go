package profile

import (
	"encoding/json"
	"math"
	"time"
)

func PromptContextMaxBytes(preferences map[string]any) int {
	value := float64(0)
	switch raw := preferences["promptContextMaxBytes"].(type) {
	case int:
		value = float64(raw)
	case int64:
		value = float64(raw)
	case float64:
		value = raw
	case json.Number:
		value, _ = raw.Float64()
	}
	if math.IsNaN(value) || math.IsInf(value, 0) || value <= 0 {
		return 16 * 1024
	}
	if value < 4096 {
		return 4096
	}
	if value > 4*1024*1024 {
		return 4 * 1024 * 1024
	}
	return int(value)
}

func MaxConcurrentRuns(preferences map[string]any) int {
	var value float64
	switch raw := preferences["maxConcurrentRuns"].(type) {
	case int:
		value = float64(raw)
	case int64:
		value = float64(raw)
	case float64:
		value = raw
	case json.Number:
		parsed, err := raw.Float64()
		if err != nil {
			return 10
		}
		value = parsed
	default:
		return 10
	}
	if value < 1 {
		return 10
	}
	if value > 50 {
		return 50
	}
	return int(value)
}

func CodexSetupTimeout(preferences map[string]any) time.Duration {
	var seconds float64
	switch raw := preferences["codexSetupTimeoutSeconds"].(type) {
	case int:
		seconds = float64(raw)
	case int64:
		seconds = float64(raw)
	case float64:
		seconds = raw
	case json.Number:
		seconds, _ = raw.Float64()
	}
	if seconds < 1 || math.IsNaN(seconds) || math.IsInf(seconds, 0) {
		return 0
	}
	return time.Duration(min(seconds, 3600)) * time.Second
}
