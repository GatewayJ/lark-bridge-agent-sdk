package lark

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"strings"
	"sync"
	"time"

	appcot "github.com/GatewayJ/lark-bridge-agent-sdk/internal/app/cotpresenter"
	larkcore "github.com/larksuite/oapi-sdk-go/v3/core"
)

type httpLogger interface {
	Info(string, map[string]any)
	Warn(string, map[string]any)
}

type httpDiagnostics struct {
	mu     sync.RWMutex
	logger httpLogger
}

func (t *OAPITransport) SetHTTPLogger(logger httpLogger) {
	if t == nil || t.diagnostics == nil {
		return
	}
	t.diagnostics.mu.Lock()
	t.diagnostics.logger = logger
	t.diagnostics.mu.Unlock()
}

func (d *httpDiagnostics) currentLogger() httpLogger {
	if d == nil {
		return nil
	}
	d.mu.RLock()
	defer d.mu.RUnlock()
	return d.logger
}

type tracedHTTPClient struct {
	client      larkcore.HttpClient
	diagnostics *httpDiagnostics
}

type deliveryAttemptKey struct{}

func withDeliveryAttempt(ctx context.Context, attempt int) context.Context {
	return context.WithValue(ctx, deliveryAttemptKey{}, attempt)
}

// 只记录操作类别。请求地址可能包含消息标识和临时凭证。
func operationName(path string) string {
	switch {
	case path == "/callback/ws/endpoint":
		return "ws.endpoint"
	case strings.HasSuffix(path, "/message_cot"):
		return "cot"
	case strings.Contains(path, "/message_cot/complete/"):
		return "cot.complete"
	case strings.HasSuffix(path, "/reply"):
		return "reply"
	case strings.Contains(path, "/im/v1/messages"):
		return "message"
	case strings.Contains(path, "/auth/"):
		return "auth"
	default:
		return "other"
	}
}

func (c tracedHTTPClient) Do(req *http.Request) (*http.Response, error) {
	start := time.Now()
	var mu sync.Mutex
	phase := "connection"
	started := map[string]time.Time{}
	operation := operationName(req.URL.Path)
	fields := map[string]any{"operation": operation, "method": req.Method}
	attempt, _ := req.Context().Value(deliveryAttemptKey{}).(int)
	attempt = max(1, attempt, appcot.Attempt(req.Context()))
	fields["attempt"] = attempt
	var connected, wrote bool
	begin := func(key string) {
		mu.Lock()
		defer mu.Unlock()
		phase = key
		started[key] = time.Now()
	}
	end := func(key string) {
		mu.Lock()
		defer mu.Unlock()
		if t, ok := started[key]; ok {
			fields[key+"Ms"] = time.Since(t).Milliseconds()
		}
	}
	trace := &httptrace.ClientTrace{
		DNSStart:          func(httptrace.DNSStartInfo) { begin("dns") },
		DNSDone:           func(httptrace.DNSDoneInfo) { end("dns") },
		ConnectStart:      func(string, string) { begin("connect") },
		ConnectDone:       func(string, string, error) { end("connect") },
		TLSHandshakeStart: func() { begin("tls") },
		TLSHandshakeDone:  func(tls.ConnectionState, error) { end("tls") },
		GotConn: func(info httptrace.GotConnInfo) {
			mu.Lock()
			connected = true
			fields["reused"] = info.Reused
			fields["connectionMs"] = time.Since(start).Milliseconds()
			mu.Unlock()
			begin("write")
		},
		WroteRequest: func(info httptrace.WroteRequestInfo) {
			mu.Lock()
			wrote = true
			mu.Unlock()
			end("write")
			if info.Err == nil {
				begin("firstByte")
			}
		},
		GotFirstResponseByte: func() { end("firstByte") },
	}
	resp, err := c.client.Do(req.WithContext(httptrace.WithClientTrace(req.Context(), trace)))
	headersAt := time.Now()
	// DNS 和拨号回调可能在请求返回后继续运行。
	mu.Lock()
	snapshot := make(map[string]any, len(fields)+4)
	for k, v := range fields {
		snapshot[k] = v
	}
	snapshot["stage"] = phase
	if t, ok := started[phase]; ok && fields[phase+"Ms"] == nil {
		snapshot[phase+"Ms"] = time.Since(t).Milliseconds()
	}
	beforeConn := !connected && !wrote && (phase == "dns" || phase == "connect" || phase == "tls")
	mu.Unlock()
	status := 0
	if resp != nil {
		status = resp.StatusCode
		snapshot["status"] = status
	}
	// HTTP 客户端收到响应头就会返回，SDK 随后读取正文。
	if err == nil && resp != nil && resp.Body != nil && resp.Body != http.NoBody {
		resp.Body = &tracedResponseBody{ReadCloser: resp.Body, finish: func(readErr error) {
			snapshot["bodyMs"] = time.Since(headersAt).Milliseconds()
			snapshot["stage"] = "body"
			c.logResult(snapshot, start, attempt, status, readErr)
		}}
	} else {
		c.logResult(snapshot, start, attempt, status, err)
	}
	// SDK 会将超时转换为只含文字的错误。仅在连接尚未建立时保留安全重试标记。
	cotRequest := operation == "cot" || operation == "cot.complete"
	if err != nil && beforeConn && cotRequest && temporaryConnectionError(err) {
		return resp, appcot.Retryable(err)
	}
	return resp, err
}

type tracedResponseBody struct {
	io.ReadCloser
	once   sync.Once
	finish func(error)
}

func (b *tracedResponseBody) Read(buf []byte) (int, error) {
	n, err := b.ReadCloser.Read(buf)
	if err != nil {
		b.once.Do(func() {
			if err == io.EOF {
				b.finish(nil)
			} else {
				b.finish(err)
			}
		})
	}
	return n, err
}

func (b *tracedResponseBody) Close() error {
	err := b.ReadCloser.Close()
	b.once.Do(func() { b.finish(err) })
	return err
}

func (c tracedHTTPClient) logResult(fields map[string]any, start time.Time, attempt, status int, err error) {
	elapsed := time.Since(start)
	failed := err != nil || status >= 400
	if !failed && attempt == 1 && elapsed < 2*time.Second {
		return
	}
	logger := c.diagnostics.currentLogger()
	if logger == nil {
		return
	}
	fields["durationMs"] = elapsed.Milliseconds()
	if err != nil {
		var n net.Error
		fields["timeout"] = errors.As(err, &n) && n.Timeout()
	}
	if failed {
		logger.Warn("lark.http.failed", fields)
	} else {
		logger.Info("lark.http.completed", fields)
	}
}

func temporaryConnectionError(err error) bool {
	var dns *net.DNSError
	if errors.As(err, &dns) && dns.IsNotFound {
		return false
	}
	var n net.Error
	var op *net.OpError
	return errors.As(err, &n) && n.Timeout() || errors.As(err, &op) && op.Op == "dial"
}
