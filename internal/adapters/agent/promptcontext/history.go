package promptcontext

import (
	"crypto/sha256"
	"encoding/json"
	"slices"
	"sync"
)

const (
	maxRememberedSessions = 128
	maxQuotesPerSession   = 32
)

type sessionKey struct{ cwd, id string }
type digest = [sha256.Size]byte

type remembered struct {
	quotes []digest
	rules  digest
}

// History belongs to one CLI adapter. Only successful turns add entries.
// Eviction and process restarts cause the next turn to include the original.
type History struct {
	mu     sync.Mutex
	recent map[sessionKey]remembered
}

func (h *History) Forget(cwd, id string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.recent, sessionKey{cwd, id})
}

func (h *History) contains(key sessionKey, hash digest) bool {
	if key.id == "" {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Contains(h.recent[key].quotes, hash)
}

type PendingContext struct {
	history *History
	cwd     string
	hashes  []digest
	rules   digest
}

func (p PendingContext) Remember(sessionID string) {
	h := p.history
	if h == nil || sessionID == "" || (len(p.hashes) == 0 && p.rules == (digest{})) {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.recent == nil {
		h.recent = make(map[sessionKey]remembered)
	}
	key := sessionKey{p.cwd, sessionID}
	if _, known := h.recent[key]; !known && len(h.recent) >= maxRememberedSessions {
		for old := range h.recent {
			delete(h.recent, old)
			break
		}
	}
	state := h.recent[key]
	recent := state.quotes
	for _, hash := range p.hashes {
		if !slices.Contains(recent, hash) {
			if len(recent) >= maxQuotesPerSession {
				recent = recent[1:]
			}
			recent = append(recent, hash)
		}
	}
	state.quotes = recent
	if p.rules != (digest{}) {
		state.rules = p.rules
	}
	h.recent[key] = state
}

// Keep message identity and a readable copy even if the CLI trims old turns.
func prepareQuotes(opts Options, root, body string) (string, []digest, int) {
	var entries []json.RawMessage
	if opts.History == nil || len(body) < 512 || json.Unmarshal([]byte(body), &entries) != nil {
		return body, nil, 0
	}
	var pending []digest
	replaced := 0
	for i, entry := range entries {
		if len(entry) < 512 {
			continue
		}
		var quote struct {
			MessageID   string `json:"messageId"`
			Unavailable bool   `json:"unavailable"`
		}
		if json.Unmarshal(entry, &quote) != nil || quote.MessageID == "" || quote.Unavailable {
			continue
		}
		hash := sha256.Sum256(entry)
		if opts.History.contains(sessionKey{opts.CWD, opts.SessionID}, hash) {
			path, err := saveContent(root, "quote.json", entry)
			if err == nil {
				ref, _ := json.Marshal(map[string]string{"messageId": quote.MessageID, "contentFile": path})
				if len(ref) < len(entry) {
					replaced += len(entry)
					entries[i] = ref
					continue
				}
			}
		}
		pending = append(pending, hash)
	}
	if replaced > 0 {
		raw, _ := json.Marshal(entries)
		body = string(raw)
	}
	return body, pending, replaced
}

// FallbackInstructions preserves the user's CLI settings when config/read
// fails. Reuse only rules already delivered to this exact thread.
func (r *Result) FallbackInstructions(sessionID string) string {
	h := r.Pending.history
	if h == nil || r.root == "" {
		return r.Instructions
	}
	r.Pending.rules = sha256.Sum256([]byte(r.Instructions))
	h.mu.Lock()
	previous := h.recent[sessionKey{r.Pending.cwd, sessionID}].rules
	h.mu.Unlock()
	if sessionID == "" || previous != r.Pending.rules {
		return r.Instructions
	}
	path, err := saveContent(r.root, "instructions.txt", []byte(r.Instructions))
	if err != nil {
		return r.Instructions
	}
	return "沿用本会话的 Lark 运行约定。如上下文缺失，请读取 " + path + "。仅在私聊中发起授权，不展示凭据。"
}
