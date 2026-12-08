package admin

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/axellageraldinc/xellter/internal/app"
	"github.com/axellageraldinc/xellter/internal/catalog"
	"github.com/axellageraldinc/xellter/internal/config"
	"github.com/axellageraldinc/xellter/internal/effort"
	"github.com/axellageraldinc/xellter/internal/proxy"
	"github.com/axellageraldinc/xellter/internal/rank"
	"github.com/axellageraldinc/xellter/internal/route"
	"github.com/axellageraldinc/xellter/internal/store"
	"github.com/axellageraldinc/xellter/internal/upstream"
)

// ---- labels ----
//
// The panel renders these instead of the stored values, so a purpose reads
// "Vision & documents" while the config keeps the stable "vision".

var purposeLabel = map[string]string{
	"general": "General", "coding": "Coding", "agentic": "Agentic",
	"vision": "Vision & documents", "bulk": "Bulk",
}

var optimizationLabel = map[string]string{
	"cheapest": "Cheapest", "balanced": "Balanced", "best_quality": "Best Quality", "fastest": "Fastest",
}

var categoryLabel = map[string]string{
	"chat": "Text", "images": "Image", "videos": "Video", "audio_speech": "Text to speech",
	"audio_transcription": "Speech to text", "music": "Music", "systemone": "System One", "embeddings": "Embedding", "rerank": "Rerank",
}

// presetLabel is what the panel calls a preset's kind: the category's label, or "Voice Conversation" for the chat preset of
// that name, so two chat presets are never both shown as "Text".
func presetLabel(name, category string) string {
	if category == "chat" && name == config.VoicePreset {
		return "Voice Conversation"
	}
	return categoryLabel[category]
}

type option struct {
	Value string `json:"value"`
	Label string `json:"label"`
}

func purposeOptions() []option {
	out := make([]option, 0, len(config.Purposes))
	for _, p := range config.Purposes {
		out = append(out, option{p, purposeLabel[p]})
	}
	return out
}

func optimizationOptions() []option {
	out := make([]option, 0, len(config.Optimizations))
	for _, o := range config.Optimizations {
		out = append(out, option{o, optimizationLabel[o]})
	}
	return out
}

// categoryOption is one preset a client may hold: the category and how the
// panel names it. The preset itself is named by the owner (ADR 0021), so the
// suggested name is only a starting point.
type categoryOption struct {
	Category string `json:"category"`
	Preset   string `json:"preset"`
	Label    string `json:"label"`
	Fixed    bool   `json:"fixed"` // a preset with a purpose of its own: its name is fixed, so the client holds it once (ADR 0038)
}

func categoryOptions() []categoryOption {
	out := make([]categoryOption, 0, len(config.Categories))
	for _, c := range config.Categories {
		out = append(out, categoryOption{Category: c, Preset: config.PresetName(c), Label: categoryLabel[c]})
		if c == "chat" {
			out = append(out, categoryOption{Category: c, Preset: config.VoicePreset, Label: "Voice Conversation", Fixed: true})
		}
	}
	return out
}

// ---- rows the panel renders ----

type alert struct {
	Level  string `json:"level"` // info | warn | bad
	Text   string `json:"text"`
	Client string `json:"client,omitempty"` // client page to open
}

// keyRow is one kenari key of a client. The value is never here: only whether
// it exists, how far its probe got, and what it learned.
type keyRow struct {
	Name         string    `json:"name"`
	Hint         string    `json:"hint"` // the last four characters, so keys can be told apart; never the key
	HasSecret    bool      `json:"has_secret"`
	Probed       bool      `json:"probed"`
	Unrestricted bool      `json:"unrestricted"` // may call every model
	Allowed      int       `json:"allowed"`      // models in the learned allow list (0 + unrestricted = all)
	Blocked      int       `json:"blocked"`      // models the provider refused on this key right now
	CooldownEnd  time.Time `json:"cooldown_until"`
	BreakerEnd   time.Time `json:"breaker_until"`
	LastError    string    `json:"last_error"`
	LastOK       time.Time `json:"last_ok"`
	Tier         string    `json:"tier"`
	State        string    `json:"state"`             // ready | paused | no secret | unchecked
	Capability   string    `json:"capability"`        // "" (a model key) | search
	Provider     string    `json:"provider"`          // the upstream the key belongs to
	Clients      []string  `json:"clients,omitempty"` // empty = shared across all clients
}

// presetRow is the summary of one preset a client holds.
type presetRow struct {
	Name              string `json:"name"`
	Category          string `json:"category"`
	Label             string `json:"label"`
	Optimization      string `json:"optimization"`
	OptimizationLabel string `json:"optimization_label"`
	Pool              int    `json:"pool"`    // models the owner picked
	Serving           int    `json:"serving"` // models in the ranked list
	Top               string `json:"top"`     // the model that goes first
	Rejected          int    `json:"rejected"`
	Unranked          int    `json:"unranked"`
}

// clientRow is one client in the list.
type clientRow struct {
	Name         string      `json:"name"`
	Enabled      bool        `json:"enabled"`
	Purpose      string      `json:"purpose"`
	PurposeLabel string      `json:"purpose_label"`
	KeyHint      string      `json:"key_hint"` // hint of the client's xellter key, never the key
	Note         string      `json:"note"`
	Keys         []keyRow    `json:"keys"`
	Presets      []presetRow `json:"presets"`
	Requests     int         `json:"requests_24h"`
	Errors       int         `json:"errors_24h"`
	Cost         float64     `json:"cost_24h"`
	RTKSaved     int64       `json:"rtk_saved_24h"`
}

// ---- overview ----

func (h *Handler) overview(w http.ResponseWriter, r *http.Request) {
	snap := h.a.Cat.Snapshot()
	now := time.Now()
	cfg := h.a.Cfg()
	fx := cfg.Server.USDIDR
	if snap != nil && snap.USDIDR > 0 {
		fx = snap.USDIDR
	}
	out := map[string]any{
		"uptime_s":         int(now.Sub(h.a.Started).Seconds()),
		"computed_at":      h.a.Rt.Computed(),
		"routing":          cfg.Routing,
		"purposes":         purposeOptions(),
		"optimizations":    optimizationOptions(),
		"categories":       categoryOptions(),
		"provider_types":   config.ProviderTypes,
		"display_currency": cfg.Server.DisplayCurrency,
		"usd_idr":          fx,
		"requests": map[string]any{
			"total": h.a.Px.Total.Load(), "failed": h.a.Px.Failed.Load(),
			"inflight": h.a.Px.Inflight.Load(), "rtk_saved_chars": h.a.Px.RTKSaved.Load(),
		},
	}
	var accts []upstream.AccountStatus
	accountKeys := map[string]*keyRow{} // provider -> its read-only account key
	if snap != nil {
		planCount := 0
		var plans []string
		for _, pl := range snap.Plans {
			planCount += len(pl)
			for _, p := range pl {
				plans = append(plans, p.Name)
			}
		}
		out["catalog"] = map[string]any{"models": len(snap.Models), "age_s": int(now.Sub(snap.Fetched).Seconds()), "degraded": snap.Degraded, "plans": planCount, "usd_idr": fx}
		for _, k := range h.a.Pool.Keys() {
			if k.ReadOnly() {
				row := h.keyRow(k, now)
				accountKeys[k.Provider()] = &row
			}
		}
		for _, a := range h.a.Pool.Accounts() {
			accts = append(accts, a.Status(snap, now))
		}
		out["plan_names"] = plans
	}
	out["accounts"] = accts
	out["providers"] = h.providerOptions(cfg, now)
	var keysOut []map[string]any
	for _, pc := range cfg.ProviderList() {
		row := accountKeys[pc.ID]
		keysOut = append(keysOut, map[string]any{"provider": pc.ID, "configured": row != nil, "status": row, "env": accountKeyEnv(pc)})
	}
	out["account_keys"] = keysOut
	rows := h.clientRows(cfg, now, 24*time.Hour)
	out["clients"] = rows
	out["alerts"], out["status"] = h.alerts(snap, rows, accts, now)
	jok(w, out)
}

// clientRows builds one row per configured client, with its keys and presets
// and its traffic over the window.
func (h *Handler) clientRows(cfg *config.Config, now time.Time, window time.Duration) []clientRow {
	usage := map[string]clientRow{}
	if rows, err := h.a.St.Usage("client", now.Add(-window), "", ""); err == nil {
		for _, u := range rows {
			usage[u.Key] = clientRow{Requests: u.Requests, Errors: u.Errors, Cost: u.Cost, RTKSaved: u.RTKSaved}
		}
	}
	rows := make([]clientRow, 0, len(cfg.Clients))
	for i := range cfg.Clients {
		cl := &cfg.Clients[i]
		u := usage[cl.Name]
		row := clientRow{
			Name: cl.Name, Enabled: cl.Enabled, Purpose: cl.Purpose, PurposeLabel: purposeLabel[cl.Purpose],
			KeyHint: cl.KeyHint, Note: cl.Note, Keys: h.keyRows(cl, now), Presets: h.presetRows(cl),
			Requests: u.Requests, Errors: u.Errors, Cost: u.Cost, RTKSaved: u.RTKSaved,
		}
		rows = append(rows, row)
	}
	return rows
}

// keyRow renders one key: whether its secret exists, what the probe learned and
// whether kenari is currently pausing it.
func (h *Handler) keyRow(k *upstream.Key, now time.Time) keyRow {
	st := k.Status(now)
	row := keyRow{
		Name: st.Label, Hint: keyHint(k), HasSecret: st.HasSecret, Probed: k.Probed(), Unrestricted: st.Unrestricted,
		Allowed: len(st.Learned), Blocked: len(st.Blocked), CooldownEnd: st.CooldownEnd, BreakerEnd: st.BreakerEnd,
		LastError: st.LastError, LastOK: st.LastOK, Tier: st.Tier, Capability: k.Capability(), Provider: k.Provider(),
		Clients: st.Clients,
	}
	switch {
	case !row.HasSecret:
		row.State = "no secret"
	case now.Before(row.CooldownEnd) || now.Before(row.BreakerEnd):
		row.State = "paused"
	case row.Capability != "":
		row.State = "ready"
	case !row.Probed && k.ProviderType() == "kenari":
		row.State = "unchecked"
	default:
		row.State = "ready"
	}
	return row
}

// keyHint is the last four characters of a key, which is enough to tell two
// keys apart and useless to anyone who reads it.
func keyHint(k *upstream.Key) string {
	s := k.Secret()
	if len(s) < 4 {
		return ""
	}
	return "…" + s[len(s)-4:]
}

func (h *Handler) keyRows(cl *config.Client, now time.Time) []keyRow {
	var out []keyRow
	for _, k := range h.a.Pool.Keys() {
		if k.ReadOnly() || !k.AllowsClient(cl.Name) {
			continue
		}
		out = append(out, h.keyRow(k, now))
	}
	return out
}

func (h *Handler) providerKeyRows(providerID string, now time.Time) []keyRow {
	var out []keyRow
	for _, k := range h.a.Pool.ProviderKeys(providerID) {
		out = append(out, h.keyRow(k, now))
	}
	return out
}

// presetRows summarizes every preset of a client from the live rankings.
func (h *Handler) presetRows(cl *config.Client) []presetRow {
	rk := h.a.Rt.Rankings()
	names := make([]string, 0, len(cl.Presets))
	for n := range cl.Presets {
		names = append(names, n)
	}
	sort.Slice(names, func(i, j int) bool {
		return presetOrder(cl.Presets[names[i]].Category, names[i]) < presetOrder(cl.Presets[names[j]].Category, names[j])
	})
	rows := make([]presetRow, 0, len(names))
	for _, n := range names {
		p := cl.Presets[n]
		row := presetRow{
			Name: n, Category: p.Category, Label: presetLabel(n, p.Category),
			Optimization: p.Optimization, OptimizationLabel: optimizationLabel[p.Optimization], Pool: len(p.Models),
		}
		if x := rk[rank.Key(cl.Name, n)]; x != nil {
			row.Serving, row.Rejected, row.Unranked = len(x.Candidates), len(x.Rejected), len(x.Unranked)
			if len(x.Candidates) > 0 {
				row.Top = x.Candidates[0].Model
			}
		}
		rows = append(rows, row)
	}
	return rows
}

// presetOrder sorts presets by category, in the display order of the plan, and
// by name inside a category. The preset name is the owner's own (ADR 0021), so
// the category is what decides the order, not the name.
func presetOrder(category, name string) string {
	for i, c := range config.Categories {
		if c == category {
			return fmt.Sprintf("%02d", i)
		}
	}
	return "99" + name
}

func (h *Handler) alerts(snap *catalog.Snapshot, clients []clientRow, accts []upstream.AccountStatus, now time.Time) ([]alert, string) {
	var out []alert
	add := func(level, text, client string) { out = append(out, alert{level, text, client}) }
	if snap == nil {
		add("bad", "Model catalog not loaded yet.", "")
	} else if snap.Degraded {
		add("warn", "The model catalog could not be refreshed: serving from the last known one.", "")
	}
	if len(clients) == 0 {
		add("info", "No clients yet. Add one, then give it an API key.", "")
	}
	for _, c := range clients {
		if len(c.Keys) == 0 {
			add("info", fmt.Sprintf("%s has no API key yet, so it cannot serve requests.", c.Name), c.Name)
		}
		for _, k := range c.Keys {
			switch {
			case !k.HasSecret:
				add("bad", fmt.Sprintf("%s: key %q has no key value.", c.Name, k.Name), c.Name)
			case k.State == "paused":
				add("warn", fmt.Sprintf("%s: key %q is paused after errors%s.", c.Name, k.Name, lastErr(k.LastError)), c.Name)
			}
		}
		for _, p := range c.Presets {
			switch {
			case p.Pool == 0 && p.Serving+p.Rejected+p.Unranked == 0: // free, promo and local models join the pool on their own
				add("info", fmt.Sprintf("%s: preset %q has no models picked yet.", c.Name, p.Name), c.Name)
			case p.Top == "" && len(c.Keys) > 0:
				add("warn", fmt.Sprintf("%s: preset %q has no usable model right now.", c.Name, p.Name), c.Name)
			}
		}
	}
	for _, a := range accts {
		if a.QuotaKey == "" && a.Plan != "" {
			add("info", fmt.Sprintf("%s plan usage is estimated. Add its account key (Overview, Providers) to read the real numbers.", a.Provider), "")
		}
		for name, w := range a.Windows {
			switch {
			case w.UsedFrac >= 0.97:
				add("bad", fmt.Sprintf("%s plan %s budget is %.0f%% used; plan models are paused until it resets.", a.Provider, windowName(name), w.UsedFrac*100), "")
			case w.UsedFrac >= 0.8:
				add("warn", fmt.Sprintf("%s plan %s budget is %.0f%% used.", a.Provider, windowName(name), w.UsedFrac*100), "")
			}
		}
		if a.Cooldown.After(now) {
			add("warn", fmt.Sprintf("%s is rate limiting the account; requests wait or move to other models.", a.Provider), "")
		}
		if a.FreeBlocked.After(now) {
			add("warn", fmt.Sprintf("%s: free models are paused (free quota used).", a.Provider), "")
		}
		if a.PlanBlocked.After(now) {
			add("warn", fmt.Sprintf("%s reported the plan limit; plan models are paused for a few minutes.", a.Provider), "")
		}
	}
	for _, sp := range h.a.SpendSpikes(now) {
		add("warn", app.SpikeText(sp), sp.Client)
	}
	status := "ok"
	for _, a := range out {
		if a.Level == "bad" {
			status = "bad"
		} else if a.Level == "warn" && status == "ok" {
			status = "warn"
		}
	}
	return out, status
}

func windowName(n string) string {
	switch n {
	case "five_hour":
		return "5-hour"
	case "week":
		return "weekly"
	case "month":
		return "monthly"
	}
	return n
}

func lastErr(s string) string {
	if s == "" {
		return ""
	}
	return " (" + s + ")"
}

// ---- clients ----

func newKey() string {
	b := make([]byte, 24)
	_, _ = rand.Read(b)
	return "xl-" + hex.EncodeToString(b)
}

func cloneConfig(c *config.Config) config.Config {
	next := *c
	next.Providers = make([]config.Provider, len(c.Providers))
	for i, p := range c.Providers {
		keys := make([]config.ProviderKey, len(p.Keys))
		for j, k := range p.Keys {
			k.Clients = append([]string(nil), k.Clients...)
			keys[j] = k
		}
		p.Keys = keys
		next.Providers[i] = p
	}
	next.Clients = make([]config.Client, len(c.Clients))
	for i, cl := range c.Clients {
		cl.Presets = clonePresets(cl.Presets)
		next.Clients[i] = cl
	}
	return next
}

func clonePresets(m map[string]config.Preset) map[string]config.Preset {
	out := make(map[string]config.Preset, len(m))
	for k, v := range m {
		v.Models = append([]string{}, v.Models...)
		v.Excluded = append([]string(nil), v.Excluded...)
		if v.Sticky != nil {
			v.Sticky = new(*v.Sticky)
		}
		if v.AutoAdd != nil {
			v.AutoAdd = new(*v.AutoAdd)
		}
		out[k] = v
	}
	return out
}

func findClient(cfg *config.Config, name string) *config.Client {
	for i := range cfg.Clients {
		if cfg.Clients[i].Name == name {
			return &cfg.Clients[i]
		}
	}
	return nil
}

// clients lists the clients on a GET, and creates, updates, rotates or deletes
// one on a POST.
func (h *Handler) clients(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet {
		cfg := h.a.Cfg()
		now := time.Now()
		jok(w, map[string]any{
			"clients":       h.clientRows(cfg, now, 24*time.Hour),
			"purposes":      purposeOptions(),
			"optimizations": optimizationOptions(),
			"providers":     h.providerOptions(cfg, now),
		})
		return
	}
	var in struct {
		Action   string `json:"action"` // create | update | rotate | delete
		Name     string `json:"name"`
		Purpose  string `json:"purpose"`
		Enabled  *bool  `json:"enabled"`
		Note     string `json:"note"`
		Key      string `json:"key"`      // optional provider key on create
		KeyName  string `json:"key_name"` // optional name for that key
		Provider string `json:"provider"` // provider for optional key
		KeepNote bool   `json:"keep_note"`
	}
	if r.Method != http.MethodPost || readJSON(r, &in) != nil {
		jerr(w, 400, "POST {action, name, purpose, key}")
		return
	}
	in.Name = strings.Join(strings.Fields(in.Name), "-")
	next := cloneConfig(h.a.Cfg())
	key := newKey()
	hash, hint := proxy.HashKey(key), "…"+key[len(key)-4:]
	var secretEnv, secretVal string
	switch in.Action {
	case "create":
		if in.Name == "" {
			jerr(w, 422, "a name is required")
			return
		}
		purpose := in.Purpose
		if purpose == "" {
			purpose = "general"
		}
		cl := config.Client{Name: in.Name, Enabled: true, Purpose: purpose, KeyHash: hash, KeyHint: hint, Note: in.Note, Presets: map[string]config.Preset{}}
		if k := strings.TrimSpace(in.Key); k != "" && len(next.Providers) > 0 {
			pIdx := 0
			if in.Provider != "" {
				for i, p := range next.Providers {
					if p.ID == in.Provider {
						pIdx = i
						break
					}
				}
			}
			kname := in.KeyName
			if kname == "" {
				kname = in.Name
			}
			kname = strings.Join(strings.Fields(kname), "-")
			secretEnv, secretVal = envName(next.Providers[pIdx].ID, kname), k
			next.Providers[pIdx].Keys = append(next.Providers[pIdx].Keys, config.ProviderKey{
				Name: kname, KeyEnv: secretEnv, Clients: []string{in.Name},
			})
		}
		next.Clients = append(next.Clients, cl)
	case "update":
		cl := findClient(&next, in.Name)
		if cl == nil {
			jerr(w, 404, "no such client")
			return
		}
		if in.Purpose != "" {
			cl.Purpose = in.Purpose
		}
		if in.Enabled != nil {
			cl.Enabled = *in.Enabled
		}
		if !in.KeepNote {
			cl.Note = in.Note
		}
		key = ""
	case "rotate":
		cl := findClient(&next, in.Name)
		if cl == nil {
			jerr(w, 404, "no such client")
			return
		}
		cl.KeyHash, cl.KeyHint = hash, hint
	case "delete":
		kept := next.Clients[:0:0]
		for _, c := range next.Clients {
			if c.Name == in.Name {
				continue
			}
			kept = append(kept, c)
		}
		next.Clients = kept
		for i := range next.Providers {
			for j := range next.Providers[i].Keys {
				cs := next.Providers[i].Keys[j].Clients
				if len(cs) == 0 {
					continue
				}
				filtered := cs[:0:0]
				for _, cn := range cs {
					if cn != in.Name {
						filtered = append(filtered, cn)
					}
				}
				next.Providers[i].Keys[j].Clients = filtered
			}
		}
		key = ""
	default:
		jerr(w, 400, "action must be create, update, rotate or delete")
		return
	}
	if err := config.Normalize(&next); err != nil {
		jerr(w, 422, err.Error())
		return
	}
	// The secret is written before the config that references it, so a key in
	// the config always has a value behind it.
	if secretEnv != "" {
		if err := config.SetSecret(next.Server.SecretsFile, secretEnv, secretVal); err != nil {
			jerr(w, 422, err.Error())
			return
		}
	}
	if err := h.a.Apply(&next); err != nil {
		if secretEnv != "" {
			_ = config.DeleteSecret(next.Server.SecretsFile, secretEnv)
		}
		jerr(w, 422, err.Error())
		return
	}
	jok(w, map[string]any{"ok": true, "key": key, "computed_at": h.a.Rt.Computed()})
}

// ---- provider keys ----

var nonEnv = regexp.MustCompile(`[^A-Z0-9]+`)

// envName builds a unique secret env var name for a provider key.
func envName(provider, key string) string {
	prefix := strings.Trim(nonEnv.ReplaceAllString(strings.ToUpper(provider), "_"), "_")
	if prefix == "" {
		prefix = "PROVIDER"
	}
	return prefix + "_KEY_" + strings.Trim(nonEnv.ReplaceAllString(strings.ToUpper(key), "_"), "_")
}

// providerOption is one upstream provider as the panel lists it.
type providerOption struct {
	ID      string   `json:"id"`
	Type    string   `json:"type"`
	BaseURL string   `json:"base_url"`
	Models  int      `json:"models"`
	Keys    int      `json:"keys"`
	KeyRows []keyRow `json:"key_rows"`
}

func (h *Handler) providerOptions(cfg *config.Config, now time.Time) []providerOption {
	var out []providerOption
	idx := map[string]int{}
	for _, pc := range cfg.ProviderList() {
		idx[pc.ID] = len(out)
		krows := h.providerKeyRows(pc.ID, now)
		if krows == nil {
			krows = []keyRow{}
		}
		out = append(out, providerOption{ID: pc.ID, Type: pc.Type, BaseURL: pc.BaseURL, Keys: len(pc.Keys), KeyRows: krows})
	}
	if snap := h.a.Cat.Snapshot(); snap != nil {
		for _, m := range snap.Models {
			if i, ok := idx[m.ProviderID()]; ok && !m.IsLocal() {
				out[i].Models++
			}
		}
	}
	return out
}

func (h *Handler) keys(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Provider   string   `json:"provider"`
		Client     string   `json:"client"` // optional legacy/convenience: scopes key to [client]
		Clients    []string `json:"clients"`
		Capability string   `json:"capability"`
		Action     string   `json:"action"` // add | remove | replace | rename | scope
		Name       string   `json:"name"`
		New        string   `json:"new_name"`
		Key        string   `json:"key"`
	}
	if r.Method != http.MethodPost || readJSON(r, &in) != nil {
		jerr(w, 400, "POST {provider, action, name, key}")
		return
	}
	in.Name, in.Key = strings.Join(strings.Fields(in.Name), "-"), strings.TrimSpace(in.Key)
	in.New = strings.Join(strings.Fields(in.New), "-")
	next := cloneConfig(h.a.Cfg())
	pIdx := -1
	if in.Provider != "" {
		for i, p := range next.Providers {
			if p.ID == in.Provider {
				pIdx = i
				break
			}
		}
	} else if len(next.Providers) > 0 {
		pIdx = 0
	}
	if pIdx < 0 {
		jerr(w, 404, "no such provider")
		return
	}
	prov := &next.Providers[pIdx]
	switch in.Action {
	case "add":
		if in.Name == "" || in.Key == "" {
			jerr(w, 422, "a name and the key are required")
			return
		}
		clients := in.Clients
		if len(clients) == 0 && in.Client != "" {
			clients = []string{in.Client}
		}
		env := envName(prov.ID, in.Name)
		prov.Keys = append(prov.Keys, config.ProviderKey{Name: in.Name, KeyEnv: env, Capability: in.Capability, Clients: clients})
		if err := config.Normalize(&next); err != nil {
			jerr(w, 422, err.Error())
			return
		}
		if err := config.SetSecret(next.Server.SecretsFile, env, in.Key); err != nil {
			jerr(w, 422, err.Error())
			return
		}
	case "rename":
		if in.New == "" {
			jerr(w, 422, "a new name is required")
			return
		}
		for _, k := range prov.Keys {
			if k.Name == in.New {
				jerr(w, 422, fmt.Sprintf("provider %q already has a key named %q", prov.ID, in.New))
				return
			}
		}
		found := false
		for i := range prov.Keys {
			if prov.Keys[i].Name != in.Name {
				continue
			}
			found = true
			old := prov.Keys[i].KeyEnv
			env := envName(prov.ID, in.New)
			if secret, ok := h.a.Secrets()[old]; ok {
				if err := config.SetSecret(next.Server.SecretsFile, env, secret); err != nil {
					jerr(w, 422, err.Error())
					return
				}
			}
			_ = config.DeleteSecret(next.Server.SecretsFile, old)
			prov.Keys[i].Name, prov.Keys[i].KeyEnv = in.New, env
		}
		if !found {
			jerr(w, 404, "no such key")
			return
		}
	case "replace":
		for _, k := range prov.Keys {
			if k.Name == in.Name && in.Key != "" {
				if err := h.a.SetSecret(k.KeyEnv, in.Key); err != nil {
					jerr(w, 422, err.Error())
					return
				}
				jok(w, map[string]any{"ok": true, "computed_at": h.a.Rt.Computed()})
				return
			}
		}
		jerr(w, 404, "no such key")
		return
	case "scope":
		found := false
		for i := range prov.Keys {
			if prov.Keys[i].Name == in.Name {
				prov.Keys[i].Clients = in.Clients
				found = true
				break
			}
		}
		if !found {
			jerr(w, 404, "no such key")
			return
		}
	case "remove":
		kept := prov.Keys[:0:0]
		for _, k := range prov.Keys {
			if k.Name == in.Name {
				_ = config.DeleteSecret(next.Server.SecretsFile, k.KeyEnv)
				continue
			}
			kept = append(kept, k)
		}
		prov.Keys = kept
	default:
		jerr(w, 400, "action must be add, remove, replace, rename or scope")
		return
	}
	if err := h.a.Apply(&next); err != nil {
		jerr(w, 422, err.Error())
		return
	}
	jok(w, map[string]any{"ok": true, "computed_at": h.a.Rt.Computed()})
}

// accountKeyEnv is the secret name of a provider's optional read-only account key.
func accountKeyEnv(pc config.Provider) string {
	if pc.AccountKeyEnv != "" {
		return pc.AccountKeyEnv
	}
	return strings.Trim(nonEnv.ReplaceAllString(strings.ToUpper(pc.ID), "_"), "_") + "_ACCOUNT_KEY"
}

// accountKey stores or removes a provider's optional read-only account key.
func (h *Handler) accountKey(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Key      string
		Provider string
	}
	if r.Method != http.MethodPost || readJSON(r, &in) != nil {
		jerr(w, 400, "POST {key, provider}")
		return
	}
	cfg := h.a.Cfg()
	next := cloneConfig(cfg)
	pc, ok := next.Provider(in.Provider)
	if !ok {
		jerr(w, 404, "no such provider")
		return
	}
	env := accountKeyEnv(pc)
	for i := range next.Providers {
		if next.Providers[i].ID == pc.ID {
			next.Providers[i].AccountKeyEnv = env
		}
	}
	if k := strings.TrimSpace(in.Key); k != "" {
		if err := config.SetSecret(next.Server.SecretsFile, env, k); err != nil {
			jerr(w, 422, err.Error())
			return
		}
	} else if err := config.DeleteSecret(next.Server.SecretsFile, env); err != nil {
		jerr(w, 422, err.Error())
		return
	}
	if err := h.a.Apply(&next); err != nil {
		jerr(w, 422, err.Error())
		return
	}
	jok(w, map[string]any{"ok": true})
}

// providers adds, edits and removes any configured provider.
func (h *Handler) providers(w http.ResponseWriter, r *http.Request) {
	now := time.Now()
	if r.Method == http.MethodGet {
		jok(w, map[string]any{"providers": h.providerOptions(h.a.Cfg(), now), "types": config.ProviderTypes})
		return
	}
	var in struct {
		Action  string `json:"action"` // add | update | remove
		ID      string `json:"id"`
		Type    string `json:"type"`
		BaseURL string `json:"base_url"`
	}
	if r.Method != http.MethodPost || readJSON(r, &in) != nil {
		jerr(w, 400, "POST {action, id, type, base_url}")
		return
	}
	in.ID = strings.ToLower(strings.TrimSpace(in.ID))
	in.Type = strings.ToLower(strings.TrimSpace(in.Type))
	in.BaseURL = strings.TrimSpace(in.BaseURL)
	next := cloneConfig(h.a.Cfg())
	idx := -1
	for i, p := range next.Providers {
		if p.ID == in.ID {
			idx = i
		}
	}
	switch in.Action {
	case "add":
		if idx >= 0 {
			jerr(w, 422, fmt.Sprintf("provider %q already exists", in.ID))
			return
		}
		if in.Type == "" {
			in.Type = "openai"
		}
		if in.BaseURL == "" {
			in.BaseURL = config.DefaultBaseURL(in.Type)
		}
		next.Providers = append(next.Providers, config.Provider{ID: in.ID, Type: in.Type, BaseURL: in.BaseURL})
	case "update":
		if idx < 0 {
			jerr(w, 404, "no such provider")
			return
		}
		if in.Type != "" {
			next.Providers[idx].Type = in.Type
		}
		if in.BaseURL != "" {
			next.Providers[idx].BaseURL = in.BaseURL
		}
	case "remove":
		if idx < 0 {
			jerr(w, 404, "no such provider")
			return
		}
		if len(next.Providers[idx].Keys) > 0 {
			jerr(w, 422, fmt.Sprintf("provider %q still has %d key(s); remove its keys first", in.ID, len(next.Providers[idx].Keys)))
			return
		}
		for _, cl := range next.Clients {
			for name, p := range cl.Presets {
				for _, m := range p.Models {
					if strings.HasPrefix(m, in.ID+"/") {
						jerr(w, 422, fmt.Sprintf("client %q preset %q still lists %s; untick it first", cl.Name, name, m))
						return
					}
				}
			}
		}
		if env := next.Providers[idx].AccountKeyEnv; env != "" {
			_ = config.DeleteSecret(next.Server.SecretsFile, env)
		}
		next.Providers = append(next.Providers[:idx:idx], next.Providers[idx+1:]...)
	default:
		jerr(w, 400, "action must be add, update or remove")
		return
	}
	if err := config.Normalize(&next); err != nil {
		jerr(w, 422, err.Error())
		return
	}
	if err := h.a.Apply(&next); err != nil {
		jerr(w, 422, err.Error())
		return
	}
	go func() { _ = h.a.Cat.Refresh(context.Background()) }()
	jok(w, map[string]any{"ok": true, "providers": h.providerOptions(&next, now)})
}

// ---- one client: the whole page in one payload ----

// clientView is the stored client without anything secret: no key hash, no key values.
type clientView struct {
	Name    string `json:"name"`
	Enabled bool   `json:"enabled"`
	Purpose string `json:"purpose"`
	KeyHint string `json:"key_hint"`
	Note    string `json:"note"`
}

// presetView is one preset with its live ranking and its eviction state.
type presetView struct {
	Name              string   `json:"name"`
	Category          string   `json:"category"`
	Label             string   `json:"label"`
	Optimization      string   `json:"optimization"`
	OptimizationLabel string   `json:"optimization_label"`
	Models            []string `json:"models"`
	AutoModels        []string `json:"auto_models"` // free and promo models xellter added on its own
	// FreeModels is every free or promo model xellter would add to this preset, including the ones the owner
	// also ticked by hand: unticking one of those must be recorded in Excluded, or it comes straight back.
	FreeModels []string `json:"free_models"`
	// ExcludedModels are free or promo models xellter would add but the owner unticked (ADR 0035).
	ExcludedModels []string `json:"excluded_models"`
	Excluded       []string `json:"excluded"` // the whole saved list, what the panel sends back
	AutoAdd        bool     `json:"auto_add"` // free and discounted models join the pool on their own
	Sticky         bool     `json:"sticky"`   // a session keeps one model for its whole life
	// DailyCapIDR is the most the preset may spend in a day, in rupiah; 0 is no limit (ADR 0043). SpentTodayIDR is
	// what it has spent since midnight.
	DailyCapUSD   float64              `json:"daily_cap_usd"`
	SpentTodayUSD float64              `json:"spent_today_usd"`
	Ranking       *rank.Ranking        `json:"ranking"`
	Evictions     map[string]time.Time `json:"evictions"`
	OutOfService  []route.Out          `json:"out_of_service"` // the same models, with the reason each is out
	// Stats is how each model did in this preset over the last 24 hours; History is who was taken out and why.
	Stats   map[string]*store.PresetModelStat `json:"stats"`
	History []store.ModelEvent                `json:"history"`
}

func (h *Handler) clientDetail(w http.ResponseWriter, r *http.Request) {
	name := r.URL.Query().Get("name")
	cfg := h.a.Cfg()
	cl := findClient(cfg, name)
	if cl == nil {
		jerr(w, 404, "no such client")
		return
	}
	now := time.Now()
	rows := h.clientRows(cfg, now, 24*time.Hour)
	var row clientRow
	for _, x := range rows {
		if x.Name == name {
			row = x
		}
	}
	rk := h.a.Rt.Rankings()
	names := make([]string, 0, len(cl.Presets))
	for n := range cl.Presets {
		names = append(names, n)
	}
	sort.Slice(names, func(i, j int) bool {
		return presetOrder(cl.Presets[names[i]].Category, names[i]) < presetOrder(cl.Presets[names[j]].Category, names[j])
	})
	presets := make([]presetView, 0, len(names))
	for _, n := range names {
		p := cl.Presets[n]
		own := map[string]bool{}
		for _, id := range p.Models {
			own[id] = true
		}
		skip := map[string]bool{}
		for _, id := range p.Excluded {
			skip[id] = true
		}
		auto, excluded, free := []string{}, []string{}, []string{}
		for _, id := range rank.AutoPool(cfg, h.a.Cat.Snapshot(), h.a.Pool, cl, p.Category, now) {
			free = append(free, id)
			switch {
			case own[id]:
			case skip[id]:
				excluded = append(excluded, id)
			case !p.IsAutoAdd():
			default:
				auto = append(auto, id)
			}
		}
		presets = append(presets, presetView{
			Name: n, Category: p.Category, Label: presetLabel(n, p.Category),
			Optimization: p.Optimization, OptimizationLabel: optimizationLabel[p.Optimization],
			Models: append([]string{}, p.Models...), AutoModels: auto, FreeModels: free, ExcludedModels: excluded, Excluded: append([]string{}, p.Excluded...), Sticky: p.IsSticky(), AutoAdd: p.IsAutoAdd(),
			DailyCapUSD: p.DailyCapUSD, SpentTodayUSD: h.a.Px.PresetSpentToday(cl.Name, n),
			Ranking:      rk[rank.Key(cl.Name, n)],
			Evictions:    h.a.Rt.Evictions(cl.Name, n, now),
			OutOfService: h.a.Rt.OutOfService(cl.Name, n, now),
			Stats:        h.a.St.PresetStats(cl.Name, n, now.Add(-24*time.Hour)),
			History:      h.a.St.ModelEvents(cl.Name, n, 30),
		})
	}
	jok(w, map[string]any{
		"client":        clientView{Name: cl.Name, Enabled: cl.Enabled, Purpose: cl.Purpose, KeyHint: cl.KeyHint, Note: cl.Note},
		"row":           row,
		"keys":          h.keyRows(cl, now),
		"presets":       presets,
		"purposes":      purposeOptions(),
		"optimizations": optimizationOptions(),
		"categories":    categoryOptions(),
		"providers":     h.providerOptions(cfg, now),
		"computed_at":   h.a.Rt.Computed(),
		"routing":       cfg.Routing,
	})
}

// ---- presets ----

func (h *Handler) presets(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Client       string    `json:"client"`
		Action       string    `json:"action"` // save | delete | rename
		Preset       string    `json:"preset"`
		NewName      string    `json:"new_name"`
		Category     string    `json:"category"`
		Optimization string    `json:"optimization"`
		Models       []string  `json:"models"`
		Sticky       *bool     `json:"sticky"`        // absent keeps what the preset has
		AutoAdd      *bool     `json:"auto_add"`      // absent keeps what the preset has
		Excluded     *[]string `json:"excluded"`      // absent keeps what the preset has
		DailyCapUSD  *float64  `json:"daily_cap_usd"` // absent keeps what the preset has; 0 removes the cap
	}
	if r.Method != http.MethodPost || readJSON(r, &in) != nil {
		jerr(w, 400, "POST {client, action, preset, category, optimization, models, sticky}")
		return
	}
	next := cloneConfig(h.a.Cfg())
	cl := findClient(&next, in.Client)
	if cl == nil {
		jerr(w, 404, "no such client")
		return
	}
	name := strings.TrimSpace(in.Preset)
	if name == "" {
		jerr(w, 422, "send a preset name")
		return
	}
	switch in.Action {
	case "save":
		category := in.Category
		if category == "" {
			// A preset written before presets could be renamed carries its category in its name.
			category = config.CategoryOfPreset(name)
		}
		if category == "" {
			jerr(w, 422, fmt.Sprintf("%q has no category; send one of %v", name, config.Categories))
			return
		}
		// A name is one preset (ADR 0045): saving over an existing one edits it, it never turns it into another kind.
		if old, ok := cl.Presets[name]; ok && old.Category != "" && old.Category != category {
			jerr(w, 409, fmt.Sprintf("this client already has a %s preset named %q", old.Category, name))
			return
		}
		opt := in.Optimization
		if opt == "" {
			opt = "balanced"
		}
		models := make([]string, 0, len(in.Models))
		seen := map[string]bool{}
		for _, m := range in.Models {
			m = strings.TrimSpace(m)
			if m == "" || seen[m] {
				continue
			}
			seen[m] = true
			models = append(models, m)
		}
		sticky := cl.Presets[name].Sticky
		if in.Sticky != nil {
			sticky = new(*in.Sticky)
		}
		autoAdd := cl.Presets[name].AutoAdd
		if in.AutoAdd != nil {
			autoAdd = new(*in.AutoAdd)
		}
		excluded := cl.Presets[name].Excluded
		if in.Excluded != nil {
			excluded = *in.Excluded
		}
		// A model the owner ticked is in the pool; it cannot also be kept out of it.
		kept := []string{}
		for _, m := range excluded {
			m = strings.TrimSpace(m)
			if m != "" && !seen[m] && !slices.Contains(kept, m) {
				kept = append(kept, m)
			}
		}
		if len(kept) == 0 {
			kept = nil
		}
		dailyCap := cl.Presets[name].DailyCapUSD
		if in.DailyCapUSD != nil {
			dailyCap = *in.DailyCapUSD
		}
		cl.Presets[name] = config.Preset{Category: category, Optimization: opt, Models: models, Excluded: kept, Sticky: sticky, AutoAdd: autoAdd, DailyCapUSD: dailyCap}
	case "rename":
		newName := strings.TrimSpace(in.NewName)
		if newName == "" {
			jerr(w, 422, "send the new preset name")
			return
		}
		old, ok := cl.Presets[name]
		if !ok {
			jerr(w, 404, "no such preset")
			return
		}
		if _, taken := cl.Presets[newName]; taken {
			jerr(w, 409, fmt.Sprintf("this client already has a preset named %q", newName))
			return
		}
		// The preset keeps its category, its optimization and its pool: only the name the
		// client asks for changes (ADR 0021).
		delete(cl.Presets, name)
		cl.Presets[newName] = old
	case "delete":
		if _, ok := cl.Presets[name]; !ok {
			jerr(w, 404, "no such preset")
			return
		}
		delete(cl.Presets, name)
	default:
		jerr(w, 400, "action must be save, rename or delete")
		return
	}
	if err := h.a.Apply(&next); err != nil {
		jerr(w, 422, err.Error())
		return
	}
	jok(w, map[string]any{"ok": true, "computed_at": h.a.Rt.Computed()})
}

// ---- ranking ----

func (h *Handler) ranking(w http.ResponseWriter, r *http.Request) {
	client, preset := r.URL.Query().Get("client"), r.URL.Query().Get("preset")
	rk := h.a.Rt.Rankings()
	if preset != "" {
		if x := rk[rank.Key(client, preset)]; x != nil {
			jok(w, x)
			return
		}
		jerr(w, 404, "no such preset")
		return
	}
	out := map[string]*rank.Ranking{}
	for _, v := range rk {
		if v.Client == client {
			out[v.Preset] = v
		}
	}
	jok(w, map[string]any{"computed_at": h.a.Rt.Computed(), "presets": out})
}

// ---- the model picker's catalog ----

// catalogRow is one model as the picker shows it: the exact fields requirement 9
// asks for, in the client's own billing terms.
type catalogRow struct {
	ID            string         `json:"id"`
	Owner         string         `json:"owner"` // vendor family
	Endpoint      string         `json:"endpoint"`
	Context       int            `json:"context"`
	Modalities    string         `json:"modalities"`
	ToolCall      bool           `json:"tool_call"`
	Free          bool           `json:"free"`
	Billing       string         `json:"billing"` // free | plan | balance
	Callable      bool           `json:"callable"`
	InUSD         float64        `json:"in_usd"`
	OutUSD        float64        `json:"out_usd"`
	CacheReadUSD  float64        `json:"cache_read_usd"`
	CacheWriteUSD float64        `json:"cache_write_usd"`
	HasCacheWrite bool           `json:"has_cache_write"`
	Lines         []catalog.Line `json:"lines,omitempty"`
	RefCostUSD    float64        `json:"ref_cost_usd"`
	RefCostKnown  bool           `json:"ref_cost_known"`
	PromoOff      float64        `json:"promo_off"`
	PromoEnds     *time.Time     `json:"promo_ends,omitempty"`
	SunsetAt      *time.Time     `json:"sunset_at,omitempty"`
	Subscriber    bool           `json:"subscriber_only"`
	Provider      string         `json:"provider"`
	MixCostUSD    float64        `json:"mix_cost_usd"`
	MixCostKnown  bool           `json:"mix_cost_known"`
	// Reasoning says the model thinks before it answers. EffortLevels are the efforts the catalog publishes for
	// it, EffortToggle that its reasoning can be switched off, and EffortRefused the efforts this gateway has
	// seen it answer HTTP 400 to (ADR 0026). The catalog does not predict behaviour, so all three are hints.
	Reasoning     bool     `json:"reasoning"`
	EffortLevels  []string `json:"effort_levels,omitempty"`
	EffortToggle  bool     `json:"effort_toggle,omitempty"`
	EffortRefused []string `json:"effort_refused,omitempty"`
}

func (h *Handler) catalogModels(w http.ResponseWriter, r *http.Request) {
	snap := h.a.Cat.Snapshot()
	now := time.Now()
	q := r.URL.Query()
	category := q.Get("category")
	if category == "" {
		category = q.Get("modality") // the old name, still understood
	}
	var cl *config.Client
	if name := q.Get("client"); name != "" {
		cl = findClient(h.a.Cfg(), name)
	}
	out := map[string]any{"category": category, "client": q.Get("client"), "models": []catalogRow{}, "providers": h.providerOptions(h.a.Cfg(), now)}
	if snap == nil {
		jok(w, out)
		return
	}
	var mix rank.Mix
	if cl != nil && (category == "chat" || category == "systemone") {
		mix = h.clientMix(cl.Name, now)
		out["mix"] = mixView(mix)
	}
	refused := map[string][]string{}
	for _, f := range h.a.Rt.Efforts().All() {
		refused[f.Model] = append(refused[f.Model], f.Level)
	}
	rows := make([]catalogRow, 0, len(snap.Models))
	for _, id := range snap.IDs() {
		m := snap.Models[id]
		if category != "" && !catalogCategory(m, category) {
			continue
		}
		row := catalogRow{
			ID: id, Owner: m.Owner, Endpoint: m.Endpoint, Context: m.Context, Modalities: modalitiesOf(m),
			ToolCall: m.ToolCall, Free: m.Free, Billing: rank.BillingBalance, Callable: cl == nil,
			InUSD: m.InUSD, OutUSD: m.OutUSD, CacheReadUSD: m.CachedUSD, CacheWriteUSD: m.CacheWriteUSD,
			HasCacheWrite: m.CacheWriteUSD > 0, Lines: m.Lines, SunsetAt: m.SunsetAt, Subscriber: m.Subscriber,
			Reasoning: m.Reasoning, EffortLevels: m.EffortLevels, EffortToggle: m.EffortToggle,
			EffortRefused: sortedLevels(refused[id]), Provider: providerOf(m),
		}
		if cl != nil {
			row.Billing, row.Callable = h.billingOf(cl, m, snap, now)
		} else if m.Free {
			row.Billing = rank.BillingFree
		}
		if m.PromoActive(now, 0) {
			row.PromoOff, row.PromoEnds = m.Promo.PercentOff, &m.Promo.EndsAt
		}
		row.RefCostUSD, row.RefCostKnown = rank.RefCost(m, categoryOrEndpoint(category, m), now)
		row.MixCostUSD, row.MixCostKnown = rank.MixCost(m, mix, now)
		rows = append(rows, row)
	}
	out["models"] = rows
	jok(w, out)
}

// catalogCategory reports whether a model can serve a preset category.
func catalogCategory(m *catalog.Model, category string) bool {
	return m.Endpoint == category
}

// categoryOrEndpoint falls back to the model's own endpoint when no category
// was asked for, so the reference price is always the right profile.
func categoryOrEndpoint(category string, m *catalog.Model) string {
	if category != "" {
		return category
	}
	return m.Endpoint
}

// billingOf reports how this client pays for the model, and whether any of its
// keys may call it at all.
func (h *Handler) billingOf(cl *config.Client, m *catalog.Model, snap *catalog.Snapshot, now time.Time) (string, bool) {
	if m.IsLocal() { // free, and needs no key (ADR 0033)
		return rank.BillingFree, true
	}
	usable, plan := false, false
	for _, k := range h.a.Pool.ClientKeys(cl.Name) {
		if !k.Offers(m) {
			continue
		}
		usable = true
		if !m.Free && k.Covered(m, snap, now) {
			plan = true
		}
	}
	switch {
	case !usable:
		return rank.BillingBalance, false
	case m.Free:
		return rank.BillingFree, true
	case plan:
		return rank.BillingPlan, true
	}
	return rank.BillingBalance, true
}

// modalitiesOf is the short modality line the picker shows ("text+image").
func modalitiesOf(m *catalog.Model) string {
	if m.Endpoint != "chat" && m.Endpoint != "systemone" {
		return m.Endpoint
	}
	if m.Vision {
		return "text+image"
	}
	return "text"
}

// sortedLevels orders efforts from weakest to strongest, the order a client thinks of them in.
func sortedLevels(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	var out []string
	for _, l := range effort.Levels {
		for _, v := range in {
			if v == string(l) {
				out = append(out, v)
			}
		}
	}
	return out
}

// providerOf names the provider of a model for the panel; a model on this machine belongs to none.
func providerOf(m *catalog.Model) string {
	if m.IsLocal() {
		return "local"
	}
	return m.ProviderID()
}

// clientMix is the client's answered chat requests over the last 7 days, summed.
func (h *Handler) clientMix(client string, now time.Time) rank.Mix {
	n, in, cached, out, err := h.a.St.TokenMix(client, now.Add(-7*24*time.Hour))
	if err != nil {
		return rank.Mix{}
	}
	return rank.Mix{Requests: n, InTok: in, CachedTok: cached, OutTok: out}
}

// mixView is the mix as the picker shows it: averages per request and the cached share of the input.
func mixView(x rank.Mix) map[string]any {
	out := map[string]any{"known": x.Known(), "requests": x.Requests}
	if x.Requests > 0 {
		out["avg_in_tok"] = float64(x.InTok) / float64(x.Requests)
		out["avg_out_tok"] = float64(x.OutTok) / float64(x.Requests)
	}
	if x.InTok > 0 {
		out["cached_share"] = float64(x.CachedTok) / float64(x.InTok)
	}
	return out
}
