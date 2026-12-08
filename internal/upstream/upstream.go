// Package upstream models provider-owned API keys and per-provider cooldowns:
// rate-limit backoff, circuit breakers, and per-model blocklists.
// Provider-specific error classification is delegated to internal/provider.
package upstream

import (
	"fmt"
	"net/http"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/axellageraldinc/xellter/internal/catalog"
	"github.com/axellageraldinc/xellter/internal/config"
	"github.com/axellageraldinc/xellter/internal/provider"
	"github.com/axellageraldinc/xellter/internal/store"
)

// Key is one upstream API key owned by a Provider.
type Key struct {
	Name string // unique id: "<provider>/<key name>"

	mu           sync.Mutex
	label        string // key name inside its provider
	providerID   string
	providerType string
	secret       string
	cfg          config.ProviderKey
	acct         *Account
	local        bool
	cooldown     time.Time
	fails        int
	breaker      time.Time
	blocked      map[string]time.Time // model -> until
	blockN       map[string]int
	lastErr      string
	lastOK       time.Time
}

// LocalKey is the stand-in key every attempt on a local model carries (ADR 0033).
func (p *Pool) LocalKey() *Key { return p.local }

// Pool is the set of provider keys and provider accounts.
type Pool struct {
	mu    sync.RWMutex
	keys  []*Key
	by    map[string]*Key
	accts map[string]*Account
	local *Key
	rr    atomic.Uint64
}

// NewPool returns an empty pool.
func NewPool() *Pool {
	return &Pool{
		by:    map[string]*Key{},
		accts: map[string]*Account{},
		local: &Key{
			Name: "local", label: "local", local: true,
			acct: &Account{Name: "local", Provider: "local"}, blocked: map[string]time.Time{}, blockN: map[string]int{},
		},
	}
}

// Reload applies a new config; state of keys and accounts with unchanged names
// is preserved. st may be nil.
func (p *Pool) Reload(cfg *config.Config, secrets map[string]string, _ *store.Store) {
	p.mu.Lock()
	defer p.mu.Unlock()

	type entry struct {
		id, providerID, providerType string
		k                            config.ProviderKey
	}
	var entries []entry
	for _, pc := range cfg.ProviderList() {
		for _, k := range pc.Keys {
			entries = append(entries, entry{
				id: pc.ID + "/" + k.Name, providerID: pc.ID, providerType: pc.Type, k: k,
			})
		}
	}

	next := make([]*Key, 0, len(entries))
	by := map[string]*Key{}
	accts := map[string]*Account{}
	for _, pc := range cfg.ProviderList() {
		a := p.accts[pc.ID]
		if a == nil {
			a = &Account{Name: pc.ID, Provider: pc.ID}
		}
		accts[pc.ID] = a
	}

	for _, e := range entries {
		k := p.by[e.id]
		if k == nil {
			k = &Key{Name: e.id, blocked: map[string]time.Time{}, blockN: map[string]int{}}
		}
		a := accts[e.providerID]
		if a == nil {
			a = &Account{Name: e.providerID, Provider: e.providerID}
			accts[e.providerID] = a
		}
		k.mu.Lock()
		k.label = e.k.Name
		k.providerID = e.providerID
		k.providerType = e.providerType
		k.cfg = e.k
		k.acct = a
		if s := secrets[e.k.KeyEnv]; s != k.secret {
			k.secret = s
			k.cooldown, k.breaker, k.fails = time.Time{}, time.Time{}, 0
		}
		k.mu.Unlock()
		next = append(next, k)
		by[e.id] = k
	}
	p.keys, p.by, p.accts = next, by, accts
}

// ClientKeys returns all keys available to a client (all configured provider keys).
func (p *Pool) ClientKeys(_ string) []*Key {
	p.mu.RLock()
	defer p.mu.RUnlock()
	out := make([]*Key, len(p.keys))
	copy(out, p.keys)
	return out
}

// ProviderKeys returns all keys belonging to providerID.
func (p *Pool) ProviderKeys(providerID string) []*Key {
	p.mu.RLock()
	defer p.mu.RUnlock()
	var out []*Key
	for _, k := range p.keys {
		if k.Provider() == providerID {
			out = append(out, k)
		}
	}
	return out
}

// AnySecretFor returns the first non-empty API key secret configured for providerID.
func (p *Pool) AnySecretFor(providerID string) string {
	p.mu.RLock()
	defer p.mu.RUnlock()
	for _, k := range p.keys {
		if k.Provider() == providerID {
			if s := k.Secret(); s != "" {
				return s
			}
		}
	}
	return ""
}

// KeysFor returns all keys that belong to the model's provider.
func (p *Pool) KeysFor(_ string, m *catalog.Model) []*Key {
	p.mu.RLock()
	defer p.mu.RUnlock()
	var out []*Key
	for _, k := range p.keys {
		if k.Offers(m) {
			out = append(out, k)
		}
	}
	return out
}

// Keys returns all keys in config order.
func (p *Pool) Keys() []*Key {
	p.mu.RLock()
	defer p.mu.RUnlock()
	out := make([]*Key, len(p.keys))
	copy(out, p.keys)
	return out
}

// Get returns a key by name.
func (p *Pool) Get(name string) *Key {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.by[name]
}

// Account returns the Account for providerID, if any.
func (p *Pool) Account(providerID string) *Account {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.accts[providerID]
}

// Accounts returns all provider accounts sorted by provider ID.
func (p *Pool) Accounts() []*Account {
	p.mu.RLock()
	defer p.mu.RUnlock()
	out := make([]*Account, 0, len(p.accts))
	for _, a := range p.accts {
		out = append(out, a)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Provider < out[j].Provider })
	return out
}

// Next returns a monotonic counter for round-robin across keys.
func (p *Pool) Next() uint64 { return p.rr.Add(1) }

// Provider returns the provider ID this key belongs to.
func (k *Key) Provider() string {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.providerID
}

// ProviderType returns the provider adapter type (openai, openrouter, anthropic, gemini, typesafe).
func (k *Key) ProviderType() string {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.providerType
}

// Offers reports whether this key belongs to m's provider.
func (k *Key) Offers(m *catalog.Model) bool {
	return m != nil && !m.IsLocal() && k.Provider() == m.ProviderID()
}

// Secret returns the current API key value.
func (k *Key) Secret() string {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.secret
}

// Label returns the short key name inside its provider.
func (k *Key) Label() string {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.label
}

// Config returns the key's config entry.
func (k *Key) Config() config.ProviderKey {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.cfg
}

// Account returns the key's provider account.
func (k *Key) Account() *Account {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.acct
}

// Check returns "" if this key can serve m right now, or a short reason why not.
func (k *Key) Check(m *catalog.Model, _ *catalog.Snapshot, now time.Time) string {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.local {
		return ""
	}
	return k.check(m, now)
}

// State reports whether the key itself is usable right now, independent of any model.
func (k *Key) State(now time.Time) string {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.secret == "" {
		return "no secret"
	}
	if now.Before(k.breaker) {
		return "circuit open"
	}
	if now.Before(k.cooldown) {
		return "cooldown"
	}
	k.acct.mu.Lock()
	cd := k.acct.cooldown
	k.acct.mu.Unlock()
	if now.Before(cd) {
		return "provider rate limited"
	}
	return ""
}

func (k *Key) check(m *catalog.Model, now time.Time) string {
	if k.secret == "" {
		return "missing secret " + k.cfg.KeyEnv
	}
	if now.Before(k.breaker) {
		return "circuit open"
	}
	if now.Before(k.cooldown) {
		return "key cooldown"
	}
	if until, ok := k.blocked[m.ID]; ok && now.Before(until) {
		return "model temporarily blocked on key"
	}
	a := k.acct
	a.mu.Lock()
	defer a.mu.Unlock()
	if now.Before(a.cooldown) {
		return "provider rate limited"
	}
	if !m.Free && now.Before(a.balanceEmpty) {
		return "insufficient balance"
	}
	return ""
}

// Reserve atomically checks whether the key can serve m right now.
func (k *Key) Reserve(m *catalog.Model, snap *catalog.Snapshot, now time.Time) string {
	return k.Check(m, snap, now)
}

// Success records a completed upstream call.
func (k *Key) Success(model string, now time.Time) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.fails = 0
	k.lastOK = now
	k.lastErr = ""
	delete(k.blocked, model)
	delete(k.blockN, model)
	k.acct.mu.Lock()
	k.acct.blockN = 0
	k.acct.mu.Unlock()
}

func backoff(base, max time.Duration, n int) time.Duration {
	d := base
	for i := 1; i < n && d < max; i++ {
		d *= 2
	}
	if d > max {
		d = max
	}
	return d
}

// Verdict is the router's reaction to an upstream failure.
type Verdict struct {
	Retry      bool
	Reason     string
	RetryAfter time.Duration
}

const (
	cooldownBase = 30 * time.Second
	cooldownMax  = 15 * time.Minute
	breakerFails = 5
	breakerOpen  = 2 * time.Minute
)

// Failure applies the effects of a failed attempt using the key's provider adapter.
func (k *Key) Failure(model string, status int, body []byte, retryAfter time.Duration, now time.Time) Verdict {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.local {
		return Verdict{Retry: status == 0 || status >= 500, Reason: fmt.Sprintf("local server status %d", status)}
	}
	a := k.acct
	blockModel := func(d time.Duration) {
		k.blockN[model]++
		if d == 0 {
			d = backoff(cooldownBase, cooldownMax, k.blockN[model])
		}
		k.blocked[model] = now.Add(d)
	}

	if status == 0 {
		k.lastErr = "network error"
		k.fails++
		if k.fails >= breakerFails {
			k.breaker = now.Add(breakerOpen)
			k.fails = 0
		}
		return Verdict{true, "network error", 0}
	}

	var hdr http.Header
	if retryAfter > 0 {
		hdr = http.Header{"Retry-After": []string{fmt.Sprintf("%d", int(retryAfter.Seconds()))}}
	}
	act := provider.Get(k.providerType).ClassifyError(status, body, hdr)
	k.lastErr = trim(act.Detail)

	switch act.Kind {
	case provider.ErrRateLimitAcct:
		d := retryAfter
		a.mu.Lock()
		if d <= 0 {
			a.blockN++
			d = backoff(cooldownBase, cooldownMax, a.blockN)
		}
		if d > cooldownMax {
			d = cooldownMax
		}
		a.cooldown = now.Add(d)
		a.mu.Unlock()
		return Verdict{true, "rate limited", retryAfter}
	case provider.ErrRateLimitKey:
		d := act.Cooldown
		if retryAfter > 0 {
			d = retryAfter
		}
		if d <= 0 {
			d = cooldownBase
		}
		k.cooldown = now.Add(d)
		return Verdict{true, "rate limited", d}
	case provider.ErrBalanceEmpty:
		a.mu.Lock()
		a.balanceEmpty = now.Add(10 * time.Minute)
		a.mu.Unlock()
		return Verdict{true, "insufficient balance", 0}
	case provider.ErrAuth:
		k.cooldown = now.Add(5 * time.Minute)
		k.fails++
		return Verdict{true, "key rejected", 0}
	case provider.ErrModelNotAllowed:
		blockModel(10 * time.Minute)
		return Verdict{true, "model unavailable on key", 0}
	case provider.ErrTransient:
		blockModel(0)
		return Verdict{true, "upstream error", 0}
	default:
		low := strings.ToLower(act.Detail)
		if strings.Contains(low, "context_length_exceeded") || strings.Contains(low, "maximum context length") {
			return Verdict{false, "context length exceeded", 0}
		}
		if strings.Contains(low, "model_not_found") || strings.Contains(low, "model not found") || strings.Contains(low, "no access") {
			blockModel(10 * time.Minute)
			return Verdict{true, "model unavailable on key", 0}
		}
		return Verdict{false, "client error", 0}
	}
}

func trim(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > 160 {
		return s[:160] + "..."
	}
	return s
}

// Status is the dashboard view of a key.
type Status struct {
	Name        string    `json:"name"`
	Label       string    `json:"label"`
	Provider    string    `json:"provider"`
	HasSecret   bool      `json:"has_secret"`
	CooldownEnd time.Time `json:"cooldown_until"`
	BreakerEnd  time.Time `json:"breaker_until"`
	Blocked     []string  `json:"blocked_models"`
	LastError   string    `json:"last_error"`
	LastOK      time.Time `json:"last_ok"`
}

// Status snapshots the key for display.
func (k *Key) Status(now time.Time) Status {
	k.mu.Lock()
	st := Status{
		Name: k.Name, Label: k.label, Provider: k.providerID,
		HasSecret: k.secret != "", CooldownEnd: k.cooldown, BreakerEnd: k.breaker,
		LastError: k.lastErr, LastOK: k.lastOK,
	}
	for m, until := range k.blocked {
		if now.Before(until) {
			st.Blocked = append(st.Blocked, m)
		}
	}
	k.mu.Unlock()
	sort.Strings(st.Blocked)
	return st
}

// ResetState clears runtime cooldowns and blocks on this key.
func (k *Key) ResetState() {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.cooldown, k.breaker, k.fails, k.lastErr = time.Time{}, time.Time{}, 0, ""
	k.blocked = map[string]time.Time{}
	k.blockN = map[string]int{}
}
