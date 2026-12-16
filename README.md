# lark-bridge-agent-sdk

Go SDK for connecting Feishu/Lark PersonalAgent bots to local coding agents such as Codex CLI and Claude Code.

[中文 README](./README.zh.md)

## What It Provides

- `pkg/bridge`: public Go facade for profile bootstrap, in-process bridge startup, service control, Lark/Feishu transport wiring, card rendering, command handling, prompt helpers, telemetry, and lark-cli projection/preflight helpers.
- `cmd/lark-channel-bridge`: Go CLI entrypoint for profile/service workflows and first-run setup helpers.
- `examples/codex-feishu`: minimal Go host that connects a Feishu/Lark app to local Codex.

Ordinary embedders should prefer the stable profile/service facade:
`BootstrapProfileConfig`, `NewProfileBridge`, `StartProfileService`, and
`NewProfileServiceController`. Lower-level command, card, config, runtime,
fake transport, and lark-cli helpers are advanced/experimental before v1.

## Lineage

This SDK is extracted from the JavaScript-first
[lark-coding-agent-bridge](https://github.com/zarazhangrui/lark-coding-agent-bridge)
project and keeps its bridge semantics, prompt contract, Lark/Feishu runtime
behavior, and card/telemetry compatibility where those behaviors are useful to
Go hosts. Thanks to that JS implementation for proving the product shape and
for serving as the compatibility baseline.

## Install

```sh
go get github.com/GatewayJ/lark-bridge-agent-sdk/pkg/bridge@latest
```

Optional CLI install:

```sh
go install github.com/GatewayJ/lark-bridge-agent-sdk/cmd/lark-channel-bridge@latest
```

The module targets Go 1.23 or newer.

## Minimal Codex + Feishu Example

```go
package main

import (
	"context"
	"log"

	bridge "github.com/GatewayJ/lark-bridge-agent-sdk/pkg/bridge"
)

func main() {
	ctx := context.Background()

	_, err := bridge.BootstrapProfileConfig(bridge.BootstrapProfileOptions{
		RootDir:          "./.lark-channel",
		Profile:          "codex",
		AgentKind:        bridge.ConfigAgentCodex,
		AppID:            "cli_xxx",
		AppSecret:        bridge.SecretReference(bridge.SecretRef{Source: bridge.SecretSourceEnv, ID: "LARK_APP_SECRET"}),
		Tenant:           bridge.LarkCLITenantFeishu,
		DefaultWorkspace: "./workspace",
		Access: bridge.ConfigProfileAccess{
			AllowedUsers: []string{"ou_xxx"},
			Admins:       []string{"ou_xxx"},
		},
	})
	if err != nil {
		log.Fatal(err)
	}

	instance, _, err := bridge.NewProfileBridge(ctx, bridge.ProfileBridgeOptions{
		Home:               "./.lark-channel",
		Profile:            "codex",
		InitialOwnerOpenID: "ou_xxx",
	})
	if err != nil {
		log.Fatal(err)
	}

	if err := instance.Start(ctx); err != nil {
		log.Fatal(err)
	}
	defer instance.Shutdown(context.Background())

	select {}
}
```

Use the app creator or first authorized user's `open_id` for the placeholder
`ou_xxx`. Empty access lists are intentionally deny-by-default. For a runnable
version with environment variables and signal handling, see
[examples/codex-feishu](./examples/codex-feishu).

## Documentation

- [Go SDK usage](./docs/go-sdk-usage.md)
- [pkg/bridge facade](./docs/pkg/bridge.md)

## Validate

```sh
go test ./...
```

## Choose a model for the current conversation

Send `/model` or `/status` to check the current setting. Use `/model <name>`
to select a model, such as `/model gpt-5.2` for Codex or `/model sonnet` for
Claude Code. Send `/model default` to restore the CLI default.

You can choose a model before the first message. Changes apply to the next
turn and preserve history and queued messages. The choice persists across
bridge restarts for this conversation. Starting a new session with `/new` or
`/reset`, or resuming a different session, restores the CLI default.
The CLI checks model availability when the turn starts.

## Compact a Codex conversation

Send `/compact` to the bot in the conversation you want to compact. The bridge
resumes that conversation through Codex app-server and requests native history
compaction. It confirms success after the compaction item and turn finish,
retaining the same thread ID for subsequent messages.

The command requires a Codex version that supports `thread/compact/start`.
It uses the configured Codex binary and home, shares the normal process limit,
and rejects requests while the same conversation is busy. `/stop` cancels a
running compaction. Missing sessions, unsupported agents or APIs, failures, and
the ten-minute timeout produce an explicit response. `/help` lists the command.

## Prompt context

Codex receives the bridge's core rules through `developer_instructions`. The
adapter reads effective user and project instructions through `config/read`,
preserves them, and leaves configuration files unchanged. Resumed turns retain
one copy of these rules in model context. Unsupported config queries and
`IgnoreUserConfig` use the stdin prefix compatibility path. Claude receives the
same core rules through `--append-system-prompt`.

Complete card and OAuth instructions are stored as versioned local files and
read when needed. Quotes, forwarded messages, card payloads, and document comment
context share a 16 KiB inline budget. Larger sections become file references with
a short preview; the complete JSON is retained. The current user text and
attachment acceptance limits are unchanged.

Set `preferences.promptContextMaxBytes` in the bot profile to change this budget
(4096–4194304 bytes; restart the bridge after editing). SDK clients can set
`PromptContextMaxBytes` and `ProfileStateDir`. Resources are private files under
the profile's `prompt-resources` directory, or an application cache directory for
standalone clients. Keep these files while conversations may reference them.
If resource storage fails, the adapter sends complete inline content.

`prompt.prepared` records preparation sizes and the selected Codex injection
mode; `run.usage` records reported token usage without logging message content.
Existing history keeps earlier prompt copies until native history compaction;
use `/compact` in an existing Codex conversation when needed. Protocol reads add
tool requests, so total token usage depends on the task and cache behavior.
