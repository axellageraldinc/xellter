// Package config loads, validates and persists the xellter configuration.
//
// The configuration is one YAML file. Secrets (upstream API keys) are never
// part of it: provider keys reference an environment variable name instead, and
// the admin panel stores values in a separate 0600 secrets file.
//
// Providers own upstream API keys (shared across all clients by default, or
// optionally scoped to specific clients). Clients own a purpose and any number
// of presets. All internal monetary limits and prices are in canonical USD.
package config

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// DefaultUSDIDR is the fallback IDR-per-USD rate used for migrating legacy IDR
// configs and displaying IDR when no live rate has been fetched yet.
const DefaultUSDIDR = 17500.0

// Config is the whole runtime configuration. JSON tags mirror YAML tags so the
// admin panel can round-trip it.
type Config struct {
	Server Server `yaml:"server" json:"server"`
	// LegacyKenari is accepted only when reading older xellter.yaml files and is
	// automatically migrated into Providers on Parse. It is never written back.
	LegacyKenari *LegacyKenari `yaml:"kenari,omitempty" json:"-"`
	// Providers are the configured upstream providers (each with its own id,
	// type, connection settings, and upstream API keys).
	Providers   []Provider   `yaml:"providers,omitempty" json:"providers,omitempty"`
	Routing     Routing      `yaml:"routing" json:"routing"`
	Alerts      Alerts       `yaml:"alerts" json:"alerts"`
	Usage       Usage        `yaml:"usage" json:"usage"`
	Clients     []Client     `yaml:"clients,omitempty" json:"clients"` // kept in SQLite when a store exists (ADR 0037)
	LocalModels []LocalModel `yaml:"local_models,omitempty" json:"local_models,omitempty"`
}

// LegacyKenari decodes the old top-level `kenari:` YAML section for seamless
// one-time migration into `providers:`.
type LegacyKenari struct {
	BaseURL         string  `yaml:"base_url"`
	SyncMinutes     int     `yaml:"sync_minutes"`
	UserAgent       string  `yaml:"user_agent"`
	FirstByteSecs   int     `yaml:"first_byte_timeout_s"`
	MusicTimeoutSec int     `yaml:"music_timeout_s"`
	AccountKeyEnv   string  `yaml:"account_key_env"`
	Currency        string  `yaml:"currency,omitempty"`
	IDRPerUnit      float64 `yaml:"idr_per_unit,omitempty"`
}

// LocalModel is a model that runs on this machine behind an OpenAI-compatible
// HTTP server. It has no key and no price: it is free, and it joins the pool of
// every preset of its category automatically (ADR 0033).
type LocalModel struct {
	ID       string `yaml:"id" json:"id"`                           // the name a preset lists and the panel shows
	Category string `yaml:"category" json:"category"`               // audio_transcription or audio_speech
	BaseURL  string `yaml:"base_url" json:"base_url"`               // server root, e.g. http://127.0.0.1:8490
	Model    string `yaml:"model,omitempty" json:"model,omitempty"` // name the server knows; defaults to ID
}

// LocalCategories are the categories a local model can serve.
var LocalCategories = []string{"audio_transcription", "audio_speech"}

// Server holds listener, storage and display settings.
type Server struct {
	Listen          string   `yaml:"listen" json:"listen"`
	DataDir         string   `yaml:"data_dir" json:"data_dir"`
	SecretsFile     string   `yaml:"secrets_file" json:"secrets_file"`
	AdminHosts      []string `yaml:"admin_hosts" json:"admin_hosts"` // Host header values allowed to reach the panel
	MaxBodyMB       int      `yaml:"max_body_mb" json:"max_body_mb"`
	LogRetention    int      `yaml:"log_retention_days" json:"log_retention_days"`
	TrustedProxy    bool     `yaml:"trusted_proxy" json:"trusted_proxy"`                           // honour X-Forwarded-Proto/For
	SessionDays     int      `yaml:"session_days" json:"session_days"`                             // a panel login lasts this long after its last use
	SessionMaxDays  int      `yaml:"session_max_days" json:"session_max_days"`                     // ...but never longer than this after sign-in
	AuthRecord      string   `yaml:"auth_record" json:"auth_record"`                               // path to the admin login record
	DisplayCurrency string   `yaml:"display_currency,omitempty" json:"display_currency,omitempty"` // "USD" (default) or "IDR"
	USDIDR          float64  `yaml:"usd_idr,omitempty" json:"usd_idr,omitempty"`                   // fallback IDR per 1 USD (default 17500)
}

// ProviderTypes are the wire-protocol adapters xellter supports.
var ProviderTypes = []string{"openai", "openrouter", "anthropic", "gemini", "typesafe", "kenari"}

// DefaultBaseURL returns the standard base URL for a provider type.
func DefaultBaseURL(typ string) string {
	switch strings.ToLower(strings.TrimSpace(typ)) {
	case "openai":
		return "https://api.openai.com"
	case "openrouter":
		return "https://openrouter.ai/api"
	case "anthropic":
		return "https://api.anthropic.com"
	case "gemini":
		return "https://generativelanguage.googleapis.com"
	case "typesafe":
		return "https://api.typesafe.ai"
	case "kenari":
		return "https://kenari.id"
	default:
		return "https://api.openai.com"
	}
}

// ProviderKey is one upstream API key owned by a Provider.
// Every provider key is shared across all clients.
type ProviderKey struct {
	Name       string `yaml:"name" json:"name"`
	KeyEnv     string `yaml:"key_env" json:"key_env"`
	Capability string `yaml:"capability,omitempty" json:"capability,omitempty"` // "" (model key) | search
}

// AllowsClient reports whether k may be used on behalf of clientName.
// Provider keys are always shared across all clients.
func (k ProviderKey) AllowsClient(_ string) bool { return true }

// Provider is one configured upstream provider.
type Provider struct {
	ID              string `yaml:"id" json:"id"`
	Type            string `yaml:"type" json:"type"` // openai | openrouter | anthropic | gemini | typesafe | kenari
	BaseURL         string `yaml:"base_url,omitempty" json:"base_url,omitempty"`
	SyncMinutes     int    `yaml:"sync_minutes,omitempty" json:"sync_minutes,omitempty"`
	UserAgent       string `yaml:"user_agent,omitempty" json:"user_agent,omitempty"`
	FirstByteSecs   int    `yaml:"first_byte_timeout_s,omitempty" json:"first_byte_timeout_s,omitempty"`
	MusicTimeoutSec int    `yaml:"music_timeout_s,omitempty" json:"music_timeout_s,omitempty"`
	// AccountKeyEnv names an optional read-only account key for providers that
	// expose account quota/balance endpoints (e.g. kenari, openrouter).
	AccountKeyEnv string `yaml:"account_key_env,omitempty" json:"account_key_env,omitempty"`
	// Currency overrides the provider's native pricing currency ("" = adapter default).
	Currency string `yaml:"currency,omitempty" json:"currency,omitempty"`
	// USDPerUnit optionally overrides the USD conversion rate for 1 unit of Currency.
	USDPerUnit float64 `yaml:"usd_per_unit,omitempty" json:"usd_per_unit,omitempty"`
	// BareIDs keeps this provider's model IDs unqualified (used when migrating a
	// legacy top-level kenari: config so existing preset pools keep resolving).
	BareIDs bool          `yaml:"bare_ids,omitempty" json:"bare_ids,omitempty"`
	Keys    []ProviderKey `yaml:"keys,omitempty" json:"keys,omitempty"`
}

// Provider returns the configured provider with the given id.
func (c *Config) Provider(id string) (Provider, bool) {
	for _, p := range c.Providers {
		if p.ID == id {
			return p, true
		}
	}
	return Provider{}, false
}

// ProviderList returns a copy of all configured providers.
func (c *Config) ProviderList() []Provider {
	out := make([]Provider, len(c.Providers))
	copy(out, c.Providers)
	return out
}

// Alerts tell the owner about a client whose spending jumped (ADR 0041). Nothing is blocked.
type Alerts struct {
	// SpikeFactor: a client alerts when its last hour cost this many times its usual hour. 0 switches it off.
	SpikeFactor float64 `yaml:"spend_spike_factor" json:"spend_spike_factor"`
	// SpikeMinUSD is the least an hour must cost, in USD at list price, to alert at all.
	SpikeMinUSD float64 `yaml:"spend_spike_min_usd" json:"spend_spike_min_usd"`
	// LegacySpikeMinIDR migrates old configs on load and is never written back.
	LegacySpikeMinIDR float64 `yaml:"spend_spike_min_idr,omitempty" json:"-"`
	// WebhookURL receives a JSON POST for each new alert. Empty: the panel shows it and nothing is sent.
	WebhookURL string `yaml:"webhook_url,omitempty" json:"webhook_url,omitempty"`
}

// Usage holds what the Usage page compares real spending with.
type Usage struct {
	CompareModels []string `yaml:"compare_models" json:"compare_models"`
}

// DefaultCompareModels are generic baseline models used when none are configured.
var DefaultCompareModels = []string{"gpt-4o", "claude-sonnet-4-5", "deepseek-chat"}

// Routing is the small set of routing/health knobs.
type Routing struct {
	RankRefreshMinutes int `yaml:"rank_refresh_minutes" json:"rank_refresh_minutes"` // 0 = never refresh on a timer
	TopModels          int `yaml:"top_models" json:"top_models"`                     // how many models a preset routes against
	EvictErrors        int `yaml:"evict_errors" json:"evict_errors"`                 // errors that take a model out of a preset
	EvictWindowMin     int `yaml:"evict_window_minutes" json:"evict_window_minutes"`
	EvictCooldownMin   int `yaml:"evict_cooldown_minutes" json:"evict_cooldown_minutes"`
	AvoidSunsetDays    int `yaml:"avoid_sunset_days" json:"avoid_sunset_days"`

	FirstTokenSecs   int `yaml:"first_token_timeout_s" json:"first_token_timeout_s"` // 0 = default, -1 = off
	SlowTTFTSecs     int `yaml:"slow_first_token_s" json:"slow_first_token_s"`
	FailPercent      int `yaml:"fail_percent" json:"fail_percent"`
	HealthMinReqs    int `yaml:"health_min_requests" json:"health_min_requests"`
	HealthWindowMin  int `yaml:"health_window_minutes" json:"health_window_minutes"`
	QuarantineMin    int `yaml:"quarantine_minutes" json:"quarantine_minutes"`
	RepinFirstTokenS int `yaml:"repin_first_token_s" json:"repin_first_token_s"`

	Retries int `yaml:"retries" json:"retries"`
}

// Upstream is the legacy per-client key shape, kept only to auto-migrate older
// configs and SQLite client records into Provider.Keys.
type Upstream struct {
	Name       string `yaml:"name" json:"name"`
	KeyEnv     string `yaml:"key_env" json:"key_env"`
	Capability string `yaml:"capability,omitempty" json:"capability,omitempty"`
	Provider   string `yaml:"provider,omitempty" json:"provider,omitempty"`
}

// Client is an app that calls xellter (a chat app, an editor, ...). It has one
// xellter API key (stored only as a hash), one purpose that decides how its text
// model names are scored, and any number of model names (ADR 0045).
// Upstream API keys live under Providers and are shared by all clients.
type Client struct {
	Name    string `yaml:"name" json:"name"`
	Enabled bool   `yaml:"enabled" json:"enabled"`
	Purpose string `yaml:"purpose" json:"purpose"` // general | coding | agentic | vision | bulk
	KeyHash string `yaml:"key_hash" json:"key_hash"`
	KeyHint string `yaml:"key_hint" json:"key_hint"`
	// LegacyKeys decodes old client-owned keys for automatic migration into Provider.Keys.
	LegacyKeys []Upstream `yaml:"keys,omitempty" json:"keys,omitempty"`
	// Names maps each virtual model name the client asks for to its pool and routing preset.
	Names map[string]ModelName `yaml:"names" json:"names"`
	// LegacyPresets decodes old "presets:" maps and migrates them into Names on load.
	LegacyPresets map[string]ModelName `yaml:"presets,omitempty" json:"presets,omitempty"`
	Note          string               `yaml:"note" json:"note"`
}

// ModelName is a virtual model exposed to a client: a chosen pool of real
// catalog models plus the routing preset that orders them.
type ModelName struct {
	Category string `yaml:"category" json:"category"` // chat | images | videos | audio_speech | audio_transcription | music | systemone | embeddings | rerank
	Preset   string `yaml:"preset" json:"preset"`     // cheapest | balanced | best_quality | fastest
	// LegacyOptimization migrates old "optimization:" fields into Preset on load.
	LegacyOptimization string   `yaml:"optimization,omitempty" json:"optimization,omitempty"`
	Models             []string `yaml:"models" json:"models"`
	Excluded           []string `yaml:"excluded,omitempty" json:"excluded,omitempty"`
	Sticky             *bool    `yaml:"sticky,omitempty" json:"sticky,omitempty"`
	AutoAdd            *bool    `yaml:"auto_add,omitempty" json:"auto_add,omitempty"`
	// DailyCapUSD is the most this model name may spend in one day, in USD (ADR 0043). 0 = no limit.
	DailyCapUSD float64 `yaml:"daily_cap_usd,omitempty" json:"daily_cap_usd,omitempty"`
	// LegacyDailyCapIDR migrates old configs on load and is never written back.
	LegacyDailyCapIDR float64 `yaml:"daily_cap_idr,omitempty" json:"daily_cap_idr,omitempty"`
}

// IsSticky reports whether this model name keeps one upstream model for the whole session (ADR 0025).
func (p ModelName) IsSticky() bool { return p.Sticky == nil || *p.Sticky }

// IsAutoAdd reports whether free and discounted models join the pool automatically (ADR 0049).
func (p ModelName) IsAutoAdd() bool { return p.AutoAdd == nil || *p.AutoAdd }

// VoiceName is the chat model name an app asks for on a spoken turn (ADR 0038).
const VoiceName = "voice-conversation"

// Categories are the endpoint kinds a model name can serve, in display order.
var Categories = []string{"chat", "images", "videos", "audio_speech", "audio_transcription", "music", "systemone", "embeddings", "rerank"}

// KeyCapabilities are optional non-model capabilities a provider key may be dedicated to.
var KeyCapabilities = []string{"search"}

// DefaultNameForCategory suggests a default model name for a category.
func DefaultNameForCategory(category string) string {
	return map[string]string{
		"chat": "text", "images": "image", "videos": "video", "audio_speech": "tts",
		"audio_transcription": "stt", "music": "music", "systemone": "systemone",
		"embeddings": "embedding", "rerank": "rerank",
	}[category]
}

// CategoryOfDefaultName maps the built-in category names back to their category.
func CategoryOfDefaultName(name string) string {
	for _, c := range Categories {
		if DefaultNameForCategory(c) == name {
			return c
		}
	}
	return ""
}

// Purposes are the client purposes that change how a text model name is scored.
var Purposes = []string{"general", "coding", "agentic", "vision", "bulk"}

// Presets are the routing preset rules (Cheapest, Balanced, Best Quality, Fastest).
var Presets = []string{"cheapest", "balanced", "best_quality", "fastest"}

// Default returns the built-in configuration (no providers, no clients).
func Default() *Config {
	return &Config{
		Server: Server{
			Listen: "127.0.0.1:8480", DataDir: "data", MaxBodyMB: 64, LogRetention: 30,
			TrustedProxy: true, SessionDays: 7, SessionMaxDays: 30,
			AdminHosts:      []string{"localhost", "127.0.0.1"},
			DisplayCurrency: "USD",
			USDIDR:          DefaultUSDIDR,
		},
		Alerts: Alerts{SpikeFactor: 4, SpikeMinUSD: 3.0},
		Usage:  Usage{CompareModels: append([]string(nil), DefaultCompareModels...)},
		Routing: Routing{
			RankRefreshMinutes: 5, TopModels: 10, EvictErrors: 3, EvictWindowMin: 60,
			EvictCooldownMin: 720, AvoidSunsetDays: 3,
			FirstTokenSecs: 15, SlowTTFTSecs: 10, FailPercent: 40, HealthMinReqs: 6, HealthWindowMin: 60, QuarantineMin: 30, RepinFirstTokenS: 15,
		},
	}
}

// DefaultModelName is the initial configuration for a new model name of a category.
func DefaultModelName(category string) ModelName {
	return ModelName{Category: category, Preset: "balanced", Models: []string{}}
}

// Parse decodes YAML on top of defaults and validates the result.
func Parse(data []byte) (*Config, error) {
	if err := checkRetired(data); err != nil {
		return nil, err
	}
	c := Default()
	if err := yaml.Unmarshal(data, c); err != nil {
		return nil, fmt.Errorf("parse yaml: %w", err)
	}
	c.fillDefaults()
	if err := c.Validate(); err != nil {
		return nil, err
	}
	return c, nil
}

// Normalize fills defaults, migrates legacy fields, and validates c.
func Normalize(c *Config) error {
	c.fillDefaults()
	return c.Validate()
}

func checkRetired(data []byte) error {
	var probe struct {
		Rules      any `yaml:"rules"`
		Resilience any `yaml:"resilience"`
		RTK        any `yaml:"rtk"`
		Benchmarks any `yaml:"benchmarks"`
		Routing    struct {
			StickySession *bool `yaml:"sticky_session"`
		} `yaml:"routing"`
		Server struct {
			SessionHours any `yaml:"session_hours"`
		} `yaml:"server"`
		Clients []struct {
			Presets map[string]map[string]any `yaml:"presets"`
		} `yaml:"clients"`
	}
	if err := yaml.Unmarshal(data, &probe); err != nil {
		return nil
	}
	for key, val := range map[string]any{
		"rules": probe.Rules, "resilience": probe.Resilience, "rtk": probe.RTK, "benchmarks": probe.Benchmarks,
	} {
		if val != nil {
			return fmt.Errorf("%s: retired by the rewrite (ADR 0017); routing rules are constants and RTK is always on, see docs/rewrite-plan.md", key)
		}
	}
	if probe.Server.SessionHours != nil {
		return fmt.Errorf("server.session_hours: retired (ADR 0044); a login now slides, set server.session_days (default 7) and server.session_max_days (default 30)")
	}
	if probe.Routing.StickySession != nil {
		return fmt.Errorf("routing.sticky_session: retired (ADR 0025); stickiness is a per-preset toggle now, set `sticky: false` on the preset")
	}
	for _, cl := range probe.Clients {
		for name, p := range cl.Presets {
			for _, retired := range []string{"weights", "require", "min_quality", "max_candidates", "strategy", "rr_band", "mode", "cost_profile", "description"} {
				if _, ok := p[retired]; ok {
					return fmt.Errorf("presets.%s.%s: retired by the rewrite (ADR 0017); a model name is a category, a preset and a model list", name, retired)
				}
			}
		}
	}
	return nil
}

func (c *Config) fillDefaults() {
	d := Default()
	if c.Server.Listen == "" {
		c.Server.Listen = d.Server.Listen
	}
	if c.Server.DataDir == "" {
		c.Server.DataDir = d.Server.DataDir
	}
	if c.Server.MaxBodyMB <= 0 {
		c.Server.MaxBodyMB = d.Server.MaxBodyMB
	}
	if c.Server.LogRetention <= 0 {
		c.Server.LogRetention = d.Server.LogRetention
	}
	if c.Server.SessionDays <= 0 {
		c.Server.SessionDays = d.Server.SessionDays
	}
	if c.Server.SessionMaxDays <= 0 {
		c.Server.SessionMaxDays = d.Server.SessionMaxDays
	}
	if c.Server.SessionMaxDays < c.Server.SessionDays {
		c.Server.SessionMaxDays = c.Server.SessionDays
	}
	c.Server.DisplayCurrency = strings.ToUpper(strings.TrimSpace(c.Server.DisplayCurrency))
	if c.Server.DisplayCurrency == "" {
		c.Server.DisplayCurrency = "USD"
	}
	if c.Server.USDIDR <= 0 {
		c.Server.USDIDR = DefaultUSDIDR
	}

	// Auto-migrate legacy top-level `kenari:` block into Providers.
	if c.LegacyKenari != nil {
		hasKenari := false
		for _, p := range c.Providers {
			if p.ID == "kenari" {
				hasKenari = true
				break
			}
		}
		if !hasKenari {
			lk := c.LegacyKenari
			p := Provider{
				ID:              "kenari",
				Type:            "kenari",
				BaseURL:         lk.BaseURL,
				SyncMinutes:     lk.SyncMinutes,
				UserAgent:       lk.UserAgent,
				FirstByteSecs:   lk.FirstByteSecs,
				MusicTimeoutSec: lk.MusicTimeoutSec,
				AccountKeyEnv:   lk.AccountKeyEnv,
				Currency:        lk.Currency,
				BareIDs:         true,
			}
			c.Providers = append([]Provider{p}, c.Providers...)
		}
		c.LegacyKenari = nil
	}

	// Auto-migrate legacy alert threshold from IDR -> USD.
	if c.Alerts.LegacySpikeMinIDR > 0 {
		if c.Alerts.SpikeMinUSD == 0 || c.Alerts.SpikeMinUSD == d.Alerts.SpikeMinUSD {
			c.Alerts.SpikeMinUSD = math.Round((c.Alerts.LegacySpikeMinIDR/c.Server.USDIDR)*100) / 100
		}
		c.Alerts.LegacySpikeMinIDR = 0
	}
	if c.Alerts == (Alerts{}) {
		c.Alerts = d.Alerts
	}
	if len(c.Usage.CompareModels) == 0 {
		c.Usage.CompareModels = append([]string(nil), d.Usage.CompareModels...)
	}

	// Normalize providers.
	for i := range c.Providers {
		p := &c.Providers[i]
		p.Type = strings.ToLower(strings.TrimSpace(p.Type))
		if p.Type == "" {
			if p.ID == "kenari" {
				p.Type = "kenari"
			} else {
				p.Type = "openai"
			}
		}
		if p.BaseURL == "" {
			p.BaseURL = DefaultBaseURL(p.Type)
		}
		p.BaseURL = strings.TrimRight(p.BaseURL, "/")
		if p.SyncMinutes <= 0 {
			p.SyncMinutes = 10
		}
		if p.UserAgent == "" {
			p.UserAgent = "xellter/1.0"
		}
		if p.FirstByteSecs <= 0 {
			p.FirstByteSecs = 60
		}
		if p.MusicTimeoutSec <= 0 {
			p.MusicTimeoutSec = 900
		}
	}

	// Auto-migrate any legacy client-owned keys into their Provider.Keys (scoped to that client).
	c.migrateLegacyClientKeys()

	r := &c.Routing
	if r.TopModels <= 0 {
		r.TopModels = d.Routing.TopModels
	}
	if r.EvictErrors <= 0 {
		r.EvictErrors = d.Routing.EvictErrors
	}
	if r.EvictWindowMin <= 0 {
		r.EvictWindowMin = d.Routing.EvictWindowMin
	}
	if r.EvictCooldownMin <= 0 {
		r.EvictCooldownMin = d.Routing.EvictCooldownMin
	}
	if r.FirstTokenSecs == 0 {
		r.FirstTokenSecs = d.Routing.FirstTokenSecs
	}
	if r.SlowTTFTSecs <= 0 {
		r.SlowTTFTSecs = d.Routing.SlowTTFTSecs
	}
	if r.FailPercent <= 0 || r.FailPercent > 100 {
		r.FailPercent = d.Routing.FailPercent
	}
	if r.HealthMinReqs <= 0 {
		r.HealthMinReqs = d.Routing.HealthMinReqs
	}
	if r.HealthWindowMin <= 0 {
		r.HealthWindowMin = d.Routing.HealthWindowMin
	}
	if r.QuarantineMin <= 0 {
		r.QuarantineMin = d.Routing.QuarantineMin
	}
	if r.RepinFirstTokenS <= 0 {
		r.RepinFirstTokenS = d.Routing.RepinFirstTokenS
	}
	if r.RankRefreshMinutes < 0 {
		r.RankRefreshMinutes = 0
	}
	for i := range c.Clients {
		cl := &c.Clients[i]
		if cl.Purpose == "" {
			cl.Purpose = "general"
		}
		if len(cl.LegacyPresets) > 0 {
			if cl.Names == nil {
				cl.Names = map[string]ModelName{}
			}
			for name, p := range cl.LegacyPresets {
				if _, exists := cl.Names[name]; !exists {
					cl.Names[name] = p
				}
			}
			cl.LegacyPresets = nil
		}
		for name, p := range cl.Names {
			if p.Category == "" {
				p.Category = CategoryOfDefaultName(name)
			}
			if p.Preset == "" && p.LegacyOptimization != "" {
				p.Preset = p.LegacyOptimization
			}
			p.LegacyOptimization = ""
			if p.Preset == "" {
				p.Preset = "balanced"
			}
			if p.Models == nil {
				p.Models = []string{}
			}
			if p.DailyCapUSD == 0 && p.LegacyDailyCapIDR > 0 {
				p.DailyCapUSD = math.Round((p.LegacyDailyCapIDR/c.Server.USDIDR)*100) / 100
				p.LegacyDailyCapIDR = 0
			}
			cl.Names[name] = p
		}
	}
}

func (c *Config) migrateLegacyClientKeys() bool {
	var moved bool
	for i := range c.Clients {
		cl := &c.Clients[i]
		if len(cl.LegacyKeys) == 0 {
			continue
		}
		for _, lk := range cl.LegacyKeys {
			pid := lk.Provider
			if pid == "" {
				if len(c.Providers) > 0 {
					pid = c.Providers[0].ID
				} else {
					pid = "kenari"
				}
			}
			pIdx := -1
			for j := range c.Providers {
				if c.Providers[j].ID == pid {
					pIdx = j
					break
				}
			}
			if pIdx < 0 {
				typ := "openai"
				if pid == "kenari" {
					typ = "kenari"
				}
				c.Providers = append(c.Providers, Provider{
					ID: pid, Type: typ, BaseURL: DefaultBaseURL(typ),
					SyncMinutes: 10, UserAgent: "xellter/1.0", FirstByteSecs: 60, MusicTimeoutSec: 900,
					BareIDs: pid == "kenari",
				})
				pIdx = len(c.Providers) - 1
			}
			// Deduplicate by KeyEnv inside the provider; if already present, add client to its scope.
			existing := -1
			for j, pk := range c.Providers[pIdx].Keys {
				if pk.KeyEnv == lk.KeyEnv {
					existing = j
					break
				}
			}
			if existing < 0 {
				name := lk.Name
				// Ensure unique name within provider.
				for _, pk := range c.Providers[pIdx].Keys {
					if pk.Name == name {
						name = cl.Name + "-" + name
						break
					}
				}
				c.Providers[pIdx].Keys = append(c.Providers[pIdx].Keys, ProviderKey{
					Name:       name,
					KeyEnv:     lk.KeyEnv,
					Capability: lk.Capability,
				})
			}
			moved = true
		}
		cl.LegacyKeys = nil
	}
	return moved
}

var (
	nameRe     = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,62}$`)
	hashRe     = regexp.MustCompile(`^[a-f0-9]{64}$`)
	envRe      = regexp.MustCompile(`^[A-Z_][A-Z0-9_]{0,63}$`)
	providerRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,30}$`)
)

// Validate checks structural consistency and returns every problem found.
func (c *Config) Validate() error {
	var errs []string
	bad := func(f string, a ...any) { errs = append(errs, fmt.Sprintf(f, a...)) }
	if !strings.Contains(c.Server.Listen, ":") {
		bad("server.listen must be host:port")
	}
	if cur := c.Server.DisplayCurrency; cur != "" && cur != "USD" && cur != "IDR" {
		bad("server.display_currency must be USD or IDR")
	}
	lseen := map[string]bool{}
	for i, lm := range c.LocalModels {
		switch {
		case !nameRe.MatchString(lm.ID):
			bad("local_models[%d].id is invalid", i)
		case lseen[lm.ID]:
			bad("duplicate local model %q", lm.ID)
		}
		lseen[lm.ID] = true
		if !contains(LocalCategories, lm.Category) {
			bad("local model %q: category must be one of %v", lm.ID, LocalCategories)
		}
		if u, err := url.Parse(lm.BaseURL); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			bad("local model %q: base_url must be an http(s) URL", lm.ID)
		}
	}

	cseen := map[string]bool{}
	for i, cl := range c.Clients {
		if !nameRe.MatchString(cl.Name) {
			bad("clients[%d].name is invalid", i)
		}
		if cseen[cl.Name] {
			bad("duplicate client %q", cl.Name)
		}
		cseen[cl.Name] = true
		if cl.KeyHash != "" && !hashRe.MatchString(cl.KeyHash) {
			bad("client %q: key_hash must be sha256 hex", cl.Name)
		}
		if cl.Purpose != "" && !contains(Purposes, cl.Purpose) {
			bad("client %q: purpose must be one of %v", cl.Name, Purposes)
		}
		for name, p := range cl.Names {
			where := "client " + cl.Name + " name " + name
			if !nameRe.MatchString(name) {
				bad("%s: invalid name", where)
			}
			if p.DailyCapUSD < 0 || math.IsNaN(p.DailyCapUSD) || math.IsInf(p.DailyCapUSD, 0) {
				bad("%s: daily_cap_usd must be 0 (no limit) or a positive USD amount", where)
			}
			category := p.Category
			if category == "" {
				category = CategoryOfDefaultName(name)
				if category == "" {
					bad("%s: no category; state one of %v", where, Categories)
					continue
				}
			}
			if !contains(Categories, category) {
				bad("%s: category must be one of %v", where, Categories)
				continue
			}
			if legacy := CategoryOfDefaultName(name); legacy != "" && legacy != category {
				bad("%s: %q is a %s name; pick another name for %s", where, name, legacy, category)
				continue
			}
			if !contains(Presets, p.Preset) {
				bad("%s: preset must be one of %v", where, Presets)
			}
			seen := map[string]bool{}
			for _, m := range p.Models {
				if strings.TrimSpace(m) == "" {
					bad("%s: empty model id", where)
					continue
				}
				if seen[m] {
					bad("%s: model %q listed twice", where, m)
				}
				seen[m] = true
			}
			for _, m := range p.Excluded {
				if strings.TrimSpace(m) == "" {
					bad("%s: empty excluded model id", where)
				}
			}
		}
	}

	if c.Alerts.WebhookURL != "" && !strings.HasPrefix(c.Alerts.WebhookURL, "http://") && !strings.HasPrefix(c.Alerts.WebhookURL, "https://") {
		bad("alerts.webhook_url must start with http:// or https://")
	}
	cmpSeen := map[string]bool{}
	for _, m := range c.Usage.CompareModels {
		switch {
		case strings.TrimSpace(m) == "":
			bad("usage.compare_models: empty model id")
		case cmpSeen[m]:
			bad("usage.compare_models: model %q listed twice", m)
		}
		cmpSeen[m] = true
	}

	pseen, envSeen := map[string]bool{}, map[string]string{}
	for i, p := range c.Providers {
		switch {
		case !providerRe.MatchString(p.ID):
			bad("providers[%d].id %q is invalid (lowercase letters, digits, dash)", i, p.ID)
		case pseen[p.ID]:
			bad("provider id %q is used twice", p.ID)
		}
		pseen[p.ID] = true
		if !contains(ProviderTypes, p.Type) {
			bad("provider %q: type must be one of %v", p.ID, ProviderTypes)
		}
		if !strings.HasPrefix(p.BaseURL, "http://") && !strings.HasPrefix(p.BaseURL, "https://") {
			bad("provider %q: base_url must start with http:// or https://", p.ID)
		}
		if p.AccountKeyEnv != "" && !envRe.MatchString(p.AccountKeyEnv) {
			bad("provider %q: account_key_env must look like %s_ACCOUNT_KEY", p.ID, strings.ToUpper(strings.ReplaceAll(p.ID, "-", "_")))
		}
		if p.USDPerUnit < 0 || math.IsNaN(p.USDPerUnit) || math.IsInf(p.USDPerUnit, 0) {
			bad("provider %q: usd_per_unit must be non-negative", p.ID)
		}
		kseen := map[string]bool{}
		for _, k := range p.Keys {
			if !nameRe.MatchString(k.Name) {
				bad("provider %q: key name %q is invalid (letters, digits, dot, dash, underscore)", p.ID, k.Name)
			}
			if kseen[k.Name] {
				bad("provider %q: duplicate key %q", p.ID, k.Name)
			}
			kseen[k.Name] = true
			if !envRe.MatchString(k.KeyEnv) {
				bad("provider %q key %q: secret name must look like PROVIDER_KEY_X (upper case letters, digits, underscore)", p.ID, k.Name)
			}
			if other, dup := envSeen[k.KeyEnv]; dup {
				bad("secret name %s is used by both %s and %s/%s", k.KeyEnv, other, p.ID, k.Name)
			}
			envSeen[k.KeyEnv] = p.ID + "/" + k.Name
			if k.Capability != "" && !contains(KeyCapabilities, k.Capability) {
				bad("provider %q key %q: capability must be one of %v", p.ID, k.Name, KeyCapabilities)
			}
		}
	}

	if c.Routing.TopModels < 1 || c.Routing.TopModels > 50 {
		bad("routing.top_models must be 1..50")
	}
	if c.Routing.Retries < 0 || c.Routing.Retries > 5 {
		bad("routing.retries must be between 0 and 5")
	}
	if c.Routing.EvictWindowMin < 1 || c.Routing.EvictCooldownMin < 1 {
		bad("routing.evict_window_minutes and evict_cooldown_minutes must be >= 1")
	}
	if len(errs) > 0 {
		sort.Strings(errs)
		return errors.New(strings.Join(errs, "; "))
	}
	return nil
}

func contains(list []string, v string) bool {
	for _, s := range list {
		if s == v {
			return true
		}
	}
	return false
}

// MatchAny reports whether name matches any glob ("*" matches everything).
func MatchAny(globs []string, name string) bool {
	for _, g := range globs {
		if g == "*" {
			return true
		}
		if ok, _ := path.Match(g, name); ok {
			return true
		}
	}
	return false
}

// Load reads and parses a config file. A missing file yields the defaults.
func Load(file string) (*Config, error) {
	data, err := os.ReadFile(file)
	if errors.Is(err, os.ErrNotExist) {
		data = nil
	} else if err != nil {
		return nil, err
	}
	c, err := Parse(data)
	if err != nil {
		return nil, err
	}
	base := filepath.Dir(file)
	c.Server.DataDir = absFrom(base, c.Server.DataDir)
	if c.Server.SecretsFile == "" {
		c.Server.SecretsFile = filepath.Join(c.Server.DataDir, "secrets.env")
	} else {
		c.Server.SecretsFile = absFrom(base, c.Server.SecretsFile)
	}
	if c.Server.AuthRecord == "" {
		c.Server.AuthRecord = filepath.Join(c.Server.DataDir, "auth-record.json")
	} else {
		c.Server.AuthRecord = absFrom(base, c.Server.AuthRecord)
	}
	return c, nil
}

func absFrom(base, p string) string {
	if filepath.IsAbs(p) {
		return p
	}
	return filepath.Join(base, p)
}

// HistoryStore keeps the previous versions of the config.
type HistoryStore interface {
	AddHistory(id string, yaml []byte)
	ListHistory() []string
	GetHistory(id string) ([]byte, error)
	HasHistory(id string) bool
}

// ClientStore is the part of the database that keeps the clients (ADR 0037).
type ClientStore interface {
	Clients() (string, bool)
	SetClients(raw string) error
}

func encodeClients(cl []Client) (string, error) {
	if cl == nil {
		cl = []Client{}
	}
	b, err := json.Marshal(cl)
	return string(b), err
}

// AttachClients loads the clients from the store into c. If legacy client-owned
// keys are present in SQLite, they are migrated into Provider.Keys and persisted.
func AttachClients(file string, c *Config, h HistoryStore) error {
	cs, ok := h.(ClientStore)
	if !ok {
		return nil
	}
	raw, have := cs.Clients()
	if !have {
		if len(c.Clients) == 0 {
			return nil
		}
		return Save(file, c, h)
	}
	var cl []Client
	if err := json.Unmarshal([]byte(raw), &cl); err != nil {
		return fmt.Errorf("clients in the database: %w", err)
	}
	c.Clients = cl
	moved := c.migrateLegacyClientKeys()
	if err := Normalize(c); err != nil {
		return err
	}
	if moved && file != "" {
		return Save(file, c, h)
	}
	return nil
}

// Save writes the config atomically (mode 0600) and keeps the previous version in the history store.
func Save(file string, c *Config, h HistoryStore) error {
	if err := c.Validate(); err != nil {
		return err
	}
	cs, _ := h.(ClientStore)
	doc := c
	if cs != nil {
		cp := *c
		cp.Clients = nil
		doc = &cp
	}
	out, err := yaml.Marshal(doc)
	if err != nil {
		return err
	}
	if old, err := os.ReadFile(file); err == nil && h != nil {
		t := time.Now().UTC()
		id := t.Format("20060102-150405.000")
		for h.HasHistory(id) {
			t = t.Add(time.Millisecond)
			id = t.Format("20060102-150405.000")
		}
		h.AddHistory(id, withClients(old, cs))
	}
	if cs != nil {
		raw, err := encodeClients(c.Clients)
		if err != nil {
			return err
		}
		if err := cs.SetClients(raw); err != nil {
			return err
		}
	}
	tmp := file + ".tmp"
	if err := os.WriteFile(tmp, append([]byte("# Managed by xellter (the admin panel rewrites this file; comments are not preserved).\n"), out...), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, file)
}

func withClients(old []byte, cs ClientStore) []byte {
	if cs == nil {
		return old
	}
	var top map[string]any
	if yaml.Unmarshal(old, &top) != nil {
		return old
	}
	if _, has := top["clients"]; has {
		return old
	}
	raw, ok := cs.Clients()
	if !ok {
		return old
	}
	var cl []Client
	if json.Unmarshal([]byte(raw), &cl) != nil || len(cl) == 0 {
		return old
	}
	b, err := yaml.Marshal(struct {
		Clients []Client `yaml:"clients"`
	}{cl})
	if err != nil {
		return old
	}
	return append(append(old, '\n'), b...)
}

// ReadHistory returns one saved version's YAML.
func ReadHistory(h HistoryStore, id string) ([]byte, error) {
	if !regexp.MustCompile(`^[0-9]{8}-[0-9]{6}\.[0-9]{3}$`).MatchString(id) {
		return nil, errors.New("bad history id")
	}
	return h.GetHistory(id)
}

// ---- secrets ----

// LoadSecrets reads KEY=VALUE lines from the secrets file.
func LoadSecrets(file string) map[string]string {
	out := map[string]string{}
	if f, err := os.Open(file); err == nil {
		defer f.Close()
		sc := bufio.NewScanner(f)
		sc.Buffer(make([]byte, 1<<16), 1<<20)
		for sc.Scan() {
			line := strings.TrimSpace(sc.Text())
			if line == "" || strings.HasPrefix(line, "#") {
				continue
			}
			k, v, ok := strings.Cut(line, "=")
			if ok {
				out[strings.TrimSpace(k)] = strings.Trim(strings.TrimSpace(v), `"'`)
			}
		}
	}
	return out
}

// SetSecret stores one secret in the secrets file (0600), replacing any old value.
func SetSecret(file, name, value string) error {
	if !envRe.MatchString(name) {
		return errors.New("bad secret name")
	}
	if strings.ContainsAny(value, "\r\n") {
		return errors.New("bad secret value")
	}
	m := LoadSecrets(file)
	m[name] = value
	return writeSecrets(file, m)
}

// DeleteSecret removes one secret from the secrets file.
func DeleteSecret(file, name string) error {
	m := LoadSecrets(file)
	if _, ok := m[name]; !ok {
		return nil
	}
	delete(m, name)
	return writeSecrets(file, m)
}

func writeSecrets(file string, m map[string]string) error {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	for _, k := range keys {
		b.WriteString(k + "=" + m[k] + "\n")
	}
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		return err
	}
	tmp := file + ".tmp"
	if err := os.WriteFile(tmp, []byte(b.String()), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, file)
}
