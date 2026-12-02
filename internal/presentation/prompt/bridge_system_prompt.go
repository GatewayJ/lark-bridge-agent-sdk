package prompt

import (
	"fmt"
	"strings"

	_ "embed"
)

//go:embed bridge_system_prompt.txt
var systemTemplate string

//go:embed card_protocol.txt
var cardProtocol string

//go:embed oauth_protocol.txt
var oauthProtocol string

var BRIDGE_SYSTEM_PROMPT = renderSystemPrompt(cardProtocol, oauthProtocol)

func renderSystemPrompt(card, oauth string) string {
	return strings.NewReplacer("{{card_protocol}}", card, "{{oauth_protocol}}", oauth).Replace(systemTemplate)
}

func BuildBridgeSystemPrompt(identity *AgentBotIdentity) string {
	return withIdentity(BRIDGE_SYSTEM_PROMPT, identity)
}

func RuntimeSystemPrompt(identity *AgentBotIdentity, cardPath, oauthPath string) string {
	card := fmt.Sprintf("发送展示卡片、回调按钮或表单前，遵守 %q 中的协议；当前上下文缺少该版本说明时读取，已有说明可复用。", cardPath)
	oauth := fmt.Sprintf("登录授权或处理用户身份策略拒绝时，遵守 %q 中的流程；当前上下文缺少该版本说明时读取，已有说明可复用。", oauthPath)
	return withIdentity(renderSystemPrompt(card, oauth), identity)
}

func ProtocolFiles() map[string]string {
	return map[string]string{"cards.txt": cardProtocol, "oauth.txt": oauthProtocol}
}

func withIdentity(rules string, identity *AgentBotIdentity) string {
	if identity == nil || identity.OpenID == "" {
		return rules
	}

	nameSuffix := ""
	if identity.Name != "" {
		nameSuffix = fmt.Sprintf("，名字是「%s」", identity.Name)
	}
	return fmt.Sprintf("%s\n你的 open_id 是 `%s`%s。\n", rules, identity.OpenID, nameSuffix)
}

func PrefixBridgeSystemPrompt(userPrompt string, identity *AgentBotIdentity) string {
	return BuildBridgeSystemPrompt(identity) + "\n\n## user_message\n\n" + userPrompt
}
