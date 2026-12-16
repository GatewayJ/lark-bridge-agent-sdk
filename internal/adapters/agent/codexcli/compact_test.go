package codexcli

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"runtime"
	"strings"
	"testing"
	"time"

	agentport "github.com/GatewayJ/lark-bridge-agent-sdk/internal/ports/agent"
)

const compactHandshake = `{"id":1,"result":{}}
{"id":2,"result":{"thread":{"id":"thread-1"}}}
`
const compactAck = "{\"id\":3,\"result\":{}}\n"
const compactItem = "{\"method\":\"item/completed\",\"params\":{\"threadId\":\"thread-1\",\"turnId\":\"turn-1\",\"item\":{\"type\":\"contextCompaction\"}}}\n"
const compactDone = "{\"method\":\"turn/completed\",\"params\":{\"threadId\":\"thread-1\",\"turn\":{\"id\":\"turn-1\",\"status\":\"completed\"}}}\n"

func TestCompactProtocolRequiresCompletedCompaction(t *testing.T) {
	startup := `{"method":"mcpServer/startupStatus/updated","params":{"name":"example","threadId":"thread-1","status":"failed","error":"server unavailable"}}` + "\n"
	stringError := `{"method":"error","params":{"threadId":"thread-1","turnId":"turn-1","willRetry":false,"error":"quota exhausted"}}` + "\n"
	failedTurn := `{"method":"turn/completed","params":{"threadId":"thread-1","turn":{"id":"turn-1","status":"failed","error":"context too long"}}}` + "\n"
	for _, tc := range []struct {
		name, messages, wantError string
	}{
		{"completed", compactHandshake + compactAck + compactItem + compactDone, ""},
		{"startup notification during handshake", startup + compactHandshake + compactAck + compactItem + compactDone, ""},
		{"startup notification during compaction", compactHandshake + compactAck + startup + compactItem + compactDone, ""},
		{"startup notification without completion", compactHandshake + compactAck + startup, "before compaction completed"},
		{"string error notification", compactHandshake + compactAck + stringError, "Codex compaction failed: quota exhausted"},
		{"retry with string error", compactHandshake + compactAck + strings.Replace(stringError, "false", "true", 1) + compactItem + compactDone, ""},
		{"other thread error", compactHandshake + compactAck + strings.Replace(stringError, "thread-1", "thread-2", 1) + compactItem + compactDone, ""},
		{"failed turn with string error", compactHandshake + compactAck + failedTurn, "did not complete: failed: context too long"},
		{"failed turn with object error", compactHandshake + compactAck + strings.Replace(failedTurn, `"context too long"`, `{"message":"context too long"}`, 1), "did not complete: failed: context too long"},
		{"request with string error", compactHandshake + `{"id":3,"error":"request rejected"}` + "\n", "Codex compaction request failed: request rejected"},
		{"notifications before acknowledgement", compactHandshake + compactItem + compactDone + compactAck, ""},
		{"acknowledgement only", compactHandshake + compactAck, "before compaction completed"},
		{"item only", compactHandshake + compactAck + compactItem, "before compaction completed"},
		{"turn without compaction", compactHandshake + compactAck + compactDone, "before compaction completed"},
		{"other thread", compactHandshake + compactAck + strings.ReplaceAll(compactItem+compactDone, "thread-1", "thread-2"), "before compaction completed"},
		{"different turn", compactHandshake + compactAck + compactItem + strings.ReplaceAll(compactDone, "turn-1", "turn-2"), "before compaction completed"},
		{"resume wrong thread", strings.ReplaceAll(compactHandshake, "thread-1", "thread-2"), "unexpected thread"},
		{"unsupported API", compactHandshake + "{\"id\":3,\"error\":{\"code\":-32601,\"message\":\"unknown method\"}}\n", "unknown method"},
		{"failed turn", compactHandshake + compactAck + compactItem + strings.ReplaceAll(compactDone, "\"completed\"", "\"failed\""), "did not complete: failed"},
		{"interrupted turn", compactHandshake + compactAck + strings.ReplaceAll(compactDone, "\"completed\"", "\"interrupted\""), "did not complete: interrupted"},
		{"error notification", compactHandshake + compactAck + "{\"method\":\"error\",\"params\":{\"threadId\":\"thread-1\",\"willRetry\":false,\"error\":{\"message\":\"quota exhausted\"}}}\n", "quota exhausted"},
		{"retry notification", compactHandshake + compactAck + "{\"method\":\"error\",\"params\":{\"threadId\":\"thread-1\",\"willRetry\":true}}\n" + compactItem + compactDone, ""},
		{"invalid JSON", "invalid\n", "invalid Codex app-server response"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var requests bytes.Buffer
			err := compactProtocol(&requests, strings.NewReader(tc.messages), agentport.AgentRunOptions{ThreadID: "thread-1", CWD: "/work"}, nil)
			if tc.wantError == "" {
				if err != nil {
					t.Fatal(err)
				}
			} else if err == nil || !strings.Contains(err.Error(), tc.wantError) {
				t.Fatalf("error = %v, want %q", err, tc.wantError)
			}
		})
	}
}

func TestCompactProtocolResumesExistingThreadWithoutPrompt(t *testing.T) {
	var requests bytes.Buffer
	err := compactProtocol(&requests, strings.NewReader(compactHandshake+compactAck+compactItem+compactDone), agentport.AgentRunOptions{ThreadID: "thread-1", CWD: "/work", Sandbox: "read-only", Model: "custom"}, stringPtr("USER_RULES\nBRIDGE_RULES"))
	if err != nil {
		t.Fatal(err)
	}
	decoder := json.NewDecoder(&requests)
	for _, method := range []string{"initialize", "initialized", "thread/resume", "thread/compact/start"} {
		var request struct {
			Method string
			Params map[string]any
		}
		if err := decoder.Decode(&request); err != nil {
			t.Fatal(err)
		}
		if request.Method != method {
			t.Fatalf("method = %s, want %s", request.Method, method)
		}
		if method == "thread/resume" && (request.Params["threadId"] != "thread-1" || request.Params["cwd"] != "/work" || request.Params["sandbox"] != "read-only" || request.Params["model"] != "custom" || request.Params["developerInstructions"] != "USER_RULES\nBRIDGE_RULES") {
			t.Fatalf("resume params = %#v", request.Params)
		}
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		t.Fatalf("unexpected request: %v, %v", extra, err)
	}
}

func TestCompactAdapterCancellationStopsChild(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell fake uses POSIX sh")
	}
	binary := writeFakeCodex(t, "sleep 30 &\nwait\n")
	adapter := New(Options{Binary: binary, StopGrace: 50 * time.Millisecond})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	run, err := adapter.Compact(ctx, agentport.AgentRunOptions{RunID: "compact", ThreadID: "thread-1", CWD: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	cancel()
	events := collectEvents(t, run)
	if len(events) != 1 || events[0].Type != agentport.EventError || events[0].TerminationReason != agentport.TerminationInterrupted {
		t.Fatalf("events = %#v", events)
	}
	waitCtx, stop := context.WithTimeout(context.Background(), time.Second)
	defer stop()
	if exited, err := run.WaitForExit(waitCtx); !exited || err != nil {
		t.Fatalf("exit = %v, %v", exited, err)
	}
}
