package bridge

import (
	"context"
	"time"

	"github.com/GatewayJ/lark-bridge-agent-sdk/internal/adapters/agent/codexcli"
	"github.com/GatewayJ/lark-bridge-agent-sdk/internal/adapters/codexhistory"
	"github.com/GatewayJ/lark-bridge-agent-sdk/internal/domain/profile"
)

type CodexThreadSourceKind string

const (
	CodexThreadSourceCLI       CodexThreadSourceKind = "cli"
	CodexThreadSourceVSCode    CodexThreadSourceKind = "vscode"
	CodexThreadSourceExec      CodexThreadSourceKind = "exec"
	CodexThreadSourceAppServer CodexThreadSourceKind = "appServer"
	CodexThreadSourceUnknown   CodexThreadSourceKind = "unknown"
)

type CodexThreadHistoryEntry struct {
	ThreadID    string  `json:"threadId"`
	SessionID   string  `json:"sessionId,omitempty"`
	Preview     string  `json:"preview"`
	CWD         string  `json:"cwd"`
	CreatedAtMs int64   `json:"createdAtMs"`
	UpdatedAtMs int64   `json:"updatedAtMs"`
	Source      string  `json:"source"`
	Name        *string `json:"name,omitempty"`
}

type CodexHistoryOptions struct {
	CWD            string
	Limit          int
	Timeout        time.Duration
	SourceKinds    []CodexThreadSourceKind
	UseStateDBOnly *bool
}

func (c *Client) ListCodexThreads(ctx context.Context, options CodexHistoryOptions) ([]CodexThreadHistoryEntry, error) {
	if c == nil {
		return nil, ErrNilClient
	}
	return c.ListCodexThreadsWithProfile(ctx, options, c.profile)
}

// ListCodexThreadsWithProfile lists history using the supplied profile
// snapshot without changing the Client's long-lived configuration.
func (c *Client) ListCodexThreadsWithProfile(ctx context.Context, options CodexHistoryOptions, profileConfig profile.Config) ([]CodexThreadHistoryEntry, error) {
	if c == nil {
		return nil, ErrNilClient
	}
	listOptions := c.codexHistoryListOptions(options, profileConfig)
	entries, err := c.codexHistoryProvider(profileConfig).List(ctx, listOptions)
	if err != nil {
		return nil, err
	}
	out := make([]CodexThreadHistoryEntry, 0, len(entries))
	for _, entry := range entries {
		out = append(out, CodexThreadHistoryEntry(entry))
	}
	return out, nil
}

func (c *Client) codexHistoryProvider(cfg profile.Config) *codexhistory.Provider {
	var opts codexhistory.ProviderOptions
	// A caller can explicitly list a different profile's history. Never
	// route that query through this profile's already authenticated server.
	current, requested := c.profile.Codex, cfg.Codex
	if adapter, ok := c.agent.(*codexcli.Adapter); ok && requested != nil && current != nil &&
		current.BinaryPath == requested.BinaryPath && current.CodexHome == requested.CodexHome &&
		current.InheritCodexHome == requested.InheritCodexHome && current.HTTPSProxy == requested.HTTPSProxy {
		opts.Call = adapter.HistoryCall()
	}
	return codexhistory.New(opts)
}

func (c *Client) codexHistoryListOptions(options CodexHistoryOptions, profileConfig profile.Config) codexhistory.ListOptions {
	cfg := profileConfig.Codex
	listOptions := codexhistory.ListOptions{
		CWD:             options.CWD,
		Limit:           options.Limit,
		Timeout:         options.Timeout,
		ProfileStateDir: c.profileStateDir,
		UseStateDBOnly:  options.UseStateDBOnly,
	}
	if cfg != nil {
		listOptions.Binary = cfg.BinaryPath
		listOptions.HTTPSProxy = cfg.HTTPSProxy
		listOptions.CodexHome = cfg.CodexHome
		inherit := cfg.InheritCodexHome
		listOptions.InheritCodexHome = &inherit
	}
	if listOptions.Binary == "" {
		listOptions.Binary = "codex"
	}
	if options.CWD == "" {
		listOptions.CWD = profileConfig.Workspaces.Default
	}
	if listOptions.CWD == "" {
		listOptions.CWD = "."
	}
	listOptions.SourceKinds = make([]codexhistory.ThreadSourceKind, 0, len(options.SourceKinds))
	for _, source := range options.SourceKinds {
		listOptions.SourceKinds = append(listOptions.SourceKinds, codexhistory.ThreadSourceKind(source))
	}
	return listOptions
}
