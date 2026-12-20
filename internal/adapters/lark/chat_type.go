package lark

import (
	"context"
	"sync"
	"time"

	appintake "github.com/GatewayJ/lark-bridge-agent-sdk/internal/app/intake"
	larkim "github.com/larksuite/oapi-sdk-go/v3/service/im/v1"
)

// A chat's type is stable. Bound the number of IDs retained per transport.
type chatTypes struct {
	mu   sync.Mutex
	byID map[string]appintake.ChatType
}

func (c *chatTypes) remember(id string, kind appintake.ChatType) {
	if id == "" {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.byID == nil {
		c.byID = make(map[string]appintake.ChatType)
	}
	if _, exists := c.byID[id]; !exists && len(c.byID) >= 2048 {
		for key := range c.byID {
			delete(c.byID, key)
			break
		}
	}
	c.byID[id] = kind
}

func (c *chatTypes) lookup(id string) appintake.ChatType {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.byID[id]
}

// Card callbacks carry open_chat_id without chat_type. Never infer a direct
// conversation from the operator's identity when a chat ID is available.
func (t *OAPITransport) cardChatType(ctx context.Context, id string) appintake.ChatType {
	if cardActionLooksP2P(id) {
		return appintake.ChatTypeP2P
	}
	if kind := t.chatTypes.lookup(id); kind != "" {
		return kind
	}
	if t.client != nil && id != "" {
		query, cancel := context.WithTimeout(ctx, time.Second)
		defer cancel()
		resp, err := t.client.Im.V1.Chat.Get(query, larkim.NewGetChatReqBuilder().ChatId(id).Build())
		if err == nil && resp != nil && resp.Success() && resp.Data != nil && resp.Data.ChatMode != nil {
			switch mode := *resp.Data.ChatMode; mode {
			case "p2p", "group", "topic":
				kind := mapChatType(mode)
				t.chatTypes.remember(id, kind)
				return kind
			}
		}
	}
	return appintake.ChatTypeGroup
}
