`scripts/eval_bridge_prompt.py` 使用本机 Codex CLI 比较两份固定提示，要求显式指定相同模型和推理强度。两份提示在同一临时目录交替运行，每次使用独立会话。

```sh
git show <baseline-commit>:internal/presentation/prompt/bridge_system_prompt.txt > /tmp/bridge-baseline.txt
python3 scripts/eval_bridge_prompt.py \
  --baseline /tmp/bridge-baseline.txt \
  --prompt internal/presentation/prompt/bridge_system_prompt.txt \
  --model <model> --effort <effort> --repeats 5 \
  --output /tmp/bridge-evaluation.json
```

验证群聊授权限制、无法签名时的选择方式、补充问题后的结束条件、即时授权提示与前台等待、恢复会话后授权成功的身份配置顺序。模型返回计划中的命令和消息，不执行飞书操作。包含协议占位符的提示会生成临时协议文件，允许模型使用 `cat` 读取这些文件；其他工具调用使验证失败。

输出记录每次判断结果、耗时和 CLI 报告的 token 使用量。输入 token 包含 CLI 自带的上下文，缓存 token 单独记录。脚本不修改本机模型配置，但沿用认证和用户配置；两组测试必须在同一次运行中完成，以保持这些条件一致。

此测试验证模型对规则的理解。实际工具执行、真实浏览器授权、飞书消息投递和真实 resume 由其他功能测试或人工验证负责。不能根据这组离线判断宣称全部任务完成率提高。

2026-09-27 使用 `codex-cli 0.157.0`、`gpt-6-astra`、`medium` 完成五轮对照，旧提示取自 `866fc78`，每轮包括五个独立场景。两组均未调用工具，缓存输入 token 均为零。

| 提示 | 通过场景 | 平均输入 token | 耗时中位数（秒） | 平均耗时（秒） |
| --- | --- | --- | --- | --- |
| baseline | 25/25 | 22051 | 24.27 | 25.04 |
| current | 25/25 | 20905 | 26.53 | 26.98 |

本次对照的新提示输入 token 减少约 5.2%，该比例包含 CLI 自带上下文。两组规则判断均通过；样本数量有限，耗时结果不足以证明执行速度改善。

2026-12-02 使用 `gpt-6-astra`、`medium` 验证按需读取协议的新提示，三轮共
15 个场景全部通过。补充说明已读取的同版本协议可以复用后，五个场景再次
全部通过，没有额外工具操作。最后一轮 baseline 输入为 20150 token；新提示
输入为 39558 token，其中缓存为 19328 token。此次场景同时需要卡片和授权
协议，读取文件增加了请求次数，这组结果用于判断规则是否保持有效。

连续会话使用本机 Codex CLI 和本地模拟模型服务验证，不联系模型服务：

```sh
LARK_BRIDGE_TEST_CODEX=/absolute/path/to/codex \
  go test ./internal/adapters/agent/codexcli \
  -run TestNativeCodexPromptContext -v -count=1 -timeout=180s
```

此测试使用独立配置，执行 20 轮对话、一次 `/compact` 对应的原生压缩，并在
中途重建 adapter。它检查模型请求中核心规则和原用户规则各出现一次，同时
检查用户配置文件保持原样。测试配置关闭插件和应用，消除外部插件下载。
`promptcontext` 测试另外检查超长内容的完整保存、正文预算、文件权限、profile
隔离和恢复会话后的文件引用。

2026-12-02 使用 `codex-cli 0.153.4` 通过上述测试：21 次模型请求，包括本地
历史总结请求，均只包含一份 bridge 核心规则和一份用户规则。使用
`o200k_base` 估算，原固定提示为 1714 token，包含本机 profile 绝对路径的新
核心提示为 910 token，减少约 47%；两者均未包含机器人身份和用户正文。
