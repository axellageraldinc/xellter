package provider

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/axellageraldinc/xellter/internal/catalog"
)

func init() { register(kenariAdapter{}) }

const kenariMicro = 1e6

// kenariAdapter isolates every kenari.id-specific wire detail:
// - catalog endpoints (/v1/models, ?modality=systemone, ?modality=embedding, /api/public/pricing, /api/plans)
// - IDR -> USD price normalization
// - custom User-Agent & dual Authorization + x-api-key headers
// - key allow-list probing via xellter-probe + "allowed models:" regex
// - account polling via /v1/account/quota and /v1/account/balance
// - kenari-specific 429 error codes (plan_limit_reached, free_quota_daily, free_quota_rpm, upstream_error)
type kenariAdapter struct{}

func (kenariAdapter) Type() string           { return "kenari" }
func (kenariAdapter) DefaultBaseURL() string { return "https://kenari.id" }
func (kenariAdapter) Protocols() []Protocol {
	return []Protocol{
		ProtoOpenAIChat, ProtoAnthropicMessages, ProtoOpenAIResponses,
		ProtoEmbeddings, ProtoImages, ProtoAudioSpeech, ProtoAudioTranscribe,
		ProtoVideos, ProtoMusic, ProtoSystemOne,
	}
}

func (kenariAdapter) PrepareRequest(req *http.Request, conn Conn, secret, inPath, _ string) {
	base := strings.TrimRight(conn.BaseURL, "/")
	if base == "" {
		base = "https://kenari.id"
	}
	if u, err := url.Parse(base + inPath); err == nil {
		u.RawQuery = req.URL.RawQuery
		req.URL = u
		req.Host = u.Host
	}
	if secret != "" {
		req.Header.Set("Authorization", "Bearer "+secret)
		req.Header.Set("x-api-key", secret)
	}
	ua := conn.UserAgent
	if ua == "" {
		ua = "xellter/1.0"
	}
	req.Header.Set("User-Agent", ua)
}

var kenariAllowedRe = regexp.MustCompile(`(?i)allowed models?:\s*(.+)$`)

// ParseKenariAllowed extracts the model allow-list from kenari's 400 error body.
func ParseKenariAllowed(body []byte) []string {
	_, msg := ParseErrorBody(body)
	if msg == "" {
		msg = string(body)
	}
	m := kenariAllowedRe.FindStringSubmatch(msg)
	if len(m) < 2 {
		return nil
	}
	var out []string
	for _, part := range strings.Split(m[1], ",") {
		if s := strings.Trim(strings.TrimSpace(part), `."'`+"`"); s != "" {
			out = append(out, s)
		}
	}
	return out
}

func (kenariAdapter) ClassifyError(status int, body []byte, hdr http.Header) ErrorAction {
	code, msg := ParseErrorBody(body)
	detail := code
	if msg != "" {
		if detail != "" {
			detail += ": " + msg
		} else {
			detail = msg
		}
	}
	switch {
	case status == 400 || status == 404:
		if allowed := ParseKenariAllowed(body); len(allowed) > 0 {
			return ErrorAction{Kind: ErrModelNotAllowed, Retriable: true, AllowedModels: allowed, Detail: detail}
		}
		if strings.Contains(strings.ToLower(msg), "not allowed") {
			return ErrorAction{Kind: ErrModelNotAllowed, Retriable: true, Detail: detail}
		}
		return ErrorAction{Kind: ErrClient, Retriable: false, Detail: detail}
	case status == 401 || status == 403:
		return ErrorAction{Kind: ErrAuth, Cooldown: 10 * time.Minute, Retriable: true, Detail: detail}
	case status == 402:
		return ErrorAction{Kind: ErrBalanceEmpty, Cooldown: 5 * time.Minute, Retriable: true, Detail: detail}
	case status == 429:
		switch code {
		case "plan_limit_reached":
			return ErrorAction{Kind: ErrPlanLimit, Cooldown: 5 * time.Minute, Retriable: true, Detail: detail}
		case "free_quota_daily":
			return ErrorAction{Kind: ErrFreeQuotaDaily, Retriable: true, Detail: detail}
		case "free_quota_rpm":
			return ErrorAction{Kind: ErrFreeQuotaRPM, Cooldown: 15 * time.Second, Retriable: true, Detail: detail}
		case "upstream_error":
			return ErrorAction{Kind: ErrTransient, Retriable: true, Evict: true, Detail: detail}
		default:
			d := RetryAfter(hdr)
			if d <= 0 {
				d = 30 * time.Second
			}
			return ErrorAction{Kind: ErrRateLimitAcct, Cooldown: d, Retriable: true, Detail: detail}
		}
	case status >= 500 || status == 408:
		return ErrorAction{Kind: ErrTransient, Retriable: true, Evict: true, Detail: detail}
	default:
		return ErrorAction{Kind: ErrClient, Retriable: false, Detail: detail}
	}
}

// ProbeKey discovers kenari's per-key model allow-list by sending a dummy chat
// request and parsing the "allowed models:" error.
func (a kenariAdapter) ProbeKey(ctx context.Context, hc *http.Client, conn Conn, secret string) ([]string, bool, error) {
	base := strings.TrimRight(conn.BaseURL, "/")
	if base == "" {
		base = a.DefaultBaseURL()
	}
	payload := []byte(`{"model":"xellter-probe","messages":[{"role":"user","content":"."}],"max_tokens":1}`)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/v1/chat/completions", bytes.NewReader(payload))
	if err != nil {
		return nil, false, err
	}
	req.Header.Set("Content-Type", "application/json")
	a.PrepareRequest(req, conn, secret, "/v1/chat/completions", "xellter-probe")
	resp, err := hc.Do(req)
	if err != nil {
		return nil, false, err
	}
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
	resp.Body.Close()
	if allowed := ParseKenariAllowed(raw); len(allowed) > 0 {
		return allowed, true, nil
	}
	return nil, false, nil
}

// PollAccount fetches kenari's /v1/account/quota and /v1/account/balance and
// normalizes all Rp amounts into canonical USD.
func (a kenariAdapter) PollAccount(ctx context.Context, hc *http.Client, conn Conn) (*AccountSnapshot, error) {
	key := conn.AccountKey
	if key == "" {
		return nil, nil
	}
	base := strings.TrimRight(conn.BaseURL, "/")
	if base == "" {
		base = a.DefaultBaseURL()
	}
	ua := conn.UserAgent
	if ua == "" {
		ua = "xellter/1.0"
	}
	fx := conn.USDIDR
	if fx <= 0 {
		fx = catalog.DefaultUSDIDR
	}

	out := &AccountSnapshot{}
	var gotAny bool

	// Quota (plan windows)
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, base+"/v1/account/quota", nil)
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("User-Agent", ua)
	if resp, err := hc.Do(req); err == nil {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		resp.Body.Close()
		if resp.StatusCode == 200 {
			type win struct {
				BudgetRP    float64 `json:"budget_rp"`
				UsedRP      float64 `json:"used_rp"`
				RemainingRP float64 `json:"remaining_rp"`
				UsedFrac    float64 `json:"used_frac"`
				ResetsAt    string  `json:"resets_at"`
			}
			var q struct {
				Plan *struct {
					Name    string `json:"name"`
					Windows struct {
						FiveHour win `json:"five_hour"`
						Week     win `json:"week"`
						Month    win `json:"month"`
					} `json:"windows"`
				} `json:"plan"`
			}
			if json.Unmarshal(raw, &q) == nil && q.Plan != nil {
				conv := func(w win) PlanWindow {
					t, _ := time.Parse(time.RFC3339, w.ResetsAt)
					return PlanWindow{
						BudgetUSD: w.BudgetRP / fx, UsedUSD: w.UsedRP / fx,
						RemainingUSD: w.RemainingRP / fx, UsedFrac: w.UsedFrac, ResetsAt: t,
					}
				}
				out.PlanName = q.Plan.Name
				out.FiveHour = conv(q.Plan.Windows.FiveHour)
				out.Week = conv(q.Plan.Windows.Week)
				out.Month = conv(q.Plan.Windows.Month)
				gotAny = true
			}
		}
	}

	// Balance
	req2, _ := http.NewRequestWithContext(ctx, http.MethodGet, base+"/v1/account/balance", nil)
	req2.Header.Set("Authorization", "Bearer "+key)
	req2.Header.Set("User-Agent", ua)
	if resp, err := hc.Do(req2); err == nil {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		resp.Body.Close()
		if resp.StatusCode == 200 {
			var b struct {
				AvailableMicroIDR float64 `json:"available_micro_idr"`
			}
			if json.Unmarshal(raw, &b) == nil {
				out.HasBalance = true
				out.BalanceUSD = (b.AvailableMicroIDR / kenariMicro) / fx
				gotAny = true
			}
		}
	}

	if !gotAny {
		return nil, nil
	}
	return out, nil
}

func (a kenariAdapter) FetchCatalog(ctx context.Context, hc *http.Client, conn Conn) (*catalog.Snapshot, error) {
	base := strings.TrimRight(conn.BaseURL, "/")
	if base == "" {
		base = a.DefaultBaseURL()
	}
	ua := conn.UserAgent
	if ua == "" {
		ua = "xellter/1.0"
	}
	get := func(p string, out any) error {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+p, nil)
		if err != nil {
			return err
		}
		req.Header.Set("User-Agent", ua)
		req.Header.Set("Accept", "application/json")
		resp, err := hc.Do(req)
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		if resp.StatusCode != 200 {
			return fmt.Errorf("GET %s: HTTP %d", p, resp.StatusCode)
		}
		return json.NewDecoder(io.LimitReader(resp.Body, 32<<20)).Decode(out)
	}

	// Fetch public pricing first so we have the live USD/IDR exchange rate before converting prices!
	fx := conn.USDIDR
	if fx <= 0 {
		fx = catalog.DefaultUSDIDR
	}
	var pub struct {
		FreeTier struct {
			Daily  int                      `json:"daily"`
			RPM    int                      `json:"rpm"`
			Next   struct{ RPM, Daily int } `json:"next"`
			Plan   struct{ RPM, Daily int } `json:"plan"`
			Thresh float64                  `json:"threshold_idr"`
		} `json:"free_tier"`
		USDIDR float64 `json:"usd_idr_rate"`
		Items  []struct {
			Model      string `json:"model"`
			ID         string `json:"id"`
			Subscriber bool   `json:"subscriber_only"`
			Promo      *struct {
				PercentOff float64 `json:"percent_off"`
				StartsAt   any     `json:"starts_at"`
				EndsAt     any     `json:"ends_at"`
			} `json:"promo"`
			Upcoming      json.RawMessage `json:"upcoming_price"`
			ImageMicroIDR *float64        `json:"image_micro_idr_per_image"`
		} `json:"items"`
	}
	hasPub := get("/api/public/pricing", &pub) == nil
	if hasPub && pub.USDIDR > 0 {
		fx = pub.USDIDR
	}
	// If the provider explicitly configured USD currency or USDPerUnit, honour it.
	toUSD := func(rawUnit float64) float64 {
		cur := strings.ToUpper(strings.TrimSpace(conn.Currency))
		switch {
		case cur == "USD":
			return rawUnit
		case conn.USDPerUnit > 0:
			return rawUnit * conn.USDPerUnit
		default:
			return rawUnit / fx
		}
	}

	type rawModel struct {
		ID                       string   `json:"id"`
		OwnedBy                  string   `json:"owned_by"`
		Endpoints                []string `json:"endpoints"`
		ContextLength            int      `json:"context_length"`
		ToolCall                 bool     `json:"tool_call"`
		Reasoning                bool     `json:"reasoning"`
		ReasoningToggle          bool     `json:"reasoning_toggle"`
		SupportedReasoningLevels []string `json:"supported_reasoning_levels"`
		Protocols                []string `json:"protocols"`
		SunsetAt                 *int64   `json:"sunset_at"`
		Modalities               struct {
			Input []string `json:"input"`
		} `json:"modalities"`
		Pricing struct {
			Free       bool     `json:"free"`
			Input      *float64 `json:"input"`
			Output     *float64 `json:"output"`
			CacheRead  *float64 `json:"cache_read"`
			CacheWrite *float64 `json:"cache_write"`
		} `json:"pricing"`
		Lines []struct {
			Unit     string  `json:"unit"`
			Variant  string  `json:"variant"`
			MicroIDR float64 `json:"micro_idr"`
		} `json:"pricing_lines"`
	}
	var list struct {
		Data []rawModel `json:"data"`
	}
	if err := get("/v1/models", &list); err != nil {
		return nil, err
	}

	s := &catalog.Snapshot{
		Models:  make(map[string]*catalog.Model, len(list.Data)),
		Plans:   map[string][]catalog.Plan{},
		Tiers:   map[string]catalog.FreeTier{},
		USDIDR:  fx,
		Fetched: time.Now(),
	}
	tier := catalog.FreeTier{
		Free:      catalog.TierLimit{RPM: 5, Daily: 50},
		Topup:     catalog.TierLimit{RPM: 10, Daily: 1000},
		Plan:      catalog.TierLimit{RPM: 25, Daily: 0},
		ThreshUSD: 10000 / fx,
	}

	for _, r := range list.Data {
		ep := "other"
		if len(r.Endpoints) > 0 {
			ep = r.Endpoints[0]
		}
		m := &catalog.Model{
			ID: r.ID, Owner: r.OwnedBy, Endpoint: ep, Endpoints: r.Endpoints,
			Context: r.ContextLength, Free: r.Pricing.Free || strings.HasSuffix(r.ID, ":free"),
			ToolCall: r.ToolCall, Reasoning: r.Reasoning,
			EffortLevels: r.SupportedReasoningLevels, EffortToggle: r.ReasoningToggle,
			Protocols: normalizeKenariProtos(ep, r.Protocols),
		}
		for _, in := range r.Modalities.Input {
			if in == "image" {
				m.Vision = true
			}
		}
		if r.SunsetAt != nil && *r.SunsetAt > 0 {
			t := time.Unix(*r.SunsetAt, 0)
			m.SunsetAt = &t
		}
		if r.Pricing.Input != nil {
			m.InUSD = toUSD(*r.Pricing.Input / kenariMicro)
		}
		if r.Pricing.Output != nil {
			m.OutUSD = toUSD(*r.Pricing.Output / kenariMicro)
		}
		if r.Pricing.CacheRead != nil {
			m.CachedUSD = toUSD(*r.Pricing.CacheRead / kenariMicro)
		} else {
			m.CachedUSD = m.InUSD
		}
		if r.Pricing.CacheWrite != nil {
			m.CacheWriteUSD = toUSD(*r.Pricing.CacheWrite / kenariMicro)
		}
		for _, l := range r.Lines {
			m.Lines = append(m.Lines, catalog.Line{Unit: l.Unit, Variant: l.Variant, USD: toUSD(l.MicroIDR / kenariMicro)})
		}
		if strings.HasSuffix(r.ID, ":free") {
			m.FreeSibling = strings.TrimSuffix(r.ID, ":free")
		}
		s.Models[m.ID] = m
	}

	// Side listings: systemone & embedding.
	for _, side := range []struct{ query, endpoint, proto string }{
		{"systemone", "systemone", string(ProtoSystemOne)},
		{"embedding", "embeddings", string(ProtoEmbeddings)},
	} {
		var sys struct {
			Data []rawModel `json:"data"`
		}
		if err := get("/v1/models?modality="+side.query, &sys); err != nil {
			continue
		}
		for _, r := range sys.Data {
			if _, taken := s.Models[r.ID]; taken {
				continue
			}
			m := &catalog.Model{
				ID: r.ID, Owner: r.OwnedBy, Endpoint: side.endpoint, Endpoints: []string{side.endpoint},
				Protocols: []string{side.proto},
				Free:      r.Pricing.Free || strings.HasSuffix(r.ID, ":free"), Context: r.ContextLength,
			}
			if r.Pricing.Input != nil {
				m.InUSD = toUSD(*r.Pricing.Input / kenariMicro)
			}
			if r.Pricing.Output != nil {
				m.OutUSD = toUSD(*r.Pricing.Output / kenariMicro)
			}
			if r.Pricing.CacheRead != nil {
				m.CachedUSD = toUSD(*r.Pricing.CacheRead / kenariMicro)
			} else {
				m.CachedUSD = m.InUSD
			}
			if r.Pricing.CacheWrite != nil {
				m.CacheWriteUSD = toUSD(*r.Pricing.CacheWrite / kenariMicro)
			}
			if strings.HasSuffix(r.ID, ":free") {
				m.FreeSibling = strings.TrimSuffix(r.ID, ":free")
			}
			s.Models[m.ID] = m
		}
	}

	if hasPub {
		if pub.FreeTier.RPM > 0 {
			tier = catalog.FreeTier{
				Free:      catalog.TierLimit{RPM: pub.FreeTier.RPM, Daily: pub.FreeTier.Daily},
				Topup:     catalog.TierLimit{RPM: pub.FreeTier.Next.RPM, Daily: pub.FreeTier.Next.Daily},
				Plan:      catalog.TierLimit{RPM: pub.FreeTier.Plan.RPM, Daily: pub.FreeTier.Plan.Daily},
				ThreshUSD: toUSD(pub.FreeTier.Thresh),
			}
		}
		for _, it := range pub.Items {
			id := it.Model
			if id == "" {
				id = it.ID
			}
			m := s.Models[id]
			if m == nil {
				continue
			}
			m.Subscriber = it.Subscriber
			if it.Promo != nil && it.Promo.PercentOff > 0 {
				m.Promo = &catalog.Promo{
					PercentOff: it.Promo.PercentOff,
					StartsAt:   parseFlexTime(it.Promo.StartsAt),
					EndsAt:     parseFlexTime(it.Promo.EndsAt),
				}
			}
			if u := parseKenariUpcoming(it.Upcoming, toUSD); u != nil {
				m.Upcoming = u
			}
			if len(m.Lines) == 0 && it.ImageMicroIDR != nil && *it.ImageMicroIDR > 0 {
				m.Lines = []catalog.Line{{Unit: "image", USD: toUSD(*it.ImageMicroIDR / kenariMicro)}}
			}
		}
	}
	s.Tiers[conn.ID] = tier

	type rawPlan struct {
		Name      string   `json:"name"`
		PriceIDR  float64  `json:"price_idr"`
		B5h       float64  `json:"budget_5h_micro_idr"`
		BWeek     float64  `json:"budget_week_micro_idr"`
		BMon      float64  `json:"budget_month_micro_idr"`
		Scope     []string `json:"scope_models"`
		FreeCache []string `json:"free_cache_models"`
	}
	var rawPlans []rawPlan
	if get("/api/plans", &rawPlans) == nil && len(rawPlans) > 0 {
		out := make([]catalog.Plan, 0, len(rawPlans))
		for _, p := range rawPlans {
			out = append(out, catalog.Plan{
				Name:          p.Name,
				PriceUSD:      toUSD(p.PriceIDR),
				Budget5hUSD:   toUSD(p.B5h / kenariMicro),
				BudgetWeekUSD: toUSD(p.BWeek / kenariMicro),
				BudgetMonUSD:  toUSD(p.BMon / kenariMicro),
				Scope:         p.Scope,
				FreeCache:     p.FreeCache,
			})
		}
		s.Plans[conn.ID] = out
	}

	return s, nil
}

func normalizeKenariProtos(ep string, raw []string) []string {
	if ep != "chat" {
		return []string{ep}
	}
	if len(raw) == 0 {
		return []string{string(ProtoOpenAIChat), string(ProtoAnthropicMessages), string(ProtoOpenAIResponses)}
	}
	seen := map[string]bool{}
	var out []string
	add := func(p Protocol) {
		s := string(p)
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	for _, r := range raw {
		switch strings.ToLower(r) {
		case "openai", "openai_chat", "openai-chat", "chat":
			add(ProtoOpenAIChat)
		case "anthropic", "anthropic_messages", "messages":
			add(ProtoAnthropicMessages)
		case "responses", "openai_responses", "openai-responses":
			add(ProtoOpenAIResponses)
		default:
			if !seen[r] {
				seen[r] = true
				out = append(out, r)
			}
		}
	}
	return out
}

func parseKenariUpcoming(raw json.RawMessage, toUSD func(float64) float64) *catalog.Upcoming {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	var m map[string]any
	if json.Unmarshal(raw, &m) != nil {
		return nil
	}
	num := func(keys ...string) float64 {
		for _, k := range keys {
			if v, ok := m[k].(float64); ok {
				return v
			}
		}
		return 0
	}
	u := &catalog.Upcoming{
		InUSD:  toUSD(num("price_in_micro_idr_per_1m", "input") / kenariMicro),
		OutUSD: toUSD(num("price_out_micro_idr_per_1m", "output") / kenariMicro),
	}
	if t := num("effective_at", "starts_at", "at"); t > 0 {
		u.EffectiveAt = time.Unix(int64(t), 0)
	}
	if u.EffectiveAt.IsZero() {
		return nil
	}
	return u
}

func parseFlexTime(v any) time.Time {
	switch x := v.(type) {
	case float64:
		if x > 0 {
			return time.Unix(int64(x), 0)
		}
	case string:
		if t, err := time.Parse(time.RFC3339, x); err == nil {
			return t
		}
	}
	return time.Time{}
}
