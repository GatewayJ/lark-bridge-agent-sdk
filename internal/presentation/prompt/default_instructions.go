package prompt

var DefaultAgentInstructions = []string{
	"普通 lark-cli 继承 LARK_CHANNEL=1 和当前 bridge profile，使用该 profile 的私有配置。",
	"保留 LARK_CHANNEL / LARK_CHANNEL_HOME / LARK_CHANNEL_PROFILE / LARK_CHANNEL_CONFIG / LARKSUITE_CLI_CONFIG_DIR，不要 unset 或使用 env -u 绕回本机普通配置。",
	"文件访问权限以当前执行环境为准；认证和 keychain 是否可用，以命令返回结果为准。",
	"遇到 lark-channel context detected but not bound 等绑定异常，停止操作，请用户重启 bridge 或运行 bridge doctor/preflight；不要改用普通 profile、自行 bind 或直接读取 config.json 的账号密钥，不输出密钥。",
}
