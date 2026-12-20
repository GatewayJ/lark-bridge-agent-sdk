package codex

import (
	"encoding/json"
	"fmt"

	"github.com/GatewayJ/lark-bridge-agent-sdk/internal/domain/permissions"
)

type SandboxMode = permissions.CodexSandboxMode

const (
	SandboxReadOnly         = permissions.CodexSandboxReadOnly
	SandboxWorkspaceWrite   = permissions.CodexSandboxWorkspaceWrite
	SandboxDangerFullAccess = permissions.CodexSandboxDangerFullAccess
)

type BuildExecArgsInput struct {
	CWD                   string
	Sandbox               SandboxMode
	ThreadID              string
	Model                 string
	Effort                string
	Images                []string
	IgnoreUserConfig      bool
	IgnoreRules           *bool
	OutputLastMessage     string
	DeveloperInstructions *string
}

func BuildExecArgs(input BuildExecArgsInput) ([]string, error) {
	if !isSafeSandbox(input.Sandbox) {
		return nil, fmt.Errorf("unsafe sandbox mode: %s", input.Sandbox)
	}

	globalFlags := []string{
		"--sandbox",
		string(input.Sandbox),
		"-c",
		"approval_policy=\"never\"",
		"-c",
		"shell_environment_policy.inherit=\"all\"",
	}
	if input.Effort != "" {
		value, _ := json.Marshal(input.Effort)
		globalFlags = append(globalFlags, "-c", "model_reasoning_effort="+string(value))
	}
	if input.DeveloperInstructions != nil {
		value, _ := json.Marshal(*input.DeveloperInstructions)
		globalFlags = append(globalFlags, "-c", "developer_instructions="+string(value))
	}
	if input.IgnoreUserConfig {
		globalFlags = append(globalFlags, "--ignore-user-config")
	}
	if input.IgnoreRules == nil || *input.IgnoreRules {
		globalFlags = append(globalFlags, "--ignore-rules")
	}
	globalFlags = append(globalFlags,
		"--skip-git-repo-check",
		"-C",
		input.CWD,
	)

	messageFlags := make([]string, 0, len(input.Images)*2+4)
	if input.Model != "" {
		messageFlags = append(messageFlags, "--model", input.Model)
	}
	if input.OutputLastMessage != "" {
		messageFlags = append(messageFlags, "--output-last-message", input.OutputLastMessage)
	}
	for _, path := range input.Images {
		messageFlags = append(messageFlags, "--image", path)
	}

	if input.ThreadID != "" {
		args := []string{"exec"}
		args = append(args, globalFlags...)
		args = append(args, "resume", "--json")
		args = append(args, messageFlags...)
		args = append(args, input.ThreadID, "-")
		return args, nil
	}

	args := []string{"exec", "--json"}
	args = append(args, globalFlags...)
	args = append(args, messageFlags...)
	if len(input.Images) > 0 {
		args = append(args, "--")
	}
	args = append(args, "-")
	return args, nil
}

func isSafeSandbox(sandbox SandboxMode) bool {
	return permissions.IsCodexSandboxMode(sandbox)
}
