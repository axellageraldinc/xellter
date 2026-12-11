package admin

import (
	"net/http"
	"sort"
	"strconv"
	"time"

	"github.com/axellageraldinc/xellter/internal/config"
	"github.com/axellageraldinc/xellter/internal/rank"
)

// dailyCapWarnFrac is the fraction of a preset's daily cap at which the Usage
// page warns that the preset is approaching its cap.
const dailyCapWarnFrac = 0.8

// dailyCapStatus describes how close one client preset is to its daily cap today.
type dailyCapStatus struct {
	Client        string  `json:"client"`
	Preset        string  `json:"preset"`
	SpentTodayUSD float64 `json:"spent_today_usd"`
	DailyCapUSD   float64 `json:"daily_cap_usd"`
	Pct           float64 `json:"pct"`
	Status        string  `json:"status"` // "ok" | "approaching" | "reached"
}

// The Usage page drills down one level at a time: every client, then the
// presets of one client, then the models of one preset. Every level is the same
// shape, so the panel renders one table and one set of totals for all three.
//
// GET /api/usage/drill?window=24h&client=&name=
//
//	{
//	  "window": "24h", "since": "...", "client": "", "name": "",
//	  "level": "client" | "name" | "model",
//	  "totals": usageTotals,
//	  "rows": [{ "key", "label", "client", "name", "model", "billing", "billing_label",
//	             "requests", "errors", "in_tok", "out_tok", "cached_tok", "rtk_saved", "cost_usd" }],
//	  "calls": [{ "ts", "client", "name", "model", "ok", "status", "in_tok", "out_tok",
//	             "cached_tok", "rtk_saved", "cost_usd" }],   // newest 100 of this level
//	  "compare": [{ "id", "found", "in_usd", "out_usd", "cached_usd" }],  // ?compare=a,b overrides usage.compare_models
//	  "series": [UsageRow...]   // hourly buckets, for the chart
//	}

// usageTotals is the sum of the rows on one level.
type usageTotals struct {
	Requests int      `json:"requests"`
	Errors   int      `json:"errors"`
	InTok    int64    `json:"in_tok"`
	OutTok   int64    `json:"out_tok"`
	Cached   int64    `json:"cached_tok"`
	RTKSaved int64    `json:"rtk_saved"`
	Cost     float64  `json:"cost_usd"`
	Savings  []saving `json:"savings,omitempty"`
}

// usageRow is one line of the drill-down.
type usageRow struct {
	Key          string   `json:"key"`
	Label        string   `json:"label"`
	Client       string   `json:"client,omitempty"`
	Preset       string   `json:"preset,omitempty"`
	Model        string   `json:"model,omitempty"`
	Billing      string   `json:"billing,omitempty"`
	BillingLabel string   `json:"billing_label,omitempty"`
	Requests     int      `json:"requests"`
	Errors       int      `json:"errors"`
	InTok        int64    `json:"in_tok"`
	OutTok       int64    `json:"out_tok"`
	Cached       int64    `json:"cached_tok"`
	RTKSaved     int64    `json:"rtk_saved"`
	Cost         float64  `json:"cost_usd"`
	P99MS        int      `json:"p99_latency_ms"`
	Savings      []saving `json:"savings,omitempty"`
	// Removed marks a client that is no longer in the configuration: its old
	// traffic is still in the log, but it is not a client any more.
	Removed bool `json:"removed,omitempty"`
	// Daily cap status for this row today (preset rows carry the cap and spend;
	// client rows carry the worst status across their capped presets).
	DailyCapUSD   float64 `json:"daily_cap_usd,omitempty"`
	SpentTodayUSD float64 `json:"spent_today_usd,omitempty"`
	CapStatus     string  `json:"cap_status,omitempty"`
}

// drillWindow reads the window query parameter. The page offers 24 h and 30 d;
// any whole number of hours is accepted so a link can carry its own window.
func drillWindow(q string, now time.Time) (string, time.Duration, bool) {
	switch q {
	case "", "24h":
		return "24h", 24 * time.Hour, true
	case "30d":
		return "30d", 30 * 24 * time.Hour, true
	}
	if h, err := strconv.Atoi(q); err == nil && h > 0 && h <= 24*90 {
		return q + "h", time.Duration(h) * time.Hour, true
	}
	return "", 0, false
}

func (h *Handler) usageDrill(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	now := time.Now()
	window, span, ok := drillWindow(q.Get("window"), now)
	if !ok {
		jerr(w, 400, "window must be 24h or 30d")
		return
	}
	client, preset := q.Get("client"), q.Get("preset")
	if client != "" && findClient(h.a.Cfg(), client) == nil {
		jerr(w, 404, "no such client")
		return
	}
	since := now.Add(-span)
	// The chart buckets come from the same window but are rounded to whole
	// buckets, so a partial hour never looks like a full one.
	unit := "hour"
	if span > 72*time.Hour {
		unit = "day"
	}
	series, err := h.a.St.Usage(unit, ceilTo(since, map[string]time.Duration{"hour": time.Hour, "day": 24 * time.Hour}[unit]), client, preset)
	if err != nil {
		jerr(w, 500, "cannot read the request log")
		return
	}
	out := map[string]any{
		"window": window, "since": since, "client": client, "preset": preset,
		"series": series,
	}
	// X search is a service, not a model: it gets its own summary beside the tables.
	if sr, err := h.a.St.Search(since, client); err == nil && sr.Calls > 0 {
		out["search"] = sr
	}
	cfg := h.a.Cfg()
	if caps := h.dailyCaps(cfg, client, preset); len(caps) > 0 {
		out["daily_caps"] = caps
	}
	var rows []usageRow
	switch {
	case preset != "":
		// the models inside one preset
		raw, err := h.a.St.Usage("preset_model", since, client, preset)
		if err != nil {
			jerr(w, 500, "cannot read the request log")
			return
		}
		// The log groups by preset and model, not by billing class, so the class
		// comes from the live ranking: it is what this client pays for the model
		// right now, which is what the column means.
		billing := h.modelBilling(client, preset)
		for _, u := range raw {
			b := u.Billing
			if b == "" {
				b = billing[u.Model]
			}
			if b == "" {
				// a local model is always free, whether or not the ranking still holds it (ADR 0033)
				if snap := h.a.Cat.Snapshot(); snap != nil && snap.Models[u.Model].IsLocal() {
					b = rank.BillingFree
				}
			}
			rows = append(rows, usageRow{
				Key: u.Model, Label: u.Model, Client: client, Preset: u.Preset, Model: u.Model,
				Billing: b, BillingLabel: billingLabel(b),
				Requests: u.Requests, Errors: u.Errors, InTok: u.InTok, OutTok: u.OutTok,
				Cached: u.Cached, RTKSaved: u.RTKSaved, Cost: u.Cost, P99MS: u.P99Lat,
			})
		}
		out["level"] = "model"
	case client != "":
		// the presets of one client
		raw, err := h.a.St.Usage("preset", since, client, "")
		if err != nil {
			jerr(w, 500, "cannot read the request log")
			return
		}
		cl := findClient(cfg, client)
		known := map[string]bool{}
		if cl != nil {
			for name := range cl.Names {
				known[name] = true
			}
		}
		for _, u := range raw {
			row := usageRow{
				Key: u.Preset, Label: u.Preset, Client: client, Preset: u.Preset,
				Requests: u.Requests, Errors: u.Errors, InTok: u.InTok, OutTok: u.OutTok,
				Cached: u.Cached, RTKSaved: u.RTKSaved, Cost: u.Cost, P99MS: u.P99Lat,
			}
			h.applyPresetCap(&row, cl)
			rows = append(rows, row)
			delete(known, u.Preset)
		}
		// a preset with no traffic still belongs on the page: zero, not missing
		for name := range known {
			row := usageRow{Key: name, Label: name, Client: client, Preset: name}
			h.applyPresetCap(&row, cl)
			rows = append(rows, row)
		}
		out["level"] = "preset"
	default:
		// every client
		raw, err := h.a.St.Usage("client", since, "", "")
		if err != nil {
			jerr(w, 500, "cannot read the request log")
			return
		}
		known := map[string]bool{}
		clientCap := map[string]string{}
		for _, cl := range cfg.Clients {
			known[cl.Name] = true
			clientCap[cl.Name] = h.worstClientCapStatus(&cl)
		}
		seen := map[string]bool{}
		for _, u := range raw {
			row := usageRow{
				Key: u.Client, Label: u.Client, Client: u.Client,
				Requests: u.Requests, Errors: u.Errors, InTok: u.InTok, OutTok: u.OutTok,
				Cached: u.Cached, RTKSaved: u.RTKSaved, Cost: u.Cost, P99MS: u.P99Lat,
				CapStatus: clientCap[u.Client],
			}
			// The log keeps the name the client had when the request was served. A client
			// that was renamed or deleted leaves its old traffic behind, and that
			// traffic is not a client any more: it is marked, not listed as one.
			if !known[u.Client] {
				row.Removed = true
			}
			rows = append(rows, row)
			seen[u.Client] = true
		}
		for _, cl := range cfg.Clients {
			if !seen[cl.Name] {
				rows = append(rows, usageRow{Key: cl.Name, Label: cl.Name, Client: cl.Name, CapStatus: clientCap[cl.Name]})
			}
		}
		out["level"] = "client"
	}
	sort.SliceStable(rows, func(i, j int) bool {
		if rows[i].Requests != rows[j].Requests {
			return rows[i].Requests > rows[j].Requests
		}
		return rows[i].Key < rows[j].Key
	})
	// Estimated saved cost: each row, and the totals, against the models being compared (savings.go).
	cmp := savingModels(h.a.Cat.Snapshot(), compareList(q.Get("compare"), h.a.Cfg().Usage.CompareModels))
	group := map[string]string{"model": "preset_model", "preset": "preset", "client": "client"}[out["level"].(string)]
	media, err := h.a.St.MediaSpend(group, since, client, preset)
	if err != nil {
		jerr(w, 500, "cannot read the request log")
		return
	}
	var perRow [][]saving
	for i := range rows {
		x := &rows[i]
		key := x.Key
		switch group {
		case "preset_model":
			key = x.Preset + "|" + x.Model
		}
		x.Savings = spendOf(cmp, x.InTok, x.OutTok, x.Cached, x.RTKSaved, x.Cost, media[key])
		perRow = append(perRow, x.Savings)
	}
	var t usageTotals
	for _, x := range rows {
		t.Requests += x.Requests
		t.Errors += x.Errors
		t.InTok += x.InTok
		t.OutTok += x.OutTok
		t.Cached += x.Cached
		t.RTKSaved += x.RTKSaved
		t.Cost += x.Cost
	}
	t.Savings = sumSavings(cmp, perRow)
	out["rows"], out["totals"], out["compare"] = rows, t, cmp
	// The trace under the table: the newest 100 calls of this level, which the panel pages ten at a time.
	calls, err := h.a.St.Calls(since, client, preset, 100)
	if err != nil {
		jerr(w, 500, "cannot read the request log")
		return
	}
	out["calls"] = calls
	jok(w, out)
}

// modelBilling maps every model of one preset to how this client pays for it.
func (h *Handler) modelBilling(client, preset string) map[string]string {
	out := map[string]string{}
	if rk := h.a.Rt.Rankings(); rk != nil {
		if x := rk[rank.Key(client, preset)]; x != nil {
			for _, c := range x.Candidates {
				out[c.Model] = c.Billing
			}
		}
	}
	cfg, snap, now := h.a.Cfg(), h.a.Cat.Snapshot(), time.Now()
	cl := findClient(cfg, client)
	if cl == nil || snap == nil {
		return out
	}
	sh, ok := cl.Names[preset]
	if !ok {
		return out
	}
	for _, id := range sh.Models {
		if _, known := out[id]; known {
			continue
		}
		if m := snap.Models[id]; m != nil {
			b, _ := h.billingOf(cl, m, snap, now)
			out[id] = b
		}
	}
	return out
}

func billingLabel(b string) string {
	if b == "free" {
		return "free"
	}
	return "paid"
}

func capStatusOf(spent, capUSD float64) string {
	if capUSD <= 0 {
		return ""
	}
	if spent >= capUSD {
		return "reached"
	}
	if spent/capUSD >= dailyCapWarnFrac {
		return "approaching"
	}
	return "ok"
}

// dailyCaps returns today's daily-cap status for every capped preset matching the
// optional client and preset filters, sorted with the closest-to-cap first.
func (h *Handler) dailyCaps(cfg *config.Config, client, preset string) []dailyCapStatus {
	if cfg == nil || h.a.Px == nil {
		return nil
	}
	var out []dailyCapStatus
	for i := range cfg.Clients {
		cl := &cfg.Clients[i]
		if client != "" && cl.Name != client {
			continue
		}
		for name, mn := range cl.Names {
			if preset != "" && name != preset {
				continue
			}
			if mn.DailyCapUSD <= 0 {
				continue
			}
			spent := h.a.Px.PresetSpentToday(cl.Name, name)
			out = append(out, dailyCapStatus{
				Client:        cl.Name,
				Preset:        name,
				SpentTodayUSD: spent,
				DailyCapUSD:   mn.DailyCapUSD,
				Pct:           (spent / mn.DailyCapUSD) * 100,
				Status:        capStatusOf(spent, mn.DailyCapUSD),
			})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Pct != out[j].Pct {
			return out[i].Pct > out[j].Pct
		}
		if out[i].Client != out[j].Client {
			return out[i].Client < out[j].Client
		}
		return out[i].Preset < out[j].Preset
	})
	return out
}

func (h *Handler) applyPresetCap(row *usageRow, cl *config.Client) {
	if cl == nil || h.a.Px == nil {
		return
	}
	mn, ok := cl.Names[row.Preset]
	if !ok || mn.DailyCapUSD <= 0 {
		return
	}
	spent := h.a.Px.PresetSpentToday(cl.Name, row.Preset)
	row.DailyCapUSD = mn.DailyCapUSD
	row.SpentTodayUSD = spent
	row.CapStatus = capStatusOf(spent, mn.DailyCapUSD)
}

func (h *Handler) worstClientCapStatus(cl *config.Client) string {
	if cl == nil || h.a.Px == nil {
		return ""
	}
	worst := ""
	for name, mn := range cl.Names {
		if mn.DailyCapUSD <= 0 {
			continue
		}
		st := capStatusOf(h.a.Px.PresetSpentToday(cl.Name, name), mn.DailyCapUSD)
		if st == "reached" {
			return "reached"
		}
		if st == "approaching" {
			worst = "approaching"
		}
	}
	return worst
}

// ---- sessions ----

// sessionInfo is one live session of a client: the model it is pinned to, what
// it has spent, and which models it has seen. GET /admin/api/session?client=&id=
func (h *Handler) sessionInfo(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	client, id := q.Get("client"), q.Get("id")
	if client == "" || id == "" {
		jerr(w, 400, "client and id are required")
		return
	}
	cl := findClient(h.a.Cfg(), client)
	if cl == nil {
		jerr(w, 404, "no such client")
		return
	}
	u, err := h.a.St.Session(client, id)
	if err != nil {
		jerr(w, 500, "cannot read the request log")
		return
	}
	if u == nil {
		jerr(w, 404, "this session has no traffic yet")
		return
	}
	out := map[string]any{"session": u, "pins": map[string]any{}}
	now := time.Now()
	pins := map[string]any{}
	for name := range cl.Names {
		if model, at := h.a.Rt.PinOf(client, name, id); model != "" {
			pins[name] = map[string]any{"model": model, "pinned_at": at, "live_for_s": int(now.Sub(at).Seconds())}
		}
	}
	out["pins"] = pins
	jok(w, out)
}

// usageKeys is per-key traffic of one client, the dimension /v1/usage/keys
// exposes to the client itself.
func (h *Handler) usageKeys(w http.ResponseWriter, r *http.Request) {
	client := r.URL.Query().Get("client")
	if client == "" {
		jerr(w, 400, "client is required")
		return
	}
	hours, _ := strconv.Atoi(r.URL.Query().Get("hours"))
	if hours <= 0 {
		hours = 24
	}
	rows, err := h.a.St.Usage("key", time.Now().Add(-time.Duration(hours)*time.Hour), client, "")
	if err != nil {
		jerr(w, 500, "cannot read the request log")
		return
	}
	jok(w, rows)
}
