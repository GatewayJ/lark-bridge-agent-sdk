package lark

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"strings"
	"testing"
	"time"

	appcot "github.com/GatewayJ/lark-bridge-agent-sdk/internal/app/cotpresenter"
)

type traceLog struct {
	lines  []map[string]any
	events []string
}

func (l *traceLog) Info(name string, fields map[string]any) {
	l.lines = append(l.lines, fields)
	l.events = append(l.events, name)
}
func (l *traceLog) Warn(name string, fields map[string]any) { l.Info(name, fields) }

type testHTTPFunc func(*http.Request) (*http.Response, error)

func (f testHTTPFunc) Do(req *http.Request) (*http.Response, error) { return f(req) }

func TestCOTRetryOnlyBeforeWrite(t *testing.T) {
	for _, stage := range []string{"dns", "connect", "tls", "firstByte"} {
		t.Run(stage, func(t *testing.T) {
			calls := 0
			log := &traceLog{}
			client := testHTTPFunc(func(req *http.Request) (*http.Response, error) {
				success := func(body string) (*http.Response, error) {
					return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(body))}, nil
				}
				if req.Body != nil {
					defer req.Body.Close()
				}
				if strings.Contains(req.URL.Path, "tenant_access_token") {
					return success(`{"code":0,"tenant_access_token":"private-token","expire":7200}`)
				}
				calls++
				trace := httptrace.ContextClientTrace(req.Context())
				if trace == nil {
					t.Fatal("missing httptrace")
				}
				if calls > 1 {
					trace.GotConn(httptrace.GotConnInfo{Reused: true})
					trace.WroteRequest(httptrace.WroteRequestInfo{})
					trace.GotFirstResponseByte()
					return success(`{"code":0,"data":{"cot_id":"test","message_id":"om_test"}}`)
				}
				fail := func() (*http.Response, error) {
					return nil, &url.Error{Op: "Post", URL: "https://example.org/private-param", Err: context.DeadlineExceeded}
				}
				trace.DNSStart(httptrace.DNSStartInfo{Host: "private-host"})
				if stage == "dns" {
					return fail()
				}
				trace.DNSDone(httptrace.DNSDoneInfo{})
				trace.ConnectStart("tcp", "private-ip")
				if stage == "connect" {
					return fail()
				}
				trace.ConnectDone("tcp", "private-ip", nil)
				trace.TLSHandshakeStart()
				if stage == "tls" {
					return fail()
				}
				trace.TLSHandshakeDone(tls.ConnectionState{}, nil)
				trace.GotConn(httptrace.GotConnInfo{})
				trace.WroteRequest(httptrace.WroteRequestInfo{})
				return fail()
			})
			tr, err := NewOAPITransport(OAPITransportOptions{AppID: "cli_trace_" + stage, AppSecret: "private-secret", HTTPClient: client, DisableWebSocket: true})
			if err != nil {
				t.Fatal(err)
			}
			tr.SetHTTPLogger(log)
			publisher := appcot.NewPublisher(appcot.PublisherOptions{Client: tr, ChatID: "oc_private-chat", UpdateThrottle: time.Hour})
			started := publisher.Start(context.Background())
			publisher.Disable("test finished")
			if stage == "firstByte" {
				if started || calls != 1 {
					t.Fatalf("ambiguous create retried: %d", calls)
				}
			} else if !started || calls != 2 {
				t.Fatalf("unrecovered %s: %d %s", stage, calls, publisher.DegradedReason())
			}
			if len(log.lines) != calls || log.lines[0]["stage"] != stage || log.lines[0][stage+"Ms"] == nil || log.lines[0]["timeout"] != true || strings.Contains(fmt.Sprint(log.lines), "private") {
				t.Fatalf("unsafe or incomplete logs: %+v", log.lines)
			}
			if calls == 2 && (log.lines[1]["attempt"] != 2 || log.lines[1]["reused"] != true || log.lines[1]["firstByteMs"] == nil) {
				t.Fatalf("retry trace: %+v", log.lines)
			}
		})
	}
}

func TestCompleteCOTRecognizesOnlyTerminalStatus(t *testing.T) {
	for _, tc := range []struct {
		name string
		code int
		msg  string
		ok   bool
	}{
		{"terminal", 10001, "Your request contains an invalid request parameter, ext=CompleteCOT: already in terminal status", true},
		{"parameter", 10001, "invalid message id", false},
		{"different-code", 400, "CompleteCOT: already in terminal status", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := newOAPICommentTestServer(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				if strings.Contains(r.URL.Path, "tenant_access_token") {
					fmt.Fprint(w, `{"code":0,"tenant_access_token":"test","expire":7200}`)
					return
				}
				fmt.Fprintf(w, `{"code":%d,"msg":%q}`, tc.code, tc.msg)
			})
			tr := newOAPICommentTestTransport(t, server)
			log := &traceLog{}
			tr.SetHTTPLogger(log)
			err := tr.CompleteMessageCOT(context.Background(), appcot.CompleteRequest{Ref: appcot.Ref{COTID: "id", MessageID: "msg"}})
			if (len(log.lines) == 1) != tc.ok {
				t.Fatalf("terminal status logs: %v", log.lines)
			}
			var api *OAPIError
			if (err == nil) != tc.ok || err != nil && !errors.As(err, &api) {
				t.Fatalf("completion error=%v", err)
			}
		})
	}
}

func TestCompleteCOTRetriesTimeoutForSameMessage(t *testing.T) {
	for _, scenario := range []string{"client_timeout", "gateway_timeout"} {
		t.Run(scenario, func(t *testing.T) {
			var attempts int
			client := testHTTPFunc(func(req *http.Request) (*http.Response, error) {
				if req.Body != nil {
					defer req.Body.Close()
				}
				body := `{"code":0}`
				status := http.StatusOK
				switch {
				case strings.Contains(req.URL.Path, "tenant_access_token"):
					body = `{"code":0,"tenant_access_token":"test","expire":7200}`
				case strings.Contains(req.URL.Path, "/message_cot/complete/"):
					attempts++
					if !strings.HasSuffix(req.URL.Path, "/cot_test") || req.URL.Query().Get("message_id") != "om_test" || req.URL.Query().Get("reason") != "done" {
						t.Fatal("completion changed message or reason")
					}
					if attempts == 1 {
						if scenario == "client_timeout" {
							return nil, &url.Error{Op: "Post", URL: "https://example.org", Err: context.DeadlineExceeded}
						}
						status = http.StatusGatewayTimeout
					} else if scenario == "client_timeout" {
						body = `{"code":10001,"msg":"CompleteCOT: already in terminal status"}`
					}
				case req.Method == http.MethodPost:
					body = `{"code":0,"data":{"cot_id":"cot_test","message_id":"om_test"}}`
				}
				return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(body))}, nil
			})
			tr, err := NewOAPITransport(OAPITransportOptions{AppID: "cli_complete_" + scenario, AppSecret: "test", HTTPClient: client, DisableWebSocket: true})
			if err != nil {
				t.Fatal(err)
			}
			p := appcot.NewPublisher(appcot.PublisherOptions{Client: tr, ChatID: "room", UpdateThrottle: time.Hour})
			if !p.Start(context.Background()) {
				t.Fatal(p.DegradedReason())
			}
			if err := p.Finish(context.Background(), "done"); err != nil || attempts != 2 {
				t.Fatalf("completion attempts=%d error=%v", attempts, err)
			}
		})
	}
}

func TestHTTPTraceReportsBodyTimeout(t *testing.T) {
	server := newOAPICommentTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(r.URL.Path, "tenant_access_token") {
			fmt.Fprint(w, `{"code":0,"tenant_access_token":"test","expire":7200}`)
			return
		}
		fmt.Fprint(w, `{"code":0,"data":{"cot_id":"private-body"`)
		w.(http.Flusher).Flush()
		select {
		case <-r.Context().Done():
		case <-time.After(3 * time.Second):
			t.Error("reading response body did not time out")
		}
	})
	client := server.Client()
	client.Timeout = 250 * time.Millisecond
	tr, err := NewOAPITransport(OAPITransportOptions{AppID: "cli_trace_body", AppSecret: "test", Domain: server.URL, HTTPClient: client, DisableWebSocket: true})
	if err != nil {
		t.Fatal(err)
	}
	log := &traceLog{}
	tr.SetHTTPLogger(log)
	_, err = tr.CreateMessageCOT(context.Background(), appcot.CreateRequest{ReceiveID: "oc_room"})
	if err == nil || len(log.lines) != 1 || log.events[0] != "lark.http.failed" {
		t.Fatalf("error=%v logs=%v %v", err, log.events, log.lines)
	}
	entry := log.lines[0]
	if entry["stage"] != "body" || entry["bodyMs"] == nil || entry["timeout"] != true || entry["status"] != http.StatusOK || entry["durationMs"].(int64) < entry["bodyMs"].(int64) || strings.Contains(fmt.Sprint(entry), "private-body") {
		t.Fatalf("body timeout trace: %v", entry)
	}
}

func TestHTTPTraceRecordsRetryOnlyAfterBodyRead(t *testing.T) {
	log := &traceLog{}
	client := tracedHTTPClient{diagnostics: &httpDiagnostics{logger: log}, client: testHTTPFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader("payload"))}, nil
	})}
	req, err := http.NewRequestWithContext(withDeliveryAttempt(context.Background(), 2), http.MethodGet, "https://example.org/test", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if len(log.lines) != 0 {
		t.Fatal("logged completion before reading response")
	}
	body, err := io.ReadAll(resp.Body)
	if closeErr := resp.Body.Close(); closeErr != nil || err != nil || string(body) != "payload" {
		t.Fatalf("read=%v close=%v body=%q", err, closeErr, body)
	}
	if len(log.events) != 1 || log.events[0] != "lark.http.completed" || log.lines[0]["bodyMs"] == nil {
		t.Fatalf("unexpected events %v %v", log.events, log.lines)
	}
}
