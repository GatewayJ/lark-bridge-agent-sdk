package codexcli

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"sync"
	"time"

	agentport "github.com/GatewayJ/lark-bridge-agent-sdk/internal/ports/agent"
)

var errServerClosed = errors.New("Codex app-server connection closed")

// A supervisor belongs to one managed profile. Neither a turn's context nor
// the context used to start the bridge owns the shared subprocess.
type residentServer struct {
	ready  chan *appServer
	cancel context.CancelFunc
	done   chan struct{}
}

func (a *Adapter) server() *residentServer {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.resident
}

// StartServer enables resident execution after Lark has supplied its environment.
// An incompatible CLI can still use exec if initialization fails before any turn.
func (a *Adapter) StartServer(ctx context.Context) error {
	if a.ignoreUserConfig {
		return errors.New("ignoreUserConfig requires codex exec")
	}
	initCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	s, err := a.openServer(initCtx)
	if err != nil {
		return err
	}
	lifetime, stop := context.WithCancel(context.Background())
	m := &residentServer{ready: make(chan *appServer), cancel: stop, done: make(chan struct{})}
	a.mu.Lock()
	if a.resident != nil {
		a.mu.Unlock()
		stop()
		s.shutdown(0)
		return errors.New("Codex app-server already started")
	}
	a.resident = m
	a.mu.Unlock()
	if logger := a.loggerSnapshot(); logger != nil && a.ignoreRules != nil && *a.ignoreRules {
		logger.Warn("codex.server.native_rules", map[string]any{"reason": "--ignore-rules is specific to codex exec"})
	}
	go a.supervise(lifetime, m, s)
	return nil
}

func (a *Adapter) ShutdownServer(ctx context.Context) error {
	m := a.server()
	if m == nil {
		return nil
	}
	m.cancel()
	select {
	case <-m.done:
		a.mu.Lock()
		if a.resident == m {
			a.resident = nil
		}
		a.mu.Unlock()
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (a *Adapter) supervise(ctx context.Context, m *residentServer, s *appServer) {
	defer close(m.done)
	delay := time.Second
	for {
		if s != nil {
			if logger, ok := a.loggerSnapshot().(interface{ Info(string, map[string]any) }); ok {
				logger.Info("codex.server.started", map[string]any{"pid": s.cmd.Process.Pid})
			}
			start := time.Now()
			sweep := time.NewTicker(30 * time.Second)
		serve:
			for {
				select {
				case <-ctx.Done():
					sweep.Stop()
					s.shutdown(a.stopGrace)
					return
				case <-s.done:
					sweep.Stop()
					break serve
				case now := <-sweep.C:
					s.expireIdle(now)
				case m.ready <- s:
				}
			}
			if time.Since(start) > time.Minute {
				delay = time.Second
			}
		}
		if logger := a.loggerSnapshot(); logger != nil {
			logger.Warn("codex.server.restarting", map[string]any{"delayMs": delay.Milliseconds()})
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(delay):
		}
		delay = min(2*delay, 30*time.Second)
		initCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		s, _ = a.openServer(initCtx)
		cancel()
	}
}

func (m *residentServer) connection(ctx context.Context) (*appServer, error) {
	for {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-m.done:
			return nil, errServerClosed
		case s := <-m.ready:
			select {
			case <-s.done:
				continue
			default:
				return s, nil
			}
		}
	}
}

// HistoryCall reuses the profile's transport for read-only history commands.
// A nil callback keeps standalone clients on their original CLI path.
func (a *Adapter) HistoryCall() func(context.Context, string, any) (json.RawMessage, error) {
	m := a.server()
	if m == nil {
		return nil
	}
	return func(ctx context.Context, method string, params any) (json.RawMessage, error) {
		s, err := m.connection(ctx)
		if err != nil {
			return nil, err
		}
		return s.call(ctx, method, params)
	}
}

type rpcMessage struct {
	ID     json.RawMessage  `json:"id"`
	Method string           `json:"method"`
	Result json.RawMessage  `json:"result"`
	Error  *json.RawMessage `json:"error"`
	Params json.RawMessage  `json:"params"`
}

func rpcFailure(summary string, raw *json.RawMessage) error {
	if raw == nil {
		return errors.New(summary)
	}
	var detail struct {
		Message string `json:"message"`
	}
	if err := json.Unmarshal(*raw, &detail); err != nil {
		_ = json.Unmarshal(*raw, &detail.Message)
	}
	if detail.Message != "" {
		summary += ": " + detail.Message
	}
	return errors.New(summary)
}

type appServer struct {
	cmd   *exec.Cmd
	stdin io.WriteCloser
	out   chan any
	done  chan struct{}

	mu            sync.Mutex
	nextID        int
	pending       map[int]chan rpcMessage
	threads       map[string]*serverThread
	modelCatalog  agentport.ModelCatalog
	modelsUpdated time.Time
}

func (a *Adapter) openServer(ctx context.Context) (*appServer, error) {
	env, err := a.envOverrides()
	if err != nil {
		return nil, err
	}
	cmd := exec.Command(a.binary, "app-server", "--listen", "stdio://", "-c", "shell_environment_policy.inherit=\"all\"", "-c", "thread_unload_delay_secs=0")
	cmd.Env = mergeEnv(os.Environ(), env)
	if dir, err := os.Stat(a.profileStateDir); err == nil && dir.IsDir() {
		cmd.Dir = a.profileStateDir
	}
	prepareProcessCommand(cmd)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		return nil, err
	}
	if err = cmd.Start(); err != nil {
		_ = stdin.Close()
		_ = stdout.Close()
		return nil, err
	}
	s := &appServer{
		cmd: cmd, stdin: stdin, out: make(chan any, 32), done: make(chan struct{}),
		pending: make(map[int]chan rpcMessage), threads: make(map[string]*serverThread),
	}
	go s.writeLoop()
	go s.readLoop(stdout)
	_, err = s.call(ctx, "initialize", map[string]any{
		"clientInfo":   map[string]string{"name": "lark_bridge", "version": "1.0.0"},
		"capabilities": map[string]any{"optOutNotificationMethods": []string{"item/agentMessage/delta", "item/commandExecution/outputDelta", "item/reasoning/textDelta", "item/reasoning/summaryTextDelta"}},
	})
	if err == nil {
		err = s.send(ctx, map[string]any{"method": "initialized", "params": map[string]any{}})
	}
	if err != nil {
		s.shutdown(0)
		return nil, err
	}
	return s, nil
}

func (s *appServer) shutdown(grace time.Duration) {
	_ = s.stdin.Close()
	select {
	case <-s.done:
	case <-time.After(grace):
		_ = killProcess(s.cmd.Process)
		<-s.done
	}
}

func (s *appServer) writeLoop() {
	encoder := json.NewEncoder(s.stdin)
	for {
		select {
		case <-s.done:
			return
		case msg := <-s.out:
			if err := encoder.Encode(msg); err != nil {
				_ = killProcess(s.cmd.Process)
				return
			}
		}
	}
}

func (s *appServer) send(ctx context.Context, msg any) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-s.done:
		return errServerClosed
	case s.out <- msg:
		return nil
	}
}

func (s *appServer) call(ctx context.Context, method string, params any) (raw json.RawMessage, err error) {
	start := time.Now()
	reply := make(chan rpcMessage, 1)
	s.mu.Lock()
	s.nextID++
	id := s.nextID
	s.pending[id] = reply
	s.mu.Unlock()
	defer func() { recordSetup(ctx, method, start, id, err) }()
	defer func() {
		s.mu.Lock()
		delete(s.pending, id)
		s.mu.Unlock()
	}()
	if err := s.send(ctx, map[string]any{"id": id, "method": method, "params": params}); err != nil {
		return nil, err
	}
	select {
	case <-s.done:
		return nil, errServerClosed
	case <-ctx.Done():
		return nil, ctx.Err()
	case msg := <-reply:
		if msg.Error != nil {
			return nil, rpcFailure("Codex "+method+" failed", msg.Error)
		}
		if len(msg.Result) == 0 || string(msg.Result) == "null" {
			return nil, fmt.Errorf("missing Codex %s result", method)
		}
		return msg.Result, nil
	}
}

// The only stdout reader must never wait on a slow card or another turn.
func (s *appServer) readLoop(stdout io.Reader) {
	defer close(s.done)
	defer s.cmd.Wait()
	scanner := bufio.NewScanner(stdout)
	scanner.Buffer(make([]byte, 64*1024), 32*1024*1024)
	for scanner.Scan() {
		var msg rpcMessage
		if json.Unmarshal(scanner.Bytes(), &msg) != nil {
			break
		}
		if len(msg.ID) == 0 {
			s.notify(msg)
			continue
		}
		if msg.Method != "" {
			// Bridge runs are noninteractive. Never grant an unexpected approval.
			select {
			case s.out <- map[string]any{"id": msg.ID, "error": map[string]any{"code": -32601, "message": "interactive requests unavailable"}}:
				continue
			default:
				_ = killProcess(s.cmd.Process)
				return
			}
		}
		id, err := strconv.Atoi(string(msg.ID))
		if err != nil {
			continue
		}
		s.mu.Lock()
		reply := s.pending[id]
		delete(s.pending, id)
		s.mu.Unlock()
		if reply != nil {
			reply <- msg
		}
	}
	_ = killProcess(s.cmd.Process)
}
