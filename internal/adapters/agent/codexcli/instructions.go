package codexcli

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"time"
)

// Read effective instructions through Codex so project and user configuration
// keep their native precedence. No configuration file is changed.
func (a *Adapter) developerInstructions(ctx context.Context, cwd string, env []string) (string, error) {
	if a.ignoreUserConfig {
		return "", errors.New("user configuration loading is disabled")
	}
	queryCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	cmd := exec.Command(a.binary, "app-server", "--listen", "stdio://")
	cmd.Dir, cmd.Env = cwd, env
	prepareProcessCommand(cmd)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return "", err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		return "", err
	}
	cmd.Stderr = io.Discard
	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		_ = stdout.Close()
		return "", err
	}
	stop := context.AfterFunc(queryCtx, func() { _ = killProcess(cmd.Process) })
	defer func() {
		_ = stdin.Close()
		_ = killProcess(cmd.Process)
		_ = cmd.Wait()
		stop()
	}()
	result, err := readDeveloperInstructions(stdin, stdout, cwd)
	if queryCtx.Err() != nil {
		return "", queryCtx.Err()
	}
	return result, err
}

func readDeveloperInstructions(stdin io.Writer, stdout io.Reader, cwd string) (string, error) {
	encoder := json.NewEncoder(stdin)
	send := func(id int, method string, params any) error {
		return encoder.Encode(map[string]any{"id": id, "method": method, "params": params})
	}
	if err := send(1, "initialize", map[string]any{"clientInfo": map[string]string{"name": "lark_bridge_instructions", "version": "1.0.0"}}); err != nil {
		return "", err
	}
	scanner := bufio.NewScanner(stdout)
	scanner.Buffer(make([]byte, 64*1024), maxScannerToken)
	stage := 1
	for scanner.Scan() {
		var msg struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Result json.RawMessage `json:"result"`
			Error  json.RawMessage `json:"error"`
		}
		if json.Unmarshal(scanner.Bytes(), &msg) != nil {
			return "", errors.New("invalid config response")
		}
		if msg.Method != "" && len(msg.ID) > 0 {
			return "", errors.New("config query requested interaction")
		}
		if string(msg.ID) != fmt.Sprint(stage) {
			continue
		}
		if len(msg.Error) > 0 && string(msg.Error) != "null" {
			return "", errors.New("Codex config query failed")
		}
		if len(msg.Result) == 0 || string(msg.Result) == "null" {
			return "", errors.New("missing config response")
		}
		if stage == 1 {
			if err := encoder.Encode(map[string]any{"method": "initialized", "params": map[string]any{}}); err != nil {
				return "", err
			}
			if err := send(2, "config/read", map[string]any{"cwd": cwd, "includeLayers": false}); err != nil {
				return "", err
			}
			stage = 2
			continue
		}
		var response struct {
			Config map[string]json.RawMessage `json:"config"`
		}
		if json.Unmarshal(msg.Result, &response) != nil || response.Config == nil {
			return "", errors.New("missing effective config")
		}
		var value string
		if raw := response.Config["developer_instructions"]; len(raw) > 0 && string(raw) != "null" {
			if json.Unmarshal(raw, &value) != nil {
				return "", errors.New("invalid developer instructions")
			}
		}
		return value, nil
	}
	if err := scanner.Err(); err != nil {
		return "", err
	}
	return "", errors.New("Codex exited before returning config")
}

func mergeInstructions(existing, bridge string) string {
	if strings.TrimSpace(existing) == "" {
		return bridge
	}
	return existing + "\n\n" + bridge
}

func (a *Adapter) promptInfo(fields map[string]any) {
	if logger, ok := a.loggerSnapshot().(interface{ Info(string, map[string]any) }); ok {
		logger.Info("prompt.prepared", fields)
	}
}
