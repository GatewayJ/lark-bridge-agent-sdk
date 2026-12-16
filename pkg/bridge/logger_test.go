package bridge

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestJSONLLoggerWritesStructuredFileAndSanitizes(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 5, 25, 10, 30, 0, 0, time.UTC)
	logger := NewJSONLLogger(JSONLLoggerOptions{
		Dir: dir,
		Now: func() time.Time { return now },
	})

	logger.Info("bridge.started", map[string]any{
		"mode":      "lark",
		"appSecret": "plain-secret",
		"cwd":       "/Users/example/private-repo",
	})

	data, err := os.ReadFile(filepath.Join(dir, "bridge-20260525.jsonl"))
	if err != nil {
		t.Fatalf("read log: %v", err)
	}
	var entry map[string]any
	if err := json.Unmarshal([]byte(strings.TrimSpace(string(data))), &entry); err != nil {
		t.Fatalf("log line is not JSON: %v\n%s", err, data)
	}
	if entry["level"] != "info" || entry["phase"] != "bridge" || entry["event"] != "started" {
		t.Fatalf("entry envelope = %#v", entry)
	}
	if entry["mode"] != "lark" {
		t.Fatalf("mode = %#v", entry["mode"])
	}
	if entry["appSecret"] != "[REDACTED]" {
		t.Fatalf("appSecret not redacted: %#v", entry["appSecret"])
	}
	if entry["cwd"] != "[REDACTED_PATH]" {
		t.Fatalf("cwd not redacted: %#v", entry["cwd"])
	}
}

func TestJSONLLoggerGCRemovesOldBridgeLogs(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "bridge-20260501.jsonl"), []byte("{}\n"), 0o600); err != nil {
		t.Fatalf("write old log: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "bridge-20260525.jsonl"), []byte("{}\n"), 0o600); err != nil {
		t.Fatalf("write recent log: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "other.log"), []byte("x"), 0o600); err != nil {
		t.Fatalf("write other log: %v", err)
	}
	logger := NewJSONLLogger(JSONLLoggerOptions{
		Dir:           dir,
		RetentionDays: 7,
		Now:           func() time.Time { return time.Date(2026, 5, 31, 12, 0, 0, 0, time.UTC) },
	})

	removed, err := logger.GC()
	if err != nil {
		t.Fatalf("GC returned error: %v", err)
	}
	if removed != 1 {
		t.Fatalf("removed = %d, want 1", removed)
	}
	if _, err := os.Stat(filepath.Join(dir, "bridge-20260501.jsonl")); !os.IsNotExist(err) {
		t.Fatalf("old log still exists or stat failed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "bridge-20260525.jsonl")); err != nil {
		t.Fatalf("recent log missing: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "other.log")); err != nil {
		t.Fatalf("non-bridge log missing: %v", err)
	}
}

func TestJSONLLoggerReportsFileWriteFailure(t *testing.T) {
	root := t.TempDir()
	blockedDir := filepath.Join(root, "not-a-dir")
	if err := os.WriteFile(blockedDir, []byte("x"), 0o600); err != nil {
		t.Fatalf("write blocker: %v", err)
	}
	var stderr bytes.Buffer
	adapter := &recordingTelemetry{}
	logger := NewJSONLLogger(JSONLLoggerOptions{
		Dir:       blockedDir,
		Stderr:    &stderr,
		Telemetry: adapter,
	})

	logger.Info("bridge.started", nil)
	logger.Info("bridge.started", nil)

	if got := strings.Count(stderr.String(), "logger.write_failed"); got != 1 {
		t.Fatalf("stderr write failure count = %d, output %q", got, stderr.String())
	}
	if len(adapter.events) != 3 {
		t.Fatalf("telemetry events = %#v, want write_failed plus two bridge events", adapter.events)
	}
	if adapter.events[0].Name != "logger.write_failed" {
		t.Fatalf("first telemetry event = %#v, want logger.write_failed", adapter.events[0])
	}
}

func TestJSONLLoggerEmitsTelemetryEvents(t *testing.T) {
	adapter := &recordingTelemetry{}
	logger := NewJSONLLogger(JSONLLoggerOptions{
		Telemetry: adapter,
		Now:       func() time.Time { return time.Date(2026, 5, 25, 10, 30, 0, 0, time.UTC) },
	})

	logger.Warn("lark-cli.preflight-failed", map[string]any{"appId": "cli_123456789"})
	logger.Error("agent.failed", map[string]any{"token": "plain-token"})

	if len(adapter.events) != 2 {
		t.Fatalf("events = %#v, want 2", adapter.events)
	}
	if adapter.events[0].Level != "warn" || adapter.events[0].Phase != "lark-cli" || adapter.events[0].Event != "preflight-failed" {
		t.Fatalf("warn telemetry = %#v", adapter.events[0])
	}
	if adapter.events[0].Fields["appId"] != "...456789" {
		t.Fatalf("appId not telemetry-redacted: %#v", adapter.events[0].Fields["appId"])
	}
	if len(adapter.errors) != 1 || adapter.errors[0].Error() != "agent.failed" {
		t.Fatalf("errors = %#v, want agent.failed", adapter.errors)
	}
	if adapter.errorFields[0]["token"] != "[REDACTED]" {
		t.Fatalf("error token not redacted: %#v", adapter.errorFields[0]["token"])
	}
}

func TestJSONLLoggerPreservesUnderscoreEventNames(t *testing.T) {
	adapter := &recordingTelemetry{}
	logger := NewJSONLLogger(JSONLLoggerOptions{Telemetry: adapter})

	logger.Warn("jsonl.unknown_event", map[string]any{"eventType": "future"})

	if len(adapter.events) != 1 {
		t.Fatalf("events = %#v, want one event", adapter.events)
	}
	if adapter.events[0].Name != "jsonl.unknown_event" || adapter.events[0].Phase != "jsonl" || adapter.events[0].Event != "unknown_event" {
		t.Fatalf("telemetry event = %#v", adapter.events[0])
	}
}

func TestUsageCountersRemainNumericWhileSecretsStayRedacted(t *testing.T) {
	dir := t.TempDir()
	adapter := &recordingTelemetry{}
	logger := NewJSONLLogger(JSONLLoggerOptions{Dir: dir, Telemetry: adapter})
	logger.Info("run.usage", map[string]any{"inputTokens": 123, "cachedInputTokens": 100, "outputTokens": 0, "reasoningOutputTokens": 5, "token": 42, "accessToken": "private", "otherTokens": 25})
	paths, err := filepath.Glob(filepath.Join(dir, "bridge-*.jsonl"))
	if err != nil || len(paths) != 1 || len(adapter.events) != 1 {
		t.Fatalf("paths=%v events=%d err=%v", paths, len(adapter.events), err)
	}
	data, err := os.ReadFile(paths[0])
	if err != nil {
		t.Fatal(err)
	}
	var row map[string]any
	if err := json.Unmarshal(data, &row); err != nil {
		t.Fatal(err)
	}
	for key, n := range map[string]int{"inputTokens": 123, "cachedInputTokens": 100, "outputTokens": 0, "reasoningOutputTokens": 5} {
		if row[key] != float64(n) || adapter.events[0].Fields[key] != n {
			t.Errorf("lost %s", key)
		}
		for _, invalid := range []any{"secret", -1, 1.5, map[string]any{"value": 1}} {
			if got := sanitizeTelemetryValue(key, invalid, true); got != "[REDACTED]" {
				t.Errorf("unsafe %s accepted", key)
			}
		}
	}
	for _, key := range []string{"token", "accessToken", "otherTokens"} {
		if row[key] != "[REDACTED]" || adapter.events[0].Fields[key] != "[REDACTED]" {
			t.Errorf("unsafe %s", key)
		}
	}
}
