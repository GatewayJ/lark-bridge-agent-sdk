# lark-bridge-agent-sdk

用于把飞书 / Lark PersonalAgent 机器人接到本地 Codex CLI、Claude Code 等编程 agent 的 Go SDK。

[English README](./README.md)

## 提供什么

- `pkg/bridge`：公开 Go SDK facade，覆盖 profile 初始化、进程内 bridge 启动、系统服务控制、飞书 / Lark transport、卡片渲染、命令处理、提示词构造、telemetry、lark-cli projection / preflight 等能力。
- `cmd/lark-channel-bridge`：Go CLI 入口，用于 profile / service 工作流和首次配置辅助流程。
- `examples/codex-feishu`：最小 Go 程序示例，把飞书 / Lark app 接到本地 Codex。

普通接入方建议优先使用稳定的 profile / service facade：
`BootstrapProfileConfig`、`NewProfileBridge`、`StartProfileService` 和
`NewProfileServiceController`。更底层的命令、卡片、配置、runtime、fake
transport 与 lark-cli helper 在 v1 前属于高级 / 实验 API。

## 来源与致谢

这个 SDK 从 JavaScript 优先的
[lark-coding-agent-bridge](https://github.com/GatewayJ/lark-coding-agent-bridge)
项目中拆出，并尽量保持它已经验证过的 bridge 语义、提示词契约、飞书 /
Lark 运行行为、卡片和 telemetry 兼容性。感谢 JS 版本先把产品形态和边界跑通，
这个 Go SDK 以它作为兼容基线。

## 安装

```sh
go get github.com/GatewayJ/lark-bridge-agent-sdk/pkg/bridge@latest
```

如果需要 CLI：

```sh
go install github.com/GatewayJ/lark-bridge-agent-sdk/cmd/lark-channel-bridge@latest
```

当前 module 目标版本是 Go 1.23 或更高。

## 聊天中的配置与状态

发送 `/config` 或 `/help` 打开操作面板。顶部默认展开“运行状态”，可以刷新任务队列、模型和推理级别。私聊中还会显示会话 ID、工作目录、Codex 账户额度和重置时间。状态下方可以新建会话、压缩 Codex 会话或停止任务。

点击功能名称，在当前卡片中展开对应表单。保存后卡片会重新读取配置，其他表单尚未提交的内容会重置。卡片接近飞书大小或组件数量限制时，部分表单会在点击时加载。私聊可以恢复历史会话。卡片无法显示时，机器人会尝试发送文字提示。原有命令继续可用。

在群聊中，管理员可以通过面板添加或移除当前群。完整访问名单和应用账号设置仅在私聊中显示。未配置 `ConfigPath` 时，访问名单仅供查看。评论超时设置会立即应用到同一条评论的运行中任务和后续回复。

在私聊中，管理员可以管理工作目录、访问名单、应用账号、服务和评论任务。消息设置和运行设置分别保存。展开“运行设置”后，可以在“默认工作目录（cwd）”输入已存在的绝对路径或 `~/目录`。提交后保存到当前 profile，并从后续任务开始生效。通过 `/cd` 设置了独立目录的会话继续使用该目录。

在私聊中发送 `/status` 可以查看工作目录并查询最新的 Codex 账户额度、重置时间和可用的 credits。重置时间采用 UTC。点击“刷新状态”会重新查询模型和额度。点击“刷新历史会话”只会重新查询当前目录的历史会话。

打开面板时，模型列表可复用 5 分钟，额度和历史会话可复用 60 秒。三项查询并行执行，超时时间分别为 4 秒、5 秒和 3 秒。表单提交只查询操作涉及的数据。刷新失败时，面板会标明最近一次成功读取的时间。超过 15 分钟的记录不再显示，可以手动刷新。运行诊断时，Agent 响应检查最多等待 15 秒。

如果 Codex 需要代理，在 `config.json` 对应的 `profiles.<name>.codex.httpsProxy` 中填写 HTTP 或 HTTPS 代理地址，例如 `http://127.0.0.1:8080`，保存后重启对应服务。代理地址不支持账号、密码、路径或查询参数。SDK 使用 `CodexClientOptions.HTTPSProxy`。此设置只向 Codex 子进程传入 `HTTPS_PROXY`，飞书连接继续使用原有网络设置。

日志中的 `dashboard.action` 记录按钮名称、执行结果、查询来源以及排队、命令执行、卡片生成、等待和发送耗时。耗时以毫秒为单位。

过程消息发送失败后，bridge 继续接收任务结果并发送最终回复。最终回复遇到网络错误或限流时最多尝试三次，同一段内容重试使用相同消息标识。已有过程消息会尝试结束，并记录失败原因。

## 最小 Codex + 飞书例子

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

把 `ou_xxx` 替换成 app 创建人或首个授权用户的 `open_id`。空 access 列表会按
deny-by-default 处理。带环境变量、信号处理和 owner/allowed users 的可运行版本见
[examples/codex-feishu](./examples/codex-feishu)。

## 文档

开启 CoT 后，过程播报和工具记录保留在 CoT，聊天中只发送单独的最终答案。
授权、确认和补充问题会立即作为普通消息显示，不依赖抽屉入口；发送提示不会
结束运行或关闭 CoT。OAuth 仍在同一轮前台等待，授权完成后继续。自定义适配器
可使用 `Event.Phase` 和 `EventUserAction`，详见 [消息协议](./docs/pkg/bridge.md)。

- [Go SDK 使用说明](./docs/go-sdk-usage.md)
- [pkg/bridge facade](./docs/pkg/bridge.md)

## 验证

```sh
go test ./...
```

## Codex 进程管理

每个由 Bridge 管理的 Codex profile 启动一个独立的 `codex app-server`，
通过标准输入和输出处理对话、`/compact`、历史查询和用量查询。
`MaxProcesses` 限制同时运行的任务数量。`/stop` 只中断当前会话的任务。
会话空闲五分钟后释放，收到下一条消息时按会话 ID 恢复。
工作目录变化时，Bridge 重新加载会话。

Codex 沙箱固定为 `danger-full-access`，`defaultAccess` 和 `maxAccess`
均默认为 `full`。创建客户端或重新读取 profile 时，Bridge 拒绝冲突配置。
提交任务前还会核验 app-server 返回的沙箱类型。Codex 可以修改工作目录以外的文件，
请仅允许可信用户和群聊使用机器人。

进程异常退出时，正在运行的任务会报告失败。Bridge 自动重启进程，
收到下一条消息时恢复会话，不会自动重发已提交的任务。
`Bridge.Shutdown` 关闭对应进程。使用同一 `CODEX_HOME` 的 profile
仍然共享 Codex 配置和保存的历史记录。

独立使用 `NewCodexClient`、启用 `IgnoreUserConfig` 或首次连接失败时，
Bridge 使用 `codex exec`。`IgnoreRules` 控制 `exec` 的 `--ignore-rules`。
app-server 使用用户及项目的 `.rules`，启用 `IgnoreRules` 时记录
`codex.server.native_rules` 提示。

## 指定当前会话的模型

发送 `/status` 查看当前会话的模型。未指定模型时，显示 CLI 报告的模型名称或默认配置中的模型名称。无法获取名称时显示“CLI 默认模型”。
发送 `/model` 打开下拉表单，选择模型并点击“确认选择”。也可以发送 `/model <模型名称>` 指定模型。
Codex 的表单还可以选择推理级别。切换模型后，等待卡片更新可选级别，再点击“确认选择”。选择“跟随默认”使用 Codex 配置或模型默认值。`/status` 同时显示推理级别。
例如，Codex 可以使用 `/model gpt-5.2`，Claude Code 可以使用 `/model sonnet`。
发送 `/model default` 恢复 CLI 默认模型。

可以在第一条消息之前指定模型。更改从下一轮开始生效，保留会话历史和排队中的消息。
设置只影响当前会话，重启后仍然有效。`/new`、`/reset` 或恢复其他历史会话后，
使用 CLI 默认模型。模型是否可用由 CLI 在运行时确认。

## 压缩 Codex 会话

在需要压缩的机器人会话中发送 `/compact`。bridge 使用 Codex app-server
恢复当前会话并请求原生历史压缩，收到压缩完成和 turn 完成事件后回复结果。
后续消息继续使用相同的会话 ID。

此指令需要 Codex 支持 `thread/compact/start`，使用配置中的 Codex 程序和
home，并遵守现有进程数量限制。当前会话有任务运行时会提示等待，运行中的
压缩可以使用 `/stop` 取消。没有会话、Agent 或 API 不支持、执行失败以及
超过十分钟的情况都会返回提示。也可以在操作面板的“会话管理”中选择“压缩会话”。

## 提示词与上下文

Codex 通过 `developer_instructions` 接收 Bridge 规则。默认使用 `config/read`
保留用户和项目的有效规则，启用 `IgnoreUserConfig` 时直接传入 Bridge 规则。
配置查询失败时，Bridge 在消息中传入规则。同一会话成功处理过相同规则后，
后续请求提供规则文件路径。Claude 通过 `--append-system-prompt` 接收规则。

查询命令保留排队消息。停止任务、切换会话或重置工作区时，取消对应会话的排队消息。
合并消息按 `user_input.messages` 的顺序保留正文、发送者和 `replyTo`。
引用图片和当前附件共用数量与大小限制。引用读取失败时标记 `unavailable`，
合并转发缺少内容时标记 `incomplete`。文档评论指定的回复不存在时跳过处理。

引用、合并转发、卡片和文档评论共享 16 KiB 预算。超过预算时优先保留直接引用，
其余长内容提供首尾摘录和完整 JSON 文件。相同会话成功处理过的长引用再次出现时，
Bridge 根据消息 ID 和内容版本提供 `contentFile`。更改引用、使用 `/compact`
或重启 Bridge 后会重新判断。当前消息正文保持完整。卡片和 OAuth 说明按需读取。

在机器人 profile 中设置 `preferences.promptContextMaxBytes` 可以调整预算，
范围为 4096–4194304 字节，修改后重启 bridge。SDK 客户端可以设置
`PromptContextMaxBytes` 和 `ProfileStateDir`。文件保存在 profile 的
`prompt-resources` 目录。独立客户端使用应用缓存目录。文件仅供当前用户读取，
会话仍可能引用时需要保留。文件保存失败时，adapter 继续传入完整内容。

`prompt.prepared` 记录字节数和规则传入方式。`run.usage` 记录 CLI 提供的
输入、缓存输入、输出和推理 token 数。其他包含凭据的字段仍会隐藏。
`run.intake` 记录消息等待与准备上下文的耗时。`run.started` 记录进程名额等待、
准备和启动耗时。`run.first_output` 记录从提交到首次输出的耗时。
`run.delivery` 记录从首条消息进入队列到回复流程结束的总耗时。

常驻 Codex 准备会话的默认时限为 120 秒，包含获取连接、读取配置、查询模型、
创建或恢复会话的时间。机器人 profile 可设置 `preferences.codexSetupTimeoutSeconds`
（1–3600 秒），修改后重启 Bridge。SDK 客户端可设置 `CodexClientOptions.SetupTimeout`。
`codex.setup.completed` 和 `codex.setup.failed` 记录阶段和耗时。
`attempt` 表示第几次准备会话，`rpcAttempt` 表示本次连接中该 RPC 的尝试次数，
`requestId` 用于查找对应的请求。查询模型列表时只读取一次配置。
会话准备期间连接中断时允许重新连接一次。提交任务后不会重复发送 `turn/start`。

CoT 创建和更新遇到临时连接故障时，只有确认请求尚未发出或服务明确返回限流错误，
才会按原顺序重试，最多尝试三次。普通进度消息成功发出后，Bridge 才会提示已恢复展示。
任务结束时直接发送最终回复，所有分段和重试共用 30 秒，每个分段重试时沿用自己的 UUID。
普通 Markdown 消息更新失败时，Bridge 会保留时间发送尚未显示的回复内容。
如果任务结束后才收到 CoT 创建响应，Bridge 会使用返回的消息标识关闭进度消息。
关闭请求超时后可以使用同一标识重试，飞书明确返回消息已结束时视为成功。

内置 HTTP 客户端记录失败、重试及耗时达到 2 秒的请求，可通过 `lark.http.failed` 和
`lark.http.completed` 查看 DNS、TCP、TLS、连接复用、写入请求和等待首个响应字节的情况。
`bodyMs` 记录读取响应正文的耗时，`durationMs` 包含读取正文的时间。

已有会话中的重复内容可以通过 `/compact` 压缩。读取协议会增加工具请求，
总 token 使用量取决于任务内容及缓存情况。
