// Package config loads, validates and persists the xellter configuration.
//
// The configuration is one YAML file. Secrets (upstream API keys) are never
// part of it: upstreams reference an environment variable name instead, and the
// admin panel can store values in a separate 0600 secrets file.
//
// The shape is deliberately small. A client has a purpose and any number of
// presets, each with a name of its own; a preset is a category, a list of models plus one optimization. Every
// other routing rule is a constant (see docs/rewrite-plan.md).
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

// Config is the whole runtime configuration. JSON tags mirror YAML tags so the
// admin panel can round-trip it.
type Config struct {
	Server Server `yaml:"server" json:"server"`
	// Kenari holds the connection settings of the built-in provider "kenari" (ADR 0040). Its section keeps its
	// old name so an existing file loads unchanged.
	Kenari Kenari `yaml:"kenari" json:"kenari"`
	// Providers are further upstreams, each with its own id. A key says which provider it belongs to; a model of
	// one of these is listed as "<id>/<model>" in a pool.
	Providers []Provider `yaml:"providers,omitempty" json:"providers,omitempty"`
	Routing   Routing    `yaml:"routing" json:"routing"`
	Alerts    Alerts     `yaml:"alerts" json:"alerts"`
	Usage     Usage      `yaml:"usage" json:"usage"`
	Clients   []Client   `yaml:"clients,omitempty" json:"clients"` // kept in SQLite when a store exists (ADR 0037)
	// LocalModels are models served from this machine instead of kenari (ADR 0033).
	LocalModels []LocalModel `yaml:"local_models,omitempty" json:"local_models,omitempty"`
}

// LocalModel is a model that runs on this machine behind an OpenAI-compatible
// HTTP server. It has no key, no price and no kenari account: it is free, and it
// joins the pool of every preset of its category automatically (ADR 0033).
type LocalModel struct {
	ID       string `yaml:"id" json:"id"`                           // the name a preset lists and the panel shows
	Category string `yaml:"category" json:"category"`               // audio_transcription or audio_speech
	BaseURL  string `yaml:"base_url" json:"base_url"`               // server root, e.g. http://127.0.0.1:8490
	Model    string `yaml:"model,omitempty" json:"model,omitempty"` // name the server knows; defaults to ID
}

// LocalCategories are the categories a local model can serve.
var LocalCategories = []string{"audio_transcription", "audio_speech"}

// Server holds listener and storage settings.
type Server struct {
	Listen         string   `yaml:"listen" json:"listen"`
	DataDir        string   `yaml:"data_dir" json:"data_dir"`
	SecretsFile    string   `yaml:"secrets_file" json:"secrets_file"`
	AdminHosts     []string `yaml:"admin_hosts" json:"admin_hosts"` // Host header values allowed to reach the panel
	MaxBodyMB      int      `yaml:"max_body_mb" json:"max_body_mb"`
	LogRetention   int      `yaml:"log_retention_days" json:"log_retention_days"`
	TrustedProxy   bool     `yaml:"trusted_proxy" json:"trusted_proxy"`       // honour X-Forwarded-Proto/For (tailscale serve, cloudflared)
	SessionDays    int      `yaml:"session_days" json:"session_days"`         // a panel login lasts this long after its last use
	SessionMaxDays int      `yaml:"session_max_days" json:"session_max_days"` // ...but never longer than this after sign-in
	AuthRecord     string   `yaml:"auth_record" json:"auth_record"`           // path to the admin login record
}

// Kenari describes the upstream gateway and how often its catalog is synced.
type Kenari struct {
	BaseURL         string `yaml:"base_url" json:"base_url"`
	SyncMinutes     int    `yaml:"sync_minutes" json:"sync_minutes"`
	UserAgent       string `yaml:"user_agent" json:"user_agent"`
	FirstByteSecs   int    `yaml:"first_byte_timeout_s" json:"first_byte_timeout_s"`
	MusicTimeoutSec int    `yaml:"music_timeout_s" json:"music_timeout_s"`
	// AccountKeyEnv names the secret holding an optional full-access key of the
	// kenari account. It is only used to read plan quota and balance, never to serve requests.
	AccountKeyEnv string `yaml:"account_key_env" json:"account_key_env"`
	// Currency is what this provider prices its models in: "" or "IDR" (the default), "USD", or any code with an
	// idr_per_unit. xellter converts every cost to rupiah with it, so a preset's daily cap (ADR 0043) is in one unit.
	Currency string `yaml:"currency,omitempty" json:"currency,omitempty"`
	// IDRPerUnit is the estimated exchange rate: rupiah for one unit of Currency. Optional for USD, where the
	// catalog's own rate is used when this is empty. Required for any other non-IDR currency.
	IDRPerUnit float64 `yaml:"idr_per_unit,omitempty" json:"idr_per_unit,omitempty"`
}

// IDRRate is how many rupiah one unit of the provider's currency is worth, or ok=false when it cannot be known.
// usdIDR is the catalog's own USD rate (0 when unknown); it is the fallback for USD only.
func (k Kenari) IDRRate(usdIDR float64) (rate float64, ok bool) {
	cur := strings.ToUpper(strings.TrimSpace(k.Currency))
	switch {
	case cur == "" || cur == "IDR":
		return 1, true
	case k.IDRPerUnit > 0:
		return k.IDRPerUnit, true
	case cur == "USD" && usdIDR > 0:
		return usdIDR, true
	}
	return 0, false
}

// DefaultProvider is the id of the provider every key and model belongs to unless it says otherwise. It is the one
// configured by the `kenari:` section, so a file written before providers existed keeps its meaning (ADR 0040).
const DefaultProvider = "kenari"

// ProviderTypes are the wire protocols xellter can speak to an upstream. A provider of the "kenari" type speaks
// kenari's API (OpenAI-compatible calls plus its catalog, plan and account endpoints); it may point anywhere.
var ProviderTypes = []string{"kenari"}

// Provider is an upstream besides the built-in one. The connection settings are the same as `kenari:`.
type Provider struct {
	ID     string `yaml:"id" json:"id"`
	Type   string `yaml:"type,omitempty" json:"type,omitempty"` // "" = kenari
	Kenari `yaml:",inline"`
}

// ProviderConn is what the data plane needs to reach one provider.
type ProviderConn struct {
	ID, Type string
	Kenari
}

// Provider returns the connection settings of a provider id ("" is the default one).
func (c *Config) Provider(id string) (ProviderConn, bool) {
	if id == "" || id == DefaultProvider {
		return ProviderConn{ID: DefaultProvider, Type: "kenari", Kenari: c.Kenari}, true
	}
	for _, p := range c.Providers {
		if p.ID == id {
			t := p.Type
			if t == "" {
				t = "kenari"
			}
			return ProviderConn{ID: p.ID, Type: t, Kenari: p.Kenari}, true
		}
	}
	return ProviderConn{}, false
}

// ProviderList returns every provider, the default one first.
func (c *Config) ProviderList() []ProviderConn {
	out := []ProviderConn{{ID: DefaultProvider, Type: "kenari", Kenari: c.Kenari}}
	for _, p := range c.Providers {
		pc, _ := c.Provider(p.ID)
		out = append(out, pc)
	}
	return out
}

// Alerts tell the owner about a client whose spending jumped (ADR 0041). Nothing is blocked.
type Alerts struct {
	// SpikeFactor: a client alerts when its last hour cost this many times its usual hour. 0 switches it off.
	SpikeFactor float64 `yaml:"spend_spike_factor" json:"spend_spike_factor"`
	// SpikeMinIDR is the least an hour must cost, in rupiah at list price, to alert at all.
	SpikeMinIDR float64 `yaml:"spend_spike_min_idr" json:"spend_spike_min_idr"`
	// WebhookURL receives a JSON POST for each new alert. Empty: the panel shows it and nothing is sent.
	WebhookURL string `yaml:"webhook_url,omitempty" json:"webhook_url,omitempty"`
}

// Usage holds what the Usage page compares real spending with.
type Usage struct {
	// CompareModels are the catalog models the "estimated saved cost" card shows first. Each one answers: what
	// would this traffic have cost on that model, without RTK? The owner can compare any other model on the page.
	CompareModels []string `yaml:"compare_models" json:"compare_models"`
}

// DefaultCompareModels are the popular models the Usage page compares against until the config says otherwise.
var DefaultCompareModels = []string{"claude-sonnet-5-5", "deepseek-v4-1-flash", "minimax-m3-1-flash"}

// Routing is the small set of knobs that survived the rewrite. Everything a
// preset or a model decides is not here.
type Routing struct {
	RankRefreshMinutes int `yaml:"rank_refresh_minutes" json:"rank_refresh_minutes"` // 0 = never refresh on a timer
	TopModels          int `yaml:"top_models" json:"top_models"`                     // how many models a preset routes against
	EvictErrors        int `yaml:"evict_errors" json:"evict_errors"`                 // errors that take a model out of a preset
	EvictWindowMin     int `yaml:"evict_window_minutes" json:"evict_window_minutes"`
	EvictCooldownMin   int `yaml:"evict_cooldown_minutes" json:"evict_cooldown_minutes"`
	AvoidSunsetDays    int `yaml:"avoid_sunset_days" json:"avoid_sunset_days"`

	// Speed and reliability (ADR 0029). A model that answers too slowly or fails too often is taken out of
	// the preset that saw it, for a while, and measured again when it comes back.
	FirstTokenSecs   int `yaml:"first_token_timeout_s" json:"first_token_timeout_s"` // 0 = default, -1 = off
	SlowTTFTSecs     int `yaml:"slow_first_token_s" json:"slow_first_token_s"`       // median first token above this takes a model out
	FailPercent      int `yaml:"fail_percent" json:"fail_percent"`                   // failed requests, in percent, that take a model out
	HealthMinReqs    int `yaml:"health_min_requests" json:"health_min_requests"`     // requests needed before a model is judged
	HealthWindowMin  int `yaml:"health_window_minutes" json:"health_window_minutes"` // how far back a model's slow/unreliable record looks (ADR 0046); independent of evict_window_minutes
	QuarantineMin    int `yaml:"quarantine_minutes" json:"quarantine_minutes"`       // first time out; doubles each time it comes back and fails again
	RepinFirstTokenS int `yaml:"repin_first_token_s" json:"repin_first_token_s"`     // a pinned model this slow twice in three requests loses the session

	// Retries is how many extra times a retriable failure is tried again on the same model and key before
	// the next model is tried. 0 (the default) means no retry: the first failure moves on at once.
	Retries int `yaml:"retries" json:"retries"`
}

// Upstream is one kenari API key of a client. Only a name and the secret
// name are configurable: xellter detects the account, the plan and the limits
// by itself (ADR 0012).
//
// A key may declare a Capability: a service of kenari that is not a model
// ("search" for the X search endpoint). Such a key is never probed and never
// serves a model call; it serves its own endpoint only. That is what keeps a
// pay-as-you-go search key from being drained by xellter's own probing.
type Upstream struct {
	Name       string `yaml:"name" json:"name"`
	KeyEnv     string `yaml:"key_env" json:"key_env"`
	Capability string `yaml:"capability" json:"capability,omitempty"` // "" (a model key) | search
	// Provider is the upstream the key belongs to. Empty means the built-in one ("kenari"), so a key written
	// before providers existed keeps working (ADR 0040).
	Provider string `yaml:"provider,omitempty" json:"provider,omitempty"`
}

// ProviderID is the provider the key belongs to.
func (u Upstream) ProviderID() string {
	if u.Provider == "" {
		return DefaultProvider
	}
	return u.Provider
}

// Client is an app that calls xellter (a chat app, an editor, ...). It has one
// xellter API key (stored only as a hash), its own kenari keys, one purpose that
// decides how its text presets are scored, and any number of presets, each with a name of its own (ADR 0045).
type Client struct {
	Name    string            `yaml:"name" json:"name"`
	Enabled bool              `yaml:"enabled" json:"enabled"`
	Purpose string            `yaml:"purpose" json:"purpose"` // general | coding | agentic | vision | bulk
	KeyHash string            `yaml:"key_hash" json:"key_hash"`
	KeyHint string            `yaml:"key_hint" json:"key_hint"`
	Keys    []Upstream        `yaml:"keys" json:"keys"`       // kenari API keys of this client
	Presets map[string]Preset `yaml:"presets" json:"presets"` // preset name (unique inside the client; any number per category) -> preset
	Note    string            `yaml:"note" json:"note"`
}

// Preset is a virtual model exposed to clients: a chosen pool of real models
// plus the rule that orders them. The name is the owner's own (ADR 0021): it is
// the model name the client asks for, so it must be unique inside a client. The
// category says what kind of model it serves; a client may hold any number of
// presets of one category as long as their names differ (ADR 0045).
type Preset struct {
	Category     string   `yaml:"category" json:"category"`         // chat | images | videos | audio_speech | audio_transcription | music | systemone | embeddings
	Optimization string   `yaml:"optimization" json:"optimization"` // cheapest | balanced | best_quality | fastest
	Models       []string `yaml:"models" json:"models"`             // the pool, chosen in the panel
	// Excluded are free or discounted models the owner unticked: xellter does not add them to this preset
	// on its own. The list is kept across catalog syncs, and across a promo that ends and comes back (ADR 0035).
	Excluded []string `yaml:"excluded,omitempty" json:"excluded,omitempty"`
	// Sticky says whether a session keeps one model for its whole life. A preset
	// that never said anything sticks, as it always did (ADR 0025).
	Sticky *bool `yaml:"sticky,omitempty" json:"sticky,omitempty"`
	// AutoAdd says whether free and discounted models join this preset's pool on their own (ADR 0019, 0049). A
	// preset that never said anything adds them, as it always did.
	AutoAdd *bool `yaml:"auto_add,omitempty" json:"auto_add,omitempty"`
	// DailyCapIDR is the most this preset may spend in one day, in rupiah (ADR 0043). 0 is no limit, which is what
	// every preset that never said anything has. Once the day's cost reaches it the preset answers 429 until midnight.
	DailyCapIDR float64 `yaml:"daily_cap_idr,omitempty" json:"daily_cap_idr,omitempty"`
}

// IsSticky reports whether the preset keeps one model for the whole session.
// A preset that does not say sticks: that is how it behaved before the toggle
// existed (ADR 0025).
func (p Preset) IsSticky() bool { return p.Sticky == nil || *p.Sticky }

// IsAutoAdd reports whether free and discounted models are added to the pool on their own. A preset that does not
// say adds them: that is how it behaved before the toggle existed (ADR 0049).
func (p Preset) IsAutoAdd() bool { return p.AutoAdd == nil || *p.AutoAdd }

// VoicePreset is the name of the chat preset an app asks for on a spoken turn (ADR 0038). The panel offers it as its own
// entry, "Voice Conversation", with this name fixed, so it is never confused with the ordinary text preset.
const VoicePreset = "voice-conversation"

// Categories are the endpoint kinds a preset can serve, in display order.
var Categories = []string{"chat", "images", "videos", "audio_speech", "audio_transcription", "music", "systemone", "embeddings"}

// KeyCapabilities are the kenari services a key may be dedicated to. A key with
// a capability serves that service only; it is never probed and never used for
// a model call.
var KeyCapabilities = []string{"search"}

// PresetName is the name xellter suggests for a new preset of a category. It
// is a suggestion, not a rule: the owner may name a preset anything (ADR 0021).
func PresetName(category string) string {
	return map[string]string{
		"chat": "text", "images": "image", "videos": "video", "audio_speech": "tts",
		"audio_transcription": "stt", "music": "music", "systemone": "systemone", "embeddings": "embedding",
	}[category]
}

// CategoryOfPreset is the category of the old fixed preset names. It is used to
// fill the category of a config written before presets could be renamed, and
// to recognise those names in the migration; a new preset states its category
// instead.
func CategoryOfPreset(name string) string {
	for _, c := range Categories {
		if PresetName(c) == name {
			return c
		}
	}
	return ""
}

// Purposes are the client purposes that change how a text preset is scored.
var Purposes = []string{"general", "coding", "agentic", "vision", "bulk"}

// Optimizations are the three preset rules.
var Optimizations = []string{"cheapest", "balanced", "best_quality", "fastest"}

// Default returns the built-in configuration (no upstreams, no clients).
func Default() *Config {
	return &Config{
		Server: Server{
			Listen: "127.0.0.1:8480", DataDir: "data", MaxBodyMB: 64, LogRetention: 30,
			TrustedProxy: true, SessionDays: 7, SessionMaxDays: 30,
			AdminHosts: []string{"localhost", "127.0.0.1"},
		},
		Kenari: Kenari{
			BaseURL: "https://kenari.id", SyncMinutes: 10, UserAgent: "xellter/1.0",
			FirstByteSecs: 60, MusicTimeoutSec: 900, AccountKeyEnv: "KENARI_ACCOUNT_KEY",
		},
		Alerts: Alerts{SpikeFactor: 4, SpikeMinIDR: 50000},
		Usage:  Usage{CompareModels: append([]string(nil), DefaultCompareModels...)},
		Routing: Routing{
			RankRefreshMinutes: 5, TopModels: 10, EvictErrors: 3, EvictWindowMin: 60,
			EvictCooldownMin: 720, AvoidSunsetDays: 3,
			FirstTokenSecs: 15, SlowTTFTSecs: 10, FailPercent: 40, HealthMinReqs: 6, HealthWindowMin: 60, QuarantineMin: 30, RepinFirstTokenS: 15,
		},
	}
}

// DefaultPreset is the preset a new client gets for a category: an empty pool
// and Balanced, so the owner only has to pick models.
func DefaultPreset(category string) Preset {
	return Preset{Category: category, Optimization: "balanced", Models: []string{}}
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

// Normalize fills defaults and validates a config built outside Parse (for
// example decoded from the admin panel's JSON).
func Normalize(c *Config) error {
	c.fillDefaults()
	return c.Validate()
}

// checkRetired rejects configuration that still asks for something xellter no
// longer does. Unknown keys are otherwise ignored, so a retired knob would look
// like it still works; here it is an error that names the reason.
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
		return nil // the real decode reports the syntax error with a better message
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
					return fmt.Errorf("presets.%s.%s: retired by the rewrite (ADR 0017); a preset is a category, an optimization and a model list", name, retired)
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
		c.Server.SessionMaxDays = c.Server.SessionDays // the cap can never cut a window short
	}
	if c.Kenari.BaseURL == "" {
		c.Kenari.BaseURL = d.Kenari.BaseURL
	}
	c.Kenari.BaseURL = strings.TrimRight(c.Kenari.BaseURL, "/")
	if c.Kenari.SyncMinutes <= 0 {
		c.Kenari.SyncMinutes = d.Kenari.SyncMinutes
	}
	if c.Kenari.UserAgent == "" {
		c.Kenari.UserAgent = d.Kenari.UserAgent
	}
	if c.Kenari.FirstByteSecs <= 0 {
		c.Kenari.FirstByteSecs = d.Kenari.FirstByteSecs
	}
	if c.Kenari.MusicTimeoutSec <= 0 {
		c.Kenari.MusicTimeoutSec = d.Kenari.MusicTimeoutSec
	}
	if c.Kenari.AccountKeyEnv == "" {
		c.Kenari.AccountKeyEnv = d.Kenari.AccountKeyEnv
	}
	if c.Alerts == (Alerts{}) { // a file without the section gets the defaults; to switch it off set the factor to a negative number
		c.Alerts = d.Alerts
	}
	if len(c.Usage.CompareModels) == 0 {
		c.Usage.CompareModels = append([]string(nil), d.Usage.CompareModels...)
	}
	for i := range c.Providers {
		p := &c.Providers[i]
		if p.Type == "" {
			p.Type = "kenari"
		}
		p.BaseURL = strings.TrimRight(p.BaseURL, "/")
		if p.SyncMinutes <= 0 {
			p.SyncMinutes = d.Kenari.SyncMinutes
		}
		if p.UserAgent == "" {
			p.UserAgent = d.Kenari.UserAgent
		}
		if p.FirstByteSecs <= 0 {
			p.FirstByteSecs = d.Kenari.FirstByteSecs
		}
		if p.MusicTimeoutSec <= 0 {
			p.MusicTimeoutSec = d.Kenari.MusicTimeoutSec
		}
	}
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
		for name, p := range cl.Presets {
			if p.Category == "" {
				p.Category = CategoryOfPreset(name)
			}
			if p.Optimization == "" {
				p.Optimization = "balanced"
			}
			if p.Models == nil {
				p.Models = []string{}
			}
			cl.Presets[name] = p
		}
	}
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
	cseen, envSeen := map[string]bool{}, map[string]string{}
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
		// An empty purpose is the general one: a client created before the field existed must keep working.
		if cl.Purpose != "" && !contains(Purposes, cl.Purpose) {
			bad("client %q: purpose must be one of %v", cl.Name, Purposes)
		}
		kseen := map[string]bool{}
		for _, u := range cl.Keys {
			if !nameRe.MatchString(u.Name) {
				bad("client %q: key name %q is invalid (letters, digits, dot, dash, underscore)", cl.Name, u.Name)
			}
			if kseen[u.Name] {
				bad("client %q: duplicate key %q", cl.Name, u.Name)
			}
			kseen[u.Name] = true
			if !envRe.MatchString(u.KeyEnv) {
				bad("client %q key %q: secret name must look like KENARI_KEY_X (upper case letters, digits, underscore)", cl.Name, u.Name)
			}
			if other, dup := envSeen[u.KeyEnv]; dup {
				bad("secret name %s is used by both %s and %s/%s", u.KeyEnv, other, cl.Name, u.Name)
			}
			envSeen[u.KeyEnv] = cl.Name + "/" + u.Name
			if u.Capability != "" && !contains(KeyCapabilities, u.Capability) {
				bad("client %q key %q: capability must be one of %v", cl.Name, u.Name, KeyCapabilities)
			}
		}
		for name, p := range cl.Presets {
			where := "client " + cl.Name + " preset " + name
			if !nameRe.MatchString(name) {
				bad("%s: invalid name", where)
			}
			if p.DailyCapIDR < 0 || math.IsNaN(p.DailyCapIDR) || math.IsInf(p.DailyCapIDR, 0) {
				bad("%s: daily_cap_idr must be 0 (no limit) or a positive number of rupiah", where)
			}
			category := p.Category
			if category == "" {
				// A preset written before presets could be renamed still carries the fixed name; that
				// name is its category. A new preset must state its category.
				category = CategoryOfPreset(name)
				if category == "" {
					bad("%s: no category; state one of %v", where, Categories)
					continue
				}
			}
			if !contains(Categories, category) {
				bad("%s: category must be one of %v", where, Categories)
				continue
			}
			// The old fixed names keep their meaning, so a preset called "text" is a text
			// preset. Any other name is the owner's own and states its category.
			if legacy := CategoryOfPreset(name); legacy != "" && legacy != category {
				bad("%s: %q is a %s preset; pick another name for a %s preset", where, name, legacy, category)
				continue
			}
			if !contains(Optimizations, p.Optimization) {
				bad("%s: optimization must be one of %v", where, Optimizations)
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
	curCheck := func(id string, k Kenari) {
		cur := strings.ToUpper(strings.TrimSpace(k.Currency))
		if k.IDRPerUnit < 0 || math.IsNaN(k.IDRPerUnit) || math.IsInf(k.IDRPerUnit, 0) {
			bad("provider %q: idr_per_unit must be a positive number", id)
		}
		if cur != "" && cur != "IDR" && cur != "USD" && k.IDRPerUnit <= 0 {
			bad("provider %q: currency %s needs idr_per_unit (the estimated rupiah per 1 %s)", id, cur, cur)
		}
	}
	curCheck(DefaultProvider, c.Kenari)
	pseen := map[string]bool{DefaultProvider: true}
	for i, p := range c.Providers {
		switch {
		case !providerRe.MatchString(p.ID):
			bad("providers[%d].id %q is invalid (lowercase letters, digits, dash)", i, p.ID)
		case pseen[p.ID]:
			bad("provider id %q is used twice (%q is the built-in one, set by the kenari: section)", p.ID, DefaultProvider)
		}
		pseen[p.ID] = true
		curCheck(p.ID, p.Kenari)
		if !contains(ProviderTypes, p.Type) {
			bad("provider %q: type must be one of %v", p.ID, ProviderTypes)
		}
		if !strings.HasPrefix(p.BaseURL, "http://") && !strings.HasPrefix(p.BaseURL, "https://") {
			bad("provider %q: base_url must start with http:// or https://", p.ID)
		}
		if p.AccountKeyEnv != "" && !envRe.MatchString(p.AccountKeyEnv) {
			bad("provider %q: account_key_env must look like %s_ACCOUNT_KEY", p.ID, strings.ToUpper(strings.ReplaceAll(p.ID, "-", "_")))
		}
	}
	for _, cl := range c.Clients {
		for _, u := range cl.Keys {
			if !pseen[u.ProviderID()] {
				bad("client %q key %q: unknown provider %q", cl.Name, u.Name, u.ProviderID())
			}
		}
	}
	if c.Kenari.AccountKeyEnv != "" && !envRe.MatchString(c.Kenari.AccountKeyEnv) {
		bad("kenari.account_key_env must look like KENARI_ACCOUNT_KEY")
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

// HistoryStore keeps the previous versions of the config. The store (SQLite)
// implements it; nil means no history is kept.
type HistoryStore interface {
	AddHistory(id string, yaml []byte)
	ListHistory() []string
	GetHistory(id string) ([]byte, error)
	HasHistory(id string) bool
}

// ClientStore is the part of the database that keeps the clients (ADR 0037): the apps, their keys and their
// presets. The owner edits them in the panel, so they are data, not configuration. The store implements it next
// to HistoryStore.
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

// AttachClients loads the clients from the store into c. A store that holds none yet takes the ones the file
// still carries (the one-time move, ADR 0037) and the file is rewritten without them.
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
	return Normalize(c)
}

// Save writes the config atomically (mode 0600) and keeps the previous version in the history store. With a
// ClientStore the clients go to the database and the file holds only the internal settings; without one they
// stay in the file.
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
		for h.HasHistory(id) { // saves within one millisecond must not overwrite each other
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

// withClients appends the stored clients to a previous file, so a history entry restores the whole
// configuration. A file that still carries its own clients is left alone.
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

// LoadSecrets reads KEY=VALUE lines from the secrets file; the process
// environment fills anything missing.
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
