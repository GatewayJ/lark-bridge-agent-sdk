package lark

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	larkcore "github.com/larksuite/oapi-sdk-go/v3/core"
)

func TestFinalDeliveryRecoversFromTemporaryFailure(t *testing.T) {
	for _, scenario := range []string{"client_timeout", "gateway_timeout"} {
		t.Run(scenario, func(t *testing.T) {
			var mu sync.Mutex
			var ids []string
			server := newOAPICommentTestServer(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				if strings.Contains(r.URL.Path, "tenant_access_token") {
					fmt.Fprint(w, `{"code":0,"tenant_access_token":"test","expire":7200}`)
					return
				}
				var body struct {
					UUID string `json:"uuid"`
				}
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Error(err)
					return
				}
				mu.Lock()
				ids = append(ids, body.UUID)
				n := len(ids)
				mu.Unlock()
				if n == 1 {
					if scenario == "gateway_timeout" {
						w.WriteHeader(http.StatusGatewayTimeout)
						return
					}
					select {
					case <-r.Context().Done():
					case <-time.After(2 * time.Second):
						t.Error("client timeout missing")
					}
					return
				}
				fmt.Fprint(w, `{"code":0,"data":{"message_id":"om_final"}}`)
			})
			transport := newOAPICommentTestTransport(t, server)
			server.Client().Timeout = 150 * time.Millisecond
			result, err := transport.SendMessage(context.Background(), SendMessageRequest{
				ChatID:  "oc_test",
				Content: MessageContent{Markdown: "answer"},
				Options: SendOptions{ReplyTo: "om_test", Metadata: map[string]any{"finalDelivery": true}},
			})
			mu.Lock()
			defer mu.Unlock()
			t.Logf("requests=%d error=%T result=%s", len(ids), err, result.MessageID)
			if err != nil || result.MessageID != "om_final" || len(ids) != 2 || ids[0] == "" || ids[0] != ids[1] {
				t.Errorf("delivery error=%v result=%s ids=%v", err, result.MessageID, ids)
			}
		})
	}
}

func TestFinalDeliverySDKErrorTypes(t *testing.T) {
	for _, err := range []error{&larkcore.ClientTimeoutError{}, &larkcore.ServerTimeoutError{}, &larkcore.DialFailedError{}} {
		if !retryableDeliveryError(fmt.Errorf("request: %w", err)) {
			t.Errorf("expected retry for %T", err)
		}
	}
	for _, err := range []error{context.Canceled, &OAPIError{Code: 10001}} {
		if retryableDeliveryError(err) {
			t.Errorf("unexpected retry for %v", err)
		}
	}
}

func TestFinalDeliveryHonorsDeadlineDuringBackoff(t *testing.T) {
	var requests atomic.Int32
	server := newOAPICommentTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(r.URL.Path, "tenant_access_token") {
			fmt.Fprint(w, `{"code":0,"tenant_access_token":"test","expire":7200}`)
			return
		}
		requests.Add(1)
		w.WriteHeader(http.StatusGatewayTimeout)
	})
	transport := newOAPICommentTestTransport(t, server)
	ctx, cancel := context.WithTimeout(context.Background(), 250*time.Millisecond)
	defer cancel()
	_, err := transport.SendMessage(ctx, SendMessageRequest{
		ChatID: "oc_test", Content: MessageContent{Markdown: "answer"},
		Options: SendOptions{Metadata: map[string]any{"finalDelivery": true}},
	})
	if !errors.Is(err, context.DeadlineExceeded) || requests.Load() != 1 {
		t.Fatalf("requests=%d, err=%v", requests.Load(), err)
	}
}
