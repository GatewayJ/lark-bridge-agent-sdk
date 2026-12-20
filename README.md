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

## Chat controls

Send `/config` or `/help` to open the same panel. Use `/status` to check the
current session or `/stop` to interrupt it directly. Existing commands still work.

The panel opens with a refreshable status section above the session actions.
Direct messages also show the working directory, session ID and Codex usage.
Each form expands in place. Saving a form reloads the card and resets unsaved
edits in other forms. On large cards, some sections load when clicked.
Message and runtime settings are saved independently.
Resume history is available in direct messages. Administrators can also manage
workspaces, messaging and runtime preferences, access, app credentials,
services and comment tasks. Each action checks the operator’s permissions.

In groups, the admin panel only controls access for the current group. Open a direct message to view the full access list or change app credentials. Access lists are read-only without `ConfigPath`. Comment timeout changes apply to active runs and future replies on that comment.

In a direct message, **Refresh status** fetches fresh models and usage.
**Refresh history** only reloads sessions for the current directory. The panel
queries models, usage and history concurrently with independent timeouts of
4, 5 and 3 seconds. It reuses models for 5 minutes and usage and history for
60 seconds. Edits only fetch data needed by the action. If a refresh fails,
the panel labels the last successful result and its timestamp. Results expire
after 15 minutes. The agent probe in `/doctor` has a 15-second deadline.

To use a proxy for Codex, set `profiles.<name>.codex.httpsProxy` in `config.json`
to an HTTP or HTTPS origin such as `http://127.0.0.1:8080` and restart that
profile. Omit credentials, paths and query parameters. SDK callers can set
`CodexClientOptions.HTTPSProxy`. Only Codex child processes receive this
`HTTPS_PROXY` override. Feishu connections retain their existing network settings.

The `dashboard.action` log records the control, outcome, query sources and
timings in milliseconds for queueing, execution, rendering, waiting and delivery.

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

## Codex process lifetime

Each managed Codex profile starts its own `codex app-server` over stdio.
Conversations, `/compact`, history and usage queries share this connection.
`MaxProcesses` limits concurrent runs. `/stop` interrupts just the selected
turn. The bridge releases idle threads after five minutes and resumes them
by ID. Changing the working directory reloads the thread.

The Codex sandbox is fixed to `danger-full-access`. Both `defaultAccess` and
`maxAccess` default to `full`. The bridge rejects conflicting settings at client
creation and when reloading a profile. It also checks the sandbox returned
by app-server before submitting work. Only grant bot access to trusted users
and chats. Codex commands can modify files outside the workspace.

A server exit fails its active turns. The bridge restarts the process with
backoff and resumes history on the next message. Submitted work is never
automatically replayed. `Bridge.Shutdown` stops the server. Profiles that
inherit the same `CODEX_HOME` still share Codex settings and stored history.

Standalone `NewCodexClient` calls, `IgnoreUserConfig` and an unsuccessful
initial handshake use `codex exec`. `IgnoreRules` controls the exec-only
`--ignore-rules` flag. App-server applies native user and project `.rules`
and logs `codex.server.native_rules` when the flag was requested.

## Choose a model for the current conversation

Send `/status` to see the session model. If the CLI has not reported a model
and its default is unavailable, the status shows “CLI 默认模型”.
Send `/model` to open the dropdown, select a model and confirm.
For Codex, wait for the reasoning effort menu to refresh after changing models.
Choose a supported level or keep the default, then confirm. The selection
applies to this conversation and appears in `/status`.
You can also use `/model <name>`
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
the ten-minute timeout produce an explicit response. The same action is available under session management in `/config`.

## Prompt context

Codex receives bridge rules through `developer_instructions`. The adapter
preserves effective project and user instructions through `config/read`.
With `IgnoreUserConfig`, it passes bridge rules directly. If the query fails,
the adapter includes the rules in the message. Subsequent turns in the same thread
can reference a file once a turn with identical rules succeeds. Claude uses
`--append-system-prompt`.

Read-only commands preserve pending messages. Stopping work or switching
sessions cancels pending messages for the affected scope. Batches preserve the
sender, text, and `replyTo` of each entry in `user_input.messages`. Quoted
images share attachment limits with the current messages. Missing quotes use
`unavailable`. Partial forwards use `incomplete`. A missing explicit comment
reply ID skips processing.

Quotes, forwards, cards, and comment context share a 16 KiB inline budget.
Direct quotes take priority when space permits. Large payloads include a
preview of the beginning and end with the full JSON in a file. After a
successful turn, the same session can reuse a long quote through `contentFile`
when the message ID and content match. Edits, `/compact`, and restarts prompt
a fresh check. Current user text stays intact. Full card and OAuth instructions
are available as versioned files.

Set `preferences.promptContextMaxBytes` in the bot profile to change this budget
(4096–4194304 bytes, requires a restart). SDK clients can set
`PromptContextMaxBytes` and `ProfileStateDir`. Resources are private files under
the profile's `prompt-resources` directory, or an application cache directory for
standalone clients. Keep these files while conversations may reference them.
If resource storage fails, the adapter sends complete inline content.

`prompt.prepared` records preparation sizes and how Codex receives instructions.
`run.usage` records the CLI's numeric input, cached input, output, and reasoning
token counts. `run.intake` measures intake wait and context construction.
`run.started` separates worker pool wait, preparation, and process launch.
`run.first_output` measures time from submission to first output.
`run.delivery` measures elapsed time from the oldest queued message through
reply handling. The final reply waits up to 200 ms for progress completion.

Existing history keeps earlier prompt copies until native history compaction.
Use `/compact` in an existing Codex conversation when needed. Protocol reads add
tool requests, so total token usage depends on the task and cache behavior.
