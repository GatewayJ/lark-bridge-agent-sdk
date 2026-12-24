package codexcli

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	agentpreflight "github.com/GatewayJ/lark-bridge-agent-sdk/internal/adapters/agent/preflight"
	"github.com/GatewayJ/lark-bridge-agent-sdk/internal/adapters/agent/promptcontext"
	"github.com/GatewayJ/lark-bridge-agent-sdk/internal/compat/agentoutput"
	compatcodex "github.com/GatewayJ/lark-bridge-agent-sdk/internal/compat/codex"
	"github.com/GatewayJ/lark-bridge-agent-sdk/internal/domain/permissions"
	agentport "github.com/GatewayJ/lark-bridge-agent-sdk/internal/ports/agent"
	promptport "github.com/GatewayJ/lark-bridge-agent-sdk/internal/presentation/prompt"
)

const (
	defaultStopGrace = 5 * time.Second
	maxScannerToken  = 4 * 1024 * 1024
	maxStderrDetail  = 500
)

type Options struct {
	SetupTimeout          time.Duration
	Binary                string
	ProfileStateDir       string
	PromptContextMaxBytes int
	HTTPSProxy            string
	CodexHome             string
	InheritCodexHome      *bool
	IgnoreUserConfig      bool
	IgnoreRules           *bool
	Sandbox               permissions.CodexSandboxMode
	StopGrace             time.Duration
	LarkChannelEnv        map[string]string
	AdditionalEnv         map[string]string
	Logger                Logger
}

type Logger interface {
	Warn(msg string, fields map[string]any)
}

type Adapter struct {
	setupTimeout          time.Duration
	history               promptcontext.History
	resident              *residentServer
	binary                string
	profileStateDir       string
	promptContextMaxBytes int
	codexHome             string
	inheritCodexHome      *bool
	ignoreUserConfig      bool
	ignoreRules           *bool
	sandbox               permissions.CodexSandboxMode
	stopGrace             time.Duration
	env                   map[string]string

	mu            sync.RWMutex
	checkedBinary os.FileInfo
	checkedAt     time.Time
	botIdentity   *agentport.AgentBotIdentity
	logger        Logger
}

func New(opts Options) *Adapter {
	env := make(map[string]string, len(opts.LarkChannelEnv)+len(opts.AdditionalEnv)+1)
	env["LARK_CHANNEL"] = "1"
	for key, value := range opts.LarkChannelEnv {
		env[key] = value
	}
	for key, value := range opts.AdditionalEnv {
		env[key] = value
	}

	if opts.HTTPSProxy != "" {
		env["HTTPS_PROXY"] = opts.HTTPSProxy
	}
	sandbox := opts.Sandbox
	if sandbox == "" {
		sandbox = permissions.CodexSandboxDangerFullAccess
	}
	stopGrace := opts.StopGrace
	if stopGrace <= 0 {
		stopGrace = defaultStopGrace
	}

	if opts.SetupTimeout <= 0 {
		opts.SetupTimeout = 120 * time.Second
	}
	return &Adapter{
		setupTimeout:          opts.SetupTimeout,
		binary:                opts.Binary,
		profileStateDir:       opts.ProfileStateDir,
		promptContextMaxBytes: opts.PromptContextMaxBytes,
		codexHome:             opts.CodexHome,
		inheritCodexHome:      opts.InheritCodexHome,
		ignoreUserConfig:      opts.IgnoreUserConfig,
		ignoreRules:           opts.IgnoreRules,
		sandbox:               sandbox,
		stopGrace:             stopGrace,
		env:                   env,
		logger:                opts.Logger,
	}
}

func (a *Adapter) ID() string {
	return "codex"
}

func (a *Adapter) DisplayName() string {
	return "Codex CLI"
}

func (a *Adapter) IsAvailable(ctx context.Context) (bool, error) {
	availability, err := a.CheckAvailability(ctx)
	return availability.OK, err
}

func (a *Adapter) CheckAvailability(ctx context.Context) (agentport.AgentAvailability, error) {
	return agentpreflight.CheckAvailability(ctx, agentpreflight.CheckInput{
		AgentID:   "codex",
		AgentName: "Codex CLI",
		Command:   a.binary,
	})
}

func (a *Adapter) PrepareRun(ctx context.Context, _ agentport.AgentRunOptions) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if a.server() != nil {
		return nil
	}
	// A version probe launches a separate CLI. Keep explicit availability
	// checks live, and recheck replaced binaries and wrappers on the next run.
	path, err := exec.LookPath(a.binary)
	var current os.FileInfo
	if err == nil {
		current, _ = os.Stat(path)
	}
	a.mu.RLock()
	prev, checkedAt := a.checkedBinary, a.checkedAt
	a.mu.RUnlock()
	if current != nil && prev != nil && time.Since(checkedAt) < 5*time.Minute && os.SameFile(prev, current) &&
		prev.ModTime() == current.ModTime() && prev.Size() == current.Size() && prev.Mode() == current.Mode() {
		return nil
	}
	availability, err := a.CheckAvailability(ctx)
	if err != nil {
		return err
	}
	if !availability.OK {
		return fmt.Errorf("codex binary check failed: %s", availability.Error)
	}
	a.mu.Lock()
	a.checkedBinary, a.checkedAt = current, time.Now()
	a.mu.Unlock()
	return nil
}

func (a *Adapter) SetBotIdentity(identity agentport.AgentBotIdentity) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.botIdentity = &agentport.AgentBotIdentity{
		OpenID: identity.OpenID,
		Name:   identity.Name,
	}
}

func (a *Adapter) MergeEnv(values map[string]string) {
	if len(values) == 0 {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.env == nil {
		a.env = map[string]string{}
	}
	for key, value := range values {
		if key == "" {
			continue
		}
		a.env[key] = value
	}
}

func (a *Adapter) SetLogger(logger Logger) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.logger = logger
}

func (a *Adapter) Run(ctx context.Context, opts agentport.AgentRunOptions) (agentport.AgentRun, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if opts.CWD == "" {
		return nil, errors.New("cwd is required for CodexAdapter.run")
	}

	sandbox := opts.Sandbox
	if sandbox == "" {
		sandbox = a.sandbox
	}
	if server := a.server(); server != nil {
		opts.Sandbox = sandbox
		return a.runOnServer(ctx, server, opts, false)
	}
	ignoreRules := true
	if a.ignoreRules != nil {
		ignoreRules = *a.ignoreRules
	}
	outputDir, err := os.MkdirTemp("", "lark-bridge-answer-")
	if err != nil {
		return nil, fmt.Errorf("create final answer directory: %w", err)
	}
	started := false
	defer func() {
		if !started {
			_ = os.RemoveAll(outputDir)
		}
	}()
	outputPath := filepath.Join(outputDir, "answer.txt")
	envOverrides, err := a.envOverrides()
	if err != nil {
		return nil, err
	}
	env := mergeEnv(os.Environ(), envOverrides)
	prepared, prepareErr := a.preparePrompt(opts)
	var instructions *string
	inputText := prepared.Prompt
	if a.ignoreUserConfig {
		instructions = &prepared.Instructions
	} else if existing, err := a.developerInstructions(ctx, opts.CWD, env); err == nil {
		merged := mergeInstructions(existing, prepared.Instructions)
		instructions = &merged
	} else {
		inputText = prepared.FallbackInstructions(opts.ThreadID) + "\n\n## user_message\n\n" + prepared.Prompt
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	a.promptInfo(map[string]any{"runId": opts.RunID, "nativeInstructions": instructions != nil, "instructionBytes": len(prepared.Instructions), "originalInputBytes": prepared.OriginalBytes, "inputBytes": len(inputText), "contextBytes": prepared.ContextBytes, "externalizedBytes": prepared.ExternalizedBytes, "resourceFallback": prepareErr != nil})
	args, err := compatcodex.BuildExecArgs(compatcodex.BuildExecArgsInput{
		CWD:                   opts.CWD,
		Sandbox:               sandbox,
		ThreadID:              opts.ThreadID,
		Model:                 opts.Model,
		Effort:                opts.Effort,
		Images:                opts.Images,
		IgnoreUserConfig:      a.ignoreUserConfig,
		IgnoreRules:           &ignoreRules,
		OutputLastMessage:     outputPath,
		DeveloperInstructions: instructions,
	})
	if err != nil {
		return nil, err
	}

	cmd := exec.Command(a.binary, args...)
	cmd.Dir = opts.CWD
	cmd.Env = env
	prepareProcessCommand(cmd)

	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return newFailedRun(opts.RunID, fmt.Sprintf("failed to spawn codex: %s", err.Error())), nil
	}

	stopGrace := a.stopGrace
	if opts.StopGraceMs > 0 {
		stopGrace = time.Duration(opts.StopGraceMs) * time.Millisecond
	}
	run := &processRun{
		pending:    prepared.Pending,
		runID:      opts.RunID,
		cmd:        cmd,
		events:     make(chan agentport.AgentEvent, 32),
		done:       make(chan struct{}),
		stderrDone: make(chan struct{}),
		stopGrace:  stopGrace,
		logger:     a.loggerSnapshot(),
		outputPath: outputPath,
	}
	started = true

	go run.captureStderr(stderr)
	go run.writePrompt(stdin, inputText)
	go run.stream(stdout)

	return run, nil
}

func (a *Adapter) preparePrompt(opts agentport.AgentRunOptions) (promptcontext.Result, error) {
	prepared, prepareErr := promptcontext.Prepare(promptcontext.Options{
		ProfileStateDir: a.profileStateDir, CWD: opts.CWD, Prompt: opts.Prompt,
		Identity: a.promptIdentity(), MaxContextBytes: a.promptContextMaxBytes,
		History: &a.history, SessionID: opts.ThreadID,
	})
	if prepareErr != nil {
		prepared = promptcontext.Result{Prompt: opts.Prompt, Instructions: promptport.BuildBridgeSystemPrompt(a.promptIdentity()), OriginalBytes: len(opts.Prompt)}
	}
	return prepared, prepareErr
}

type failedRun struct {
	runID  string
	events chan agentport.AgentEvent
	done   chan struct{}
}

func newFailedRun(runID string, message string) *failedRun {
	run := &failedRun{
		runID:  runID,
		events: make(chan agentport.AgentEvent, 1),
		done:   make(chan struct{}),
	}
	run.events <- terminalError(message)
	close(run.events)
	close(run.done)
	return run
}

func (r *failedRun) RunID() string {
	return r.runID
}

func (r *failedRun) Events() <-chan agentport.AgentEvent {
	return r.events
}

func (r *failedRun) Stop(context.Context) error {
	return nil
}

func (r *failedRun) WaitForExit(context.Context) (bool, error) {
	return true, nil
}

func (a *Adapter) loggerSnapshot() Logger {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.logger
}

func (a *Adapter) promptIdentity() *promptport.AgentBotIdentity {
	a.mu.RLock()
	defer a.mu.RUnlock()
	if a.botIdentity == nil || a.botIdentity.OpenID == "" {
		return nil
	}
	return &promptport.AgentBotIdentity{
		OpenID: a.botIdentity.OpenID,
		Name:   a.botIdentity.Name,
	}
}

func (a *Adapter) envOverrides() (map[string]string, error) {
	a.mu.RLock()
	defer a.mu.RUnlock()
	env := make(map[string]string, len(a.env)+1)
	for key, value := range a.env {
		env[key] = value
	}

	if a.codexHome != "" {
		env["CODEX_HOME"] = a.codexHome
		return env, nil
	}
	if !a.shouldInheritCodexHome() {
		if a.profileStateDir == "" {
			return nil, errors.New("profileStateDir is required when inheritCodexHome is false")
		}
		env["CODEX_HOME"] = filepath.Join(a.profileStateDir, "codex-home")
	}
	return env, nil
}

func (a *Adapter) shouldInheritCodexHome() bool {
	return a.inheritCodexHome == nil || *a.inheritCodexHome
}

type processRun struct {
	pending    promptcontext.PendingContext
	runID      string
	cmd        *exec.Cmd
	events     chan agentport.AgentEvent
	done       chan struct{}
	stderrDone chan struct{}
	stopGrace  time.Duration

	mu           sync.Mutex
	resultErr    error
	stopReason   compatcodex.CodexFinishReason
	runtimeError error
	stderr       bytes.Buffer
	logger       Logger
	outputPath   string
}

func (r *processRun) RunID() string {
	return r.runID
}

func (r *processRun) Events() <-chan agentport.AgentEvent {
	return r.events
}

func (r *processRun) Stop(ctx context.Context) error {
	r.setStopReason(compatcodex.CodexFinishInterrupted)
	if r.cmd.Process == nil {
		return nil
	}
	select {
	case <-r.done:
		return nil
	default:
	}

	if err := terminateProcess(r.cmd.Process); err != nil && !errors.Is(err, os.ErrProcessDone) {
		return err
	}

	timer := time.NewTimer(r.stopGrace)
	defer timer.Stop()
	select {
	case <-r.done:
		return nil
	case <-timer.C:
		if err := killProcess(r.cmd.Process); err != nil && !errors.Is(err, os.ErrProcessDone) {
			return err
		}
		select {
		case <-r.done:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (r *processRun) WaitForExit(ctx context.Context) (bool, error) {
	select {
	case <-r.done:
		r.mu.Lock()
		defer r.mu.Unlock()
		return true, r.resultErr
	case <-ctx.Done():
		return false, ctx.Err()
	}
}

func (r *processRun) captureStderr(stderr io.Reader) {
	defer close(r.stderrDone)

	scanner := bufio.NewScanner(stderr)
	scanner.Buffer(make([]byte, 0, 64*1024), maxScannerToken)
	for scanner.Scan() {
		line := scanner.Text()
		r.appendStderr(line)
		if isWindowsCommandNotFoundLine(line) {
			r.setRuntimeError(fmt.Errorf("failed to spawn codex: %s", strings.TrimSpace(line)))
			if r.cmd.Process != nil {
				_ = killProcess(r.cmd.Process)
			}
		}
	}
	if err := scanner.Err(); err != nil {
		r.setRuntimeError(fmt.Errorf("codex stderr read error: %w", err))
	}
}

func (r *processRun) writePrompt(stdin io.WriteCloser, text string) {
	_, err := io.WriteString(stdin, text)
	if closeErr := stdin.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		r.setRuntimeError(fmt.Errorf("codex stdin write error: %w", err))
	}
}

func (r *processRun) stream(stdout io.Reader) {
	defer close(r.events)
	defer close(r.done)
	if r.outputPath != "" {
		defer os.RemoveAll(filepath.Dir(r.outputPath))
	}
	output := &agentoutput.Stream{}
	var terminal *agentport.AgentEvent

	translator := compatcodex.NewCodexJsonlTranslatorWithReporter(func(event string, fields map[string]any) {
		if r.logger != nil {
			r.logger.Warn(event, fields)
		}
	})
	scanner := bufio.NewScanner(stdout)
	scanner.Buffer(make([]byte, 0, 64*1024), maxScannerToken)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		events, err := translator.TranslateLine([]byte(line))
		if err != nil {
			continue
		}
		for _, event := range events {
			if event.Type == agentport.EventDone || event.Type == agentport.EventError {
				terminal = &event
				continue
			}
			r.emit(output.Push(event))
		}
	}
	if err := scanner.Err(); err != nil {
		r.setRuntimeError(fmt.Errorf("codex stdout read error: %w", err))
	}

	// 等待 stderr 读取结束后再调用 Wait，防止其提前关闭管道。
	<-r.stderrDone
	exitCode := r.waitProcess()
	if reason := r.getStopReason(); reason != "" {
		stop := agentport.AgentEvent{Type: agentport.EventDone, TerminationReason: agentport.TerminationInterrupted}
		if terminal != nil {
			stop.ThreadID = terminal.ThreadID
		} else if finished := translator.Finish(reason); len(finished) > 0 {
			stop = finished[0]
		}
		if reason == compatcodex.CodexFinishTimeout {
			stop.TerminationReason = agentport.TerminationTimeout
		}
		terminal = &stop
	} else if runtimeErr := r.getRuntimeError(); runtimeErr != nil {
		failure := terminalError(fmt.Sprintf("codex runtime error: %s", runtimeErr.Error()))
		terminal = &failure
	} else if exitCode != 0 && (terminal == nil || terminal.Type != agentport.EventError) {
		failure := terminalExitError("codex", exitCode, r.stderrDetail())
		terminal = &failure
	}
	if terminal == nil {
		for _, event := range translator.Finish("") {
			terminal = &event
		}
	}
	success := terminal != nil && terminal.Type == agentport.EventDone && (terminal.TerminationReason == "" || terminal.TerminationReason == agentport.TerminationNormal)
	var finalText *string
	if success && r.outputPath != "" {
		if info, err := os.Stat(r.outputPath); err == nil && info.Size() <= maxScannerToken {
			if data, err := os.ReadFile(r.outputPath); err == nil {
				text := string(data)
				finalText = &text
			}
		}
	}
	if success && terminal.ThreadID != nil {
		r.pending.Remember(*terminal.ThreadID)
	}
	r.emit(output.Finish(finalText, success))
	if terminal != nil {
		r.emit([]agentport.AgentEvent{*terminal})
	}
}

func (r *processRun) waitProcess() int {
	err := r.cmd.Wait()
	exitCode := 0
	if r.cmd.ProcessState != nil {
		exitCode = r.cmd.ProcessState.ExitCode()
	} else if err != nil {
		exitCode = -1
	}

	var resultErr error
	if err != nil {
		var exitErr *exec.ExitError
		if !errors.As(err, &exitErr) {
			resultErr = err
		}
	}
	r.mu.Lock()
	r.resultErr = resultErr
	r.mu.Unlock()
	return exitCode
}

func (r *processRun) emit(events []agentport.AgentEvent) {
	for _, event := range events {
		r.events <- event
	}
}

func (r *processRun) setStopReason(reason compatcodex.CodexFinishReason) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.stopReason == "" {
		r.stopReason = reason
	}
}

func (r *processRun) getStopReason() compatcodex.CodexFinishReason {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.stopReason
}

func (r *processRun) setRuntimeError(err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.runtimeError == nil {
		r.runtimeError = err
	}
}

func (r *processRun) getRuntimeError() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.runtimeError
}

func (r *processRun) appendStderr(line string) {
	trimmed := strings.TrimSpace(line)
	if trimmed == "" {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	remaining := maxStderrDetail - r.stderr.Len()
	if remaining <= 0 {
		return
	}
	if len(trimmed) > remaining {
		trimmed = trimmed[:remaining]
	}
	if r.stderr.Len() > 0 {
		_ = r.stderr.WriteByte('\n')
	}
	_, _ = r.stderr.WriteString(trimmed)
}

func (r *processRun) stderrDetail() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.stderr.String()
}

func terminalError(message string) agentport.AgentEvent {
	return agentport.AgentEvent{
		Type:              agentport.EventError,
		Message:           stringPtr(message),
		TerminationReason: agentport.TerminationFailed,
	}
}

func terminalExitError(name string, exitCode int, stderr string) agentport.AgentEvent {
	message := fmt.Sprintf("%s exited with code %d", name, exitCode)
	if strings.TrimSpace(stderr) != "" {
		message += "; stderr omitted from chat output"
	}
	return terminalError(message)
}

func stringPtr(value string) *string {
	return &value
}

func mergeEnv(base []string, overrides map[string]string) []string {
	if len(overrides) == 0 {
		return base
	}
	type envEntry struct {
		key   string
		value string
	}
	merged := make(map[string]envEntry, len(base)+len(overrides))
	for _, entry := range base {
		key, value, ok := strings.Cut(entry, "=")
		if ok {
			merged[strings.ToLower(key)] = envEntry{key: key, value: value}
		}
	}
	for key, value := range overrides {
		merged[strings.ToLower(key)] = envEntry{key: key, value: value}
	}
	out := make([]string, 0, len(merged))
	for _, entry := range merged {
		out = append(out, entry.key+"="+entry.value)
	}
	return out
}

func isWindowsCommandNotFoundLine(line string) bool {
	return runtime.GOOS == "windows" &&
		strings.Contains(strings.ToLower(line), "is not recognized as an internal or external command")
}
