package session

import (
	"encoding/json"
	"errors"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/GatewayJ/lark-bridge-agent-sdk/internal/domain/capability"
)

const catalogKeySeparator = "\x1f"

type CatalogStatus string

const (
	CatalogPending  CatalogStatus = "pending"
	CatalogActive   CatalogStatus = "active"
	CatalogArchived CatalogStatus = "archived"
)

type CatalogIdentity struct {
	ScopeID           string        `json:"scopeId"`
	AgentID           capability.ID `json:"agentId"`
	CWDRealpath       string        `json:"cwdRealpath"`
	PolicyFingerprint string        `json:"policyFingerprint"`
}

type CatalogEntry struct {
	CatalogIdentity
	Key           string        `json:"key"`
	Status        CatalogStatus `json:"status"`
	UpdatedAt     int64         `json:"updatedAt"`
	SessionID     string        `json:"sessionId,omitempty"`
	ThreadID      string        `json:"threadId,omitempty"`
	Model         string        `json:"model,omitempty"`
	Effort        string        `json:"effort,omitempty"`
	ReportedModel string        `json:"reportedModel,omitempty"`
	LastSummary   string        `json:"lastSummary,omitempty"`
}

type UpsertCatalogInput struct {
	CatalogIdentity
	Now           time.Time
	SessionID     string
	ThreadID      string
	ReportedModel string
	FromHistory   bool
	LastSummary   string
}

type ArchiveCatalogInput struct {
	CatalogIdentity
	Now time.Time
}

type CatalogGCOptions struct {
	Now                  time.Time
	MaxArchivedAge       time.Duration
	MaxEntriesPerScope   int
	MaxEntriesPerProfile int
}

type Catalog struct {
	mu      sync.Mutex
	path    string
	data    map[string]CatalogEntry
	lastErr error
	now     func() time.Time
}

func NewCatalog(path string) *Catalog {
	return &Catalog{
		path: path,
		data: map[string]CatalogEntry{},
		now:  time.Now,
	}
}

func SessionCatalogKey(input CatalogIdentity) string {
	return strings.Join([]string{
		input.ScopeID,
		string(input.AgentID),
		input.CWDRealpath,
		input.PolicyFingerprint,
	}, catalogKeySeparator)
}

func (c *Catalog) Load() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.path == "" {
		return nil
	}
	raw, err := os.ReadFile(c.path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		c.data = map[string]CatalogEntry{}
		return nil
	}
	var parsed []CatalogEntry
	if err := json.Unmarshal(raw, &parsed); err != nil {
		c.data = map[string]CatalogEntry{}
		return nil
	}
	c.data = map[string]CatalogEntry{}
	for _, entry := range parsed {
		normalized, ok := normalizeCatalogEntry(entry)
		if !ok {
			continue
		}
		c.data[normalized.Key] = normalized
	}
	return nil
}

func (c *Catalog) ActiveFor(input CatalogIdentity) (CatalogEntry, bool) {
	entry := c.CurrentFor(input)
	if entry.Status != CatalogActive {
		return CatalogEntry{}, false
	}
	return entry, true
}

// CurrentFor also returns a model chosen before the first turn has an ID.
func (c *Catalog) CurrentFor(input CatalogIdentity) CatalogEntry {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.currentLocked(input)
}

func (c *Catalog) currentLocked(input CatalogIdentity) CatalogEntry {
	entry, ok := c.data[SessionCatalogKey(input)]
	if !ok || !matchesIdentity(entry, input) {
		return CatalogEntry{}
	}
	if entry.Status == CatalogActive && isValidAgentEntry(entry) {
		return entry
	}
	if entry.Status == CatalogPending && entry.ThreadID == "" && entry.SessionID == "" {
		return entry
	}
	return CatalogEntry{}
}

func (c *Catalog) SetModel(input CatalogIdentity, model string) error {
	return c.SetModelAndEffort(input, model, "")
}

func (c *Catalog) SetModelAndEffort(input CatalogIdentity, model, effort string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	entry := c.currentLocked(input)
	if entry.Model == model && entry.Effort == effort {
		return nil
	}
	key := SessionCatalogKey(input)
	if entry.Status == CatalogPending && model == "" && effort == "" {
		return c.replaceLocked(key, nil)
	}
	if entry.Status == "" {
		entry = CatalogEntry{CatalogIdentity: input, Key: key, Status: CatalogPending}
	}
	if entry.Model != model {
		entry.ReportedModel = ""
	}
	entry.Model, entry.Effort = model, effort
	entry.UpdatedAt = c.now().UnixMilli()
	return c.replaceLocked(key, &entry)
}

// The caller holds c.mu so readers only see successfully saved changes.
func (c *Catalog) replaceLocked(key string, entry *CatalogEntry) error {
	previous, existed := c.data[key]
	if entry == nil {
		delete(c.data, key)
	} else {
		c.data[key] = *entry
	}
	c.persistLocked()
	if c.lastErr != nil {
		if existed {
			c.data[key] = previous
		} else {
			delete(c.data, key)
		}
	}
	return c.lastErr
}

func (c *Catalog) UpsertActive(input UpsertCatalogInput) (CatalogEntry, error) {
	if err := assertAgentIdentity(input); err != nil {
		return CatalogEntry{}, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	now := input.Now
	if now.IsZero() {
		now = c.now()
	}
	entry := CatalogEntry{
		CatalogIdentity: input.CatalogIdentity,
		Key:             SessionCatalogKey(input.CatalogIdentity),
		Status:          CatalogActive,
		UpdatedAt:       now.UnixMilli(),
		SessionID:       input.SessionID,
		ThreadID:        input.ThreadID,
		LastSummary:     input.LastSummary,
		ReportedModel:   input.ReportedModel,
	}
	previous := c.currentLocked(input.CatalogIdentity)
	if (previous.Status == CatalogPending && !input.FromHistory) ||
		(previous.SessionID == input.SessionID && previous.ThreadID == input.ThreadID) {
		entry.Model = previous.Model
		entry.Effort = previous.Effort
	}
	if err := c.replaceLocked(entry.Key, &entry); err != nil {
		return CatalogEntry{}, err
	}
	return entry, nil
}

func (c *Catalog) ArchiveActive(input ArchiveCatalogInput) (bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	key := SessionCatalogKey(input.CatalogIdentity)
	entry, ok := c.data[key]
	if entry.Status == CatalogPending {
		return false, c.replaceLocked(key, nil)
	}
	if !ok || entry.Status != CatalogActive {
		return false, nil
	}
	now := input.Now
	if now.IsZero() {
		now = c.now()
	}
	entry.Status = CatalogArchived
	entry.Model = ""
	entry.Effort = ""
	entry.ReportedModel = ""
	entry.UpdatedAt = now.UnixMilli()
	if err := c.replaceLocked(key, &entry); err != nil {
		return false, err
	}
	return true, nil
}

func (c *Catalog) Entries() []CatalogEntry {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.entriesLocked()
}

func (c *Catalog) GC(options CatalogGCOptions) {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := options.Now
	if now.IsZero() {
		now = c.now()
	}
	maxArchivedAge := options.MaxArchivedAge
	if maxArchivedAge <= 0 {
		maxArchivedAge = 90 * 24 * time.Hour
	}
	maxEntriesPerScope := options.MaxEntriesPerScope
	if maxEntriesPerScope <= 0 {
		maxEntriesPerScope = 20
	}
	maxEntriesPerProfile := options.MaxEntriesPerProfile
	if maxEntriesPerProfile <= 0 {
		maxEntriesPerProfile = 1000
	}

	for key, entry := range c.data {
		if entry.Status == CatalogArchived && now.Sub(time.UnixMilli(entry.UpdatedAt)) > maxArchivedAge {
			delete(c.data, key)
		}
	}

	byScope := map[string][]CatalogEntry{}
	for _, entry := range c.data {
		byScope[entry.ScopeID] = append(byScope[entry.ScopeID], entry)
	}
	for _, scoped := range byScope {
		sort.Slice(scoped, func(i, j int) bool { return scoped[i].UpdatedAt > scoped[j].UpdatedAt })
		if len(scoped) > maxEntriesPerScope {
			for _, entry := range scoped[maxEntriesPerScope:] {
				delete(c.data, entry.Key)
			}
		}
	}

	all := c.entriesLocked()
	sort.Slice(all, func(i, j int) bool { return all[i].UpdatedAt > all[j].UpdatedAt })
	if len(all) > maxEntriesPerProfile {
		for _, entry := range all[maxEntriesPerProfile:] {
			delete(c.data, entry.Key)
		}
	}
	c.persistLocked()
}

func (c *Catalog) Flush() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.lastErr
}

func (c *Catalog) ReplaceForTest(entries []CatalogEntry) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.data = map[string]CatalogEntry{}
	for _, entry := range entries {
		c.data[entry.Key] = entry
	}
	c.persistLocked()
}

func (c *Catalog) entriesLocked() []CatalogEntry {
	entries := make([]CatalogEntry, 0, len(c.data))
	for _, entry := range c.data {
		entries = append(entries, entry)
	}
	return entries
}

func (c *Catalog) persistLocked() {
	if c.path == "" {
		return
	}
	payload, err := json.MarshalIndent(c.entriesLocked(), "", "  ")
	if err != nil {
		c.lastErr = err
		return
	}
	payload = append(payload, '\n')
	c.lastErr = writeFileAtomic(c.path, payload, 0o600)
}

func normalizeCatalogEntry(entry CatalogEntry) (CatalogEntry, bool) {
	if entry.Key == "" ||
		entry.ScopeID == "" ||
		(entry.AgentID != capability.IDClaude && entry.AgentID != capability.IDCodex) ||
		entry.CWDRealpath == "" ||
		entry.PolicyFingerprint == "" ||
		(entry.Status != CatalogActive && entry.Status != CatalogArchived && entry.Status != CatalogPending) ||
		entry.UpdatedAt == 0 {
		return CatalogEntry{}, false
	}
	return entry, true
}

func matchesIdentity(entry CatalogEntry, input CatalogIdentity) bool {
	return entry.ScopeID == input.ScopeID &&
		entry.AgentID == input.AgentID &&
		entry.CWDRealpath == input.CWDRealpath &&
		entry.PolicyFingerprint == input.PolicyFingerprint &&
		entry.Key == SessionCatalogKey(input)
}

func isValidAgentEntry(entry CatalogEntry) bool {
	if entry.AgentID == capability.IDClaude {
		return entry.SessionID != "" && entry.ThreadID == ""
	}
	return entry.ThreadID != "" && entry.SessionID == ""
}

func assertAgentIdentity(input UpsertCatalogInput) error {
	if input.AgentID == capability.IDClaude {
		if input.SessionID == "" || input.ThreadID != "" {
			return errors.New("Claude catalog entries require sessionId and must not include threadId")
		}
		return nil
	}
	if input.ThreadID == "" || input.SessionID != "" {
		return errors.New("Codex catalog entries require threadId and must not include sessionId")
	}
	return nil
}
