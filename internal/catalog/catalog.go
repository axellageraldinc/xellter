// Package catalog mirrors provider model catalogs (models, live USD prices,
// promos, optional subscription plans and tier limits) into an immutable
// in-memory snapshot.
package catalog

import (
	"context"
	"encoding/json"
	"sort"
	"strings"
	"sync/atomic"
	"time"
)

// DefaultUSDIDR is the fallback IDR-per-USD rate used when a provider does not
// publish a live exchange rate.
const DefaultUSDIDR = 17500.0

// Promo is a time-limited discount; prices on Model already include it.
type Promo struct {
	PercentOff float64   `json:"percent_off"`
	StartsAt   time.Time `json:"starts_at"`
	EndsAt     time.Time `json:"ends_at"`
}

// Upcoming is a scheduled price change, in USD per 1M tokens.
type Upcoming struct {
	EffectiveAt time.Time `json:"effective_at"`
	InUSD       float64   `json:"in_usd"`
	OutUSD      float64   `json:"out_usd"`
}

// Line is a per-unit price (image, second, 1k chars, song, request) in USD.
type Line struct {
	Unit    string  `json:"unit"`
	Variant string  `json:"variant"`
	USD     float64 `json:"usd"`
}

// Model is one catalog entry with all prices normalized to canonical USD.
type Model struct {
	ID        string   `json:"id"`
	Owner     string   `json:"owner"`
	Endpoint  string   `json:"endpoint"` // chat | images | videos | audio_speech | audio_transcription | music | systemone | embeddings | rerank | other
	Endpoints []string `json:"endpoints"`
	Context   int      `json:"context"`
	Free      bool     `json:"free"`
	ToolCall  bool     `json:"tool_call"`
	Reasoning bool     `json:"reasoning"`
	// EffortLevels are the reasoning efforts the provider publishes for this model.
	// Empty says nothing about the model (ADR 0026).
	EffortLevels []string `json:"effort_levels,omitempty"`
	// EffortToggle says the model has a reasoning switch that can be turned off.
	EffortToggle bool `json:"effort_toggle,omitempty"`
	Vision       bool `json:"vision"`
	// Protocols are the wire protocols this model natively accepts (e.g.
	// openai_chat, anthropic_messages, openai_responses, gemini_generate, ...).
	Protocols     []string   `json:"protocols,omitempty"`
	InUSD         float64    `json:"in_usd"` // USD per 1M tokens
	OutUSD        float64    `json:"out_usd"`
	CachedUSD     float64    `json:"cached_usd"`      // cache read USD per 1M tokens
	CacheWriteUSD float64    `json:"cache_write_usd"` // 0 = not published
	Lines         []Line     `json:"lines,omitempty"`
	Promo         *Promo     `json:"promo,omitempty"`
	Upcoming      *Upcoming  `json:"upcoming,omitempty"`
	SunsetAt      *time.Time `json:"sunset_at,omitempty"`
	Subscriber    bool       `json:"subscriber_only,omitempty"`
	FreeSibling   string     `json:"-"` // id of the paid twin of a ":free" model
	// BaseURL is set on a model served from this machine (ADR 0033): requests go
	// there with no provider key. UpstreamModel is the name the upstream knows.
	BaseURL       string `json:"base_url,omitempty"`
	UpstreamModel string `json:"upstream_model,omitempty"`
	// Provider is the upstream provider ID this model belongs to.
	Provider string `json:"provider,omitempty"`
}

// ProviderID is the provider the model belongs to.
func (m *Model) ProviderID() string {
	if m == nil {
		return ""
	}
	return m.Provider
}

// WireID is the model name the upstream knows. A model of a provider is listed as
// "<provider>/<id>" here (unless BareIDs was set) and sent as "<id>"; a local
// model is sent under the name its server knows.
func (m *Model) WireID() string {
	if m.UpstreamModel != "" {
		return m.UpstreamModel
	}
	return m.ID
}

// IsLocal reports whether the model runs on this machine instead of a remote provider.
func (m *Model) IsLocal() bool { return m != nil && m.BaseURL != "" }

// Local describes a model served from this machine.
type Local struct {
	ID, Category, BaseURL, Model string
}

// WithLocal returns a source that adds local models to what src fetches.
func WithLocal(src Source, locals func() []Local) Source { return localSource{src, locals} }

type localSource struct {
	Source
	locals func() []Local
}

func (l localSource) Fetch(ctx context.Context) (*Snapshot, error) {
	s, err := l.Source.Fetch(ctx)
	if err != nil {
		// Even if all remote providers failed, serve local models if configured.
		lms := l.locals()
		if len(lms) == 0 {
			return nil, err
		}
		s = &Snapshot{Models: map[string]*Model{}, Plans: map[string][]Plan{}, Tiers: map[string]FreeTier{}, USDIDR: DefaultUSDIDR, Fetched: time.Now(), Degraded: true}
	}
	if s.Models == nil {
		s.Models = map[string]*Model{}
	}
	for _, lm := range l.locals() {
		if _, taken := s.Models[lm.ID]; taken {
			continue
		}
		up := lm.Model
		if up == "" {
			up = lm.ID
		}
		s.Models[lm.ID] = &Model{
			ID: lm.ID, Owner: "local", Endpoint: lm.Category, Endpoints: []string{lm.Category},
			Protocols: []string{lm.Category}, Free: true,
			BaseURL: strings.TrimRight(lm.BaseURL, "/"), UpstreamModel: up,
		}
	}
	return s, nil
}

// Plan is a provider subscription plan (e.g. kenari plans) with budgets in USD.
type Plan struct {
	Name          string   `json:"name"`
	PriceUSD      float64  `json:"price_usd"`
	Budget5hUSD   float64  `json:"budget_5h_usd"` // 0 = no ceiling
	BudgetWeekUSD float64  `json:"budget_week_usd"`
	BudgetMonUSD  float64  `json:"budget_month_usd"`
	Scope         []string `json:"scope_models"`
	FreeCache     []string `json:"free_cache_models"`
}

// TierLimit is a free-tier style rate limit.
type TierLimit struct {
	RPM   int `json:"rpm"`
	Daily int `json:"daily"` // 0 = unlimited
}

// FreeTier maps tier name to limits for providers that enforce tiered free quotas.
type FreeTier struct {
	Free      TierLimit `json:"free"`
	Topup     TierLimit `json:"topup"`
	Plan      TierLimit `json:"plan"`
	ThreshUSD float64   `json:"threshold_usd"`
}

// Snapshot is one immutable view of the merged catalog across all providers.
type Snapshot struct {
	Models   map[string]*Model   `json:"models"`
	Plans    map[string][]Plan   `json:"plans,omitempty"` // provider ID -> plans
	Tiers    map[string]FreeTier `json:"tiers,omitempty"` // provider ID -> free tier
	USDIDR   float64             `json:"usd_idr,omitempty"`
	Fetched  time.Time           `json:"fetched"`
	Degraded bool                `json:"-"`
}

// Plan returns the named plan (case-insensitive) for a provider.
func (s *Snapshot) Plan(providerID, name string) *Plan {
	if s == nil {
		return nil
	}
	for i := range s.Plans[providerID] {
		if strings.EqualFold(s.Plans[providerID][i].Name, name) {
			return &s.Plans[providerID][i]
		}
	}
	return nil
}

// HasTier reports whether providerID publishes tiered free-quota limits.
func (s *Snapshot) HasTier(providerID string) (FreeTier, bool) {
	if s == nil || s.Tiers == nil {
		return FreeTier{}, false
	}
	t, ok := s.Tiers[providerID]
	return t, ok
}

// IDs returns sorted model ids.
func (s *Snapshot) IDs() []string {
	if s == nil {
		return nil
	}
	ids := make([]string, 0, len(s.Models))
	for id := range s.Models {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids
}

// Source fetches a catalog snapshot; it is an interface so tests and adapters can implement it.
type Source interface {
	Fetch(ctx context.Context) (*Snapshot, error)
}

// Catalog holds the current snapshot and refreshes it in the background.
type Catalog struct {
	cur   atomic.Pointer[Snapshot]
	src   Source
	cache KV
	onNew func(*Snapshot)
}

// KV is where the catalog keeps its last good snapshot (the store).
type KV interface {
	KVGet(k string) string
	KVSet(k, v string)
}

const cacheKey = "catalog.snapshot.v2"

// New creates a catalog; cache (optional) persists the last good snapshot.
func New(src Source, cache KV) *Catalog {
	c := &Catalog{src: src, cache: cache}
	if cache != nil {
		if b := cache.KVGet(cacheKey); b != "" {
			var s Snapshot
			if json.Unmarshal([]byte(b), &s) == nil && len(s.Models) > 0 {
				s.Degraded = true
				c.cur.Store(&s)
			}
		}
	}
	return c
}

// Snapshot returns the current snapshot (never nil after a successful start).
func (c *Catalog) Snapshot() *Snapshot { return c.cur.Load() }

// OnUpdate registers a callback run after each successful refresh.
func (c *Catalog) OnUpdate(f func(*Snapshot)) { c.onNew = f }

// Refresh fetches once and swaps the snapshot.
func (c *Catalog) Refresh(ctx context.Context) error {
	s, err := c.src.Fetch(ctx)
	if err != nil {
		if old := c.cur.Load(); old != nil {
			cp := *old
			cp.Degraded = true
			c.cur.Store(&cp)
		}
		return err
	}
	c.cur.Store(s)
	if c.cache != nil {
		if b, err := json.Marshal(s); err == nil {
			c.cache.KVSet(cacheKey, string(b))
		}
	}
	if c.onNew != nil {
		c.onNew(s)
	}
	return nil
}

// Run refreshes immediately and then every interval until ctx ends.
func (c *Catalog) Run(ctx context.Context, interval func() time.Duration, logf func(string, ...any)) {
	for {
		if err := c.Refresh(ctx); err != nil {
			logf("catalog refresh failed: %v", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(interval()):
		}
	}
}

// Effective returns the USD price per 1M tokens the model will have at time t,
// honouring promo expiry and scheduled changes.
func (m *Model) Effective(t time.Time, lookahead time.Duration) (in, out, cached float64) {
	in, out, cached = m.InUSD, m.OutUSD, m.CachedUSD
	if m.Promo != nil && !m.Promo.EndsAt.IsZero() && t.After(m.Promo.EndsAt) && m.Promo.PercentOff > 0 && m.Promo.PercentOff < 100 {
		f := 100 / (100 - m.Promo.PercentOff)
		in, out, cached = in*f, out*f, cached*f
	}
	if u := m.Upcoming; u != nil && !u.EffectiveAt.After(t.Add(lookahead)) {
		in, out = u.InUSD, u.OutUSD
		if m.InUSD > 0 {
			cached = cached * (u.InUSD / m.InUSD)
		}
	}
	return
}

// PromoActive reports a running promo with at least minRemaining left.
func (m *Model) PromoActive(t time.Time, minRemaining time.Duration) bool {
	p := m.Promo
	return p != nil && p.PercentOff > 0 && !t.Before(p.StartsAt) && p.EndsAt.Sub(t) >= minRemaining
}

// Undiscounted returns the USD token prices without a running promo.
func (m *Model) Undiscounted() (in, out float64) {
	in, out = m.InUSD, m.OutUSD
	if p := m.Promo; p != nil && p.PercentOff > 0 && p.PercentOff < 100 {
		f := 100 / (100 - p.PercentOff)
		in, out = in*f, out*f
	}
	return
}
