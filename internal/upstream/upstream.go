// Package upstream models provider-owned API keys and per-provider accounts:
// cooldowns, circuit breakers, allow-lists, and optional account-wide limits.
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
	Name string // unique id: "<provider>/<key name>", or "account/<provider>" for a read-only account key

	mu           sync.Mutex
	label        string // key name inside its provider
	providerID   string
	providerType string
	secret       string
	cfg          config.ProviderKey
	acct         *Account
	local        bool
	readOnly     bool
	capable      string
	cooldown     time.Time
	fails        int
	breaker      time.Time
	blocked      map[string]time.Time // model -> until
	blockN       map[string]int
	learned      map[string]struct{} // optional probed/learned model allow-list; nil = unrestricted
	probed       bool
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
// is preserved. st may be nil (tests).
func (p *Pool) Reload(cfg *config.Config, secrets map[string]string, st *store.Store) {
	p.mu.Lock()
	defer p.mu.Unlock()

	type entry struct {
		id, providerID, providerType string
		k                            config.ProviderKey
		readOnly                     bool
	}
	var entries []entry
	for _, pc := range cfg.ProviderList() {
		for _, k := range pc.Keys {
			entries = append(entries, entry{
				id: pc.ID + "/" + k.Name, providerID: pc.ID, providerType: pc.Type,
				k: k, readOnly: false,
			})
		}
		if env := pc.AccountKeyEnv; env != "" && secrets[env] != "" {
			id := "account/" + pc.ID
			entries = append(entries, entry{
				id: id, providerID: pc.ID, providerType: pc.Type,
				k: config.ProviderKey{Name: id, KeyEnv: env}, readOnly: true,
			})
		}
	}

	next := make([]*Key, 0, len(entries))
	by := map[string]*Key{}
	accts := map[string]*Account{}
	now := time.Now()
	for _, pc := range cfg.ProviderList() {
		a := p.accts[pc.ID]
		if a == nil {
			a = &Account{Name: pc.ID, Provider: pc.ID}
		}
		accts[pc.ID] = a
	}

	for _, e := range entries {
		k := p.by[e.id]
		isNew := k == nil
		if isNew {
			k = &Key{Name: e.id, blocked: map[string]time.Time{}, blockN: map[string]int{}}
		}
		a := accts[e.providerID]
		if a == nil {
			a = &Account{Name: e.providerID, Provider: e.providerID}
			accts[e.providerID] = a
		}
		if isNew && st != nil {
			var free, rpm []int64
			var spend []store.TimedCost
			if t, err := st.FreeTimes(e.id, startOfUTCDay(now)); err == nil {
				free = t
			}
			if t, err := st.AllTimes(e.id, now.Add(-time.Minute)); err == nil {
				rpm = t
			}
			if sp, err := st.PlanSpend(e.id, now.Add(-30*24*time.Hour)); err == nil {
				spend = sp
			}
			a.mu.Lock()
			a.free = append(a.free, free...)
			a.rpm = append(a.rpm, rpm...)
			a.spend = append(a.spend, spend...)
			a.mu.Unlock()
		}
		k.mu.Lock()
		k.cfg = e.k
		k.providerID = e.providerID
		k.providerType = e.providerType
		k.secret = secrets[e.k.KeyEnv]
		k.acct = a
		k.label = e.k.Name
		k.readOnly = e.readOnly
		k.capable = e.k.Capability
		k.mu.Unlock()
		next = append(next, k)
		by[e.id] = k
	}
	p.keys, p.by, p.accts = next, by, accts
}

// ClientKeys returns all model keys (non-readOnly, no special capability) that
// client is allowed to use (either shared across all clients or explicitly scoped to client).
func (p *Pool) ClientKeys(client string) []*Key {
	p.mu.RLock()
	defer p.mu.RUnlock()
	var out []*Key
	for _, k := range p.keys {
		if k.ReadOnly() || k.Capability() != "" {
			continue
		}
		if client == "" || k.AllowsClient(client) {
			out = append(out, k)
		}
	}
	return out
}

// ClientCapabilityKeys returns the keys dedicated to capability that client may use.
func (p *Pool) ClientCapabilityKeys(client, capability string) []*Key {
	p.mu.RLock()
	defer p.mu.RUnlock()
	var out []*Key
	for _, k := range p.keys {
		if k.ReadOnly() || k.Capability() != capability {
			continue
		}
		if client == "" || k.AllowsClient(client) {
			out = append(out, k)
		}
	}
	return out
}

// ProviderKeys returns all non-readOnly keys belonging to providerID.
func (p *Pool) ProviderKeys(providerID string) []*Key {
	p.mu.RLock()
	defer p.mu.RUnlock()
	var out []*Key
	for _, k := range p.keys {
		if !k.ReadOnly() && k.Provider() == providerID {
			out = append(out, k)
		}
	}
	return out
}

// AnySecretFor returns the first non-empty secret of a model key for providerID.
// Used by catalog adapters (e.g. OpenAI, Anthropic, Gemini) whose /models endpoint needs auth.
func (p *Pool) AnySecretFor(providerID string) string {
	p.mu.RLock()
	defer p.mu.RUnlock()
	for _, k := range p.keys {
		if !k.ReadOnly() && k.Capability() == "" && k.Provider() == providerID {
			if s := k.Secret(); s != "" {
				return s
			}
		}
	}
	return ""
}

// AccountKeyFor returns the read-only account key secret for providerID, if configured.
func (p *Pool) AccountKeyFor(providerID string) string {
	p.mu.RLock()
	defer p.mu.RUnlock()
	for _, k := range p.keys {
		if k.ReadOnly() && k.Provider() == providerID {
			return k.Secret()
		}
	}
	return ""
}

// KeysFor returns the keys usable by client for model m's provider.
func (p *Pool) KeysFor(client string, m *catalog.Model) []*Key {
	var out []*Key
	for _, k := range p.ClientKeys(client) {
		if k.Provider() == m.ProviderID() {
			out = append(out, k)
		}
	}
	return out
}

// Keys returns all current keys.
func (p *Pool) Keys() []*Key {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return append([]*Key(nil), p.keys...)
}

// Get returns a key by unique name.
func (p *Pool) Get(name string) *Key {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.by[name]
}

// Account returns the account for providerID, or nil.
func (p *Pool) Account(providerID string) *Account {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.accts[providerID]
}

// Accounts returns the current accounts sorted by provider ID.
func (p *Pool) Accounts() []*Account {
	p.mu.RLock()
	defer p.mu.RUnlock()
	out := make([]*Account, 0, len(p.accts))
	for _, a := range p.accts {
		out = append(out, a)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// Next returns a monotonically increasing counter for round-robin rotation.
func (p *Pool) Next() uint64 { return p.rr.Add(1) }

// Provider returns the provider ID this key belongs to.
func (k *Key) Provider() string {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.providerID
}

// ProviderType returns the provider adapter type (openai, anthropic, kenari, ...).
func (k *Key) ProviderType() string {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.providerType
}

// AllowsClient reports whether clientName is allowed to use this key.
func (k *Key) AllowsClient(clientName string) bool {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.cfg.AllowsClient(clientName)
}

// Offers reports whether the key can be used for model m.
func (k *Key) Offers(m *catalog.Model) bool {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.secret != "" && k.providerID == m.ProviderID() && k.allowed(m.WireID())
}

// Secret returns the API key value.
func (k *Key) Secret() string {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.secret
}

// Label returns the key's short name inside its provider.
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

// ReadOnly reports whether the key is a read-only account polling key.
func (k *Key) ReadOnly() bool {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.readOnly
}

// Capability reports the special service this key is dedicated to ("" = model key).
func (k *Key) Capability() string {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.capable
}

// Account returns the key's provider account.
func (k *Key) Account() *Account {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.acct
}

func prune(ts []int64, cut int64) []int64 {
	i := 0
	for i < len(ts) && ts[i] < cut {
		i++
	}
	return ts[i:]
}

// AllowedModel reports whether the learned allow-list permits model id.
func (k *Key) AllowedModel(id string) bool {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.allowed(id)
}

func (k *Key) allowed(id string) bool {
	if k.learned != nil {
		_, ok := k.learned[id]
		return ok
	}
	return true
}

// Covered reports whether model m is billed to the account's plan right now.
func (k *Key) Covered(m *catalog.Model, snap *catalog.Snapshot, now time.Time) bool {
	a := k.Account()
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.covered(m, snap, now)
}

// FreeCache reports whether cache tokens of m are free on the account's plan.
func (k *Key) FreeCache(m *catalog.Model, snap *catalog.Snapshot, now time.Time) bool {
	a := k.Account()
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.covered(m, snap, now) {
		return false
	}
	pl := snap.Plan(a.Provider, a.planName(now))
	return pl != nil && (config.MatchAny(pl.FreeCache, m.ID) || config.MatchAny(pl.FreeCache, m.WireID()))
}

// Reason codes returned by Check.
const (
	OK            = ""
	Disabled      = "disabled"
	NoSecret      = "no secret"
	Cooldown      = "cooldown"
	BreakerOpen   = "breaker open"
	NotAllowed    = "model not allowed on key"
	WrongProvider = "key belongs to another provider"
	Blocked       = "model blocked (recent errors)"
	PlanLimit     = "plan limit reached"
	NoBalance     = "no balance"
	RPMLimit      = "rpm limit"
	DailyLimit    = "daily free quota used"
)

// Check reports why the key cannot take a request for m right now.
func (k *Key) Check(m *catalog.Model, snap *catalog.Snapshot, now time.Time) string {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.local {
		return OK
	}
	if r := k.check(m, now); r != OK {
		return r
	}
	a := k.acct
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.check(m, snap, now)
}

// State reports whether the key itself is usable at all.
func (k *Key) State(now time.Time) string {
	k.mu.Lock()
	defer k.mu.Unlock()
	switch {
	case k.secret == "":
		return NoSecret
	case now.Before(k.cooldown):
		return Cooldown
	case now.Before(k.breaker):
		return BreakerOpen
	}
	a := k.acct
	a.mu.Lock()
	defer a.mu.Unlock()
	if now.Before(a.cooldown) {
		return Cooldown
	}
	return OK
}

func (k *Key) check(m *catalog.Model, now time.Time) string {
	switch {
	case k.secret == "":
		return NoSecret
	case now.Before(k.cooldown):
		return Cooldown
	case now.Before(k.breaker):
		return BreakerOpen
	}
	if m == nil {
		return OK
	}
	if k.providerID != m.ProviderID() {
		return WrongProvider
	}
	if !k.allowed(m.WireID()) {
		return NotAllowed
	}
	if until, ok := k.blocked[m.ID]; ok && now.Before(until) {
		return Blocked
	}
	return OK
}

// Reserve checks and, if usable, counts the request against account limits.
func (k *Key) Reserve(m *catalog.Model, snap *catalog.Snapshot, now time.Time) string {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.local {
		return OK
	}
	if r := k.check(m, now); r != OK {
		return r
	}
	a := k.acct
	a.mu.Lock()
	defer a.mu.Unlock()
	if r := a.check(m, snap, now); r != OK {
		return r
	}
	a.reserve(m, now)
	return OK
}

// RecordSpend adds plan-billed catalog cost (in USD) to the account's estimate.
func (k *Key) RecordSpend(ts time.Time, costUSD float64) {
	a := k.Account()
	a.mu.Lock()
	defer a.mu.Unlock()
	a.spend = append(a.spend, store.TimedCost{TS: ts.UnixMilli(), Cost: costUSD})
	cut := ts.Add(-31 * 24 * time.Hour).UnixMilli()
	i := 0
	for i < len(a.spend) && a.spend[i].TS < cut {
		i++
	}
	a.spend = a.spend[i:]
}

// SetAllowed replaces the learned allow-list (nil = unrestricted).
func (k *Key) SetAllowed(models []string) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.probed = true
	if models == nil {
		k.learned = nil
		return
	}
	k.learned = make(map[string]struct{}, len(models))
	for _, m := range models {
		k.learned[m] = struct{}{}
	}
}

// Probed reports whether the key's model access has been determined.
func (k *Key) Probed() bool {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.probed
}

// Success clears failure state for the key and (key, model).
func (k *Key) Success(model string, now time.Time) {
	k.mu.Lock()
	k.fails = 0
	k.lastOK = now
	k.lastErr = ""
	delete(k.blockN, model)
	delete(k.blocked, model)
	a := k.acct
	k.mu.Unlock()
	a.mu.Lock()
	a.blockN = 0
	a.mu.Unlock()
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
	case provider.ErrPlanLimit:
		a.mu.Lock()
		a.planBlocked = now.Add(5 * time.Minute)
		a.mu.Unlock()
		return Verdict{true, "plan limit reached", 0}
	case provider.ErrFreeQuotaDaily:
		a.mu.Lock()
		a.freeDailyUntil = startOfUTCDay(now).Add(24 * time.Hour)
		a.mu.Unlock()
		return Verdict{true, "free daily quota used (resets 00:00 UTC)", 0}
	case provider.ErrFreeQuotaRPM:
		d := retryAfter
		if d <= 0 {
			d = 60 * time.Second
		}
		a.mu.Lock()
		a.freeRPMUntil = now.Add(d)
		a.mu.Unlock()
		return Verdict{true, "free quota per minute", d}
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
		if len(act.AllowedModels) > 0 {
			k.learned = make(map[string]struct{}, len(act.AllowedModels))
			for _, id := range act.AllowedModels {
				k.learned[id] = struct{}{}
			}
			return Verdict{true, "model not allowed for key (learned allow list)", 0}
		}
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
	if len(s) > 200 {
		s = s[:200]
	}
	return s
}

// Status is the dashboard view of a key.
type Status struct {
	Name         string    `json:"name"`
	Label        string    `json:"label"`
	Provider     string    `json:"provider"`
	Clients      []string  `json:"clients,omitempty"`
	Capability   string    `json:"capability,omitempty"`
	Account      string    `json:"account"`
	Tier         string    `json:"tier"`
	HasSecret    bool      `json:"has_secret"`
	CooldownEnd  time.Time `json:"cooldown_until"`
	BreakerEnd   time.Time `json:"breaker_until"`
	Blocked      []string  `json:"blocked_models"`
	Learned      []string  `json:"learned_allow"`
	LastError    string    `json:"last_error"`
	LastOK       time.Time `json:"last_ok"`
	Unrestricted bool      `json:"unrestricted"`
}

// Status snapshots the key for display.
func (k *Key) Status(now time.Time) Status {
	k.mu.Lock()
	a := k.acct
	st := Status{
		Name: k.Name, Label: k.label, Provider: k.providerID,
		Clients: append([]string(nil), k.cfg.Clients...), Capability: k.capable,
		Account: a.Name, Tier: a.tier(now), HasSecret: k.secret != "",
		CooldownEnd: k.cooldown, BreakerEnd: k.breaker, LastError: k.lastErr, LastOK: k.lastOK,
	}
	for m, until := range k.blocked {
		if now.Before(until) {
			st.Blocked = append(st.Blocked, m)
		}
	}
	for m := range k.learned {
		st.Learned = append(st.Learned, m)
	}
	name := k.Name
	k.mu.Unlock()
	st.Unrestricted = a.QuotaKey() == name
	sort.Strings(st.Blocked)
	sort.Strings(st.Learned)
	return st
}

// ResetState clears cooldowns, breakers and blocks of the key and its account.
func (k *Key) ResetState() {
	k.mu.Lock()
	k.cooldown, k.breaker = time.Time{}, time.Time{}
	k.blocked, k.blockN, k.learned, k.fails, k.probed = map[string]time.Time{}, map[string]int{}, nil, 0, false
	a := k.acct
	k.mu.Unlock()
	a.reset()
}
