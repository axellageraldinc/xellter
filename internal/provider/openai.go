package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/axellageraldinc/xellter/internal/catalog"
)

func init() { register(openaiAdapter{}) }

// openaiAdapter speaks OpenAI-compatible APIs (OpenAI, DeepSeek, Groq, Together,
// Fireworks, Ollama, vLLM, etc.).
type openaiAdapter struct{}

func (openaiAdapter) Type() string           { return "openai" }
func (openaiAdapter) DefaultBaseURL() string { return "https://api.openai.com" }
func (openaiAdapter) Protocols() []Protocol {
	return []Protocol{
		ProtoOpenAIChat, ProtoOpenAIResponses, ProtoEmbeddings,
		ProtoImages, ProtoAudioSpeech, ProtoAudioTranscribe, ProtoVideos, ProtoRerank, ProtoSystemOne,
	}
}

func (a openaiAdapter) PrepareRequest(req *http.Request, conn Conn, secret, inPath, _ string) {
	if u, err := url.Parse(joinV1Base(conn.BaseURL, a.DefaultBaseURL(), inPath)); err == nil {
		u.RawQuery = req.URL.RawQuery
		req.URL = u
		req.Host = u.Host
	}
	if secret != "" {
		req.Header.Set("Authorization", "Bearer "+secret)
	}
	if conn.UserAgent != "" {
		req.Header.Set("User-Agent", conn.UserAgent)
	}
}

func (openaiAdapter) ClassifyError(status int, body []byte, hdr http.Header) ErrorAction {
	return ClassifyHTTP(status, body, hdr)
}

type openAIModelRow struct {
	ID                       string   `json:"id"`
	OwnedBy                  string   `json:"owned_by"`
	ContextLength            int      `json:"context_length"`
	Endpoints                []string `json:"endpoints"`
	Protocols                []string `json:"protocols"`
	ToolCall                 *bool    `json:"tool_call"`
	Reasoning                bool     `json:"reasoning"`
	EffortLevels             []string `json:"effort_levels"`
	SupportedReasoningLevels []string `json:"supported_reasoning_levels"`
	EffortToggle             bool     `json:"effort_toggle"`
	ReasoningToggle          bool     `json:"reasoning_toggle"`
	Modalities               *struct {
		Input []string `json:"input"`
	} `json:"modalities"`
	Pricing *struct {
		Currency   string  `json:"currency"`
		Unit       string  `json:"unit"`
		Free       bool    `json:"free"`
		Input      float64 `json:"input"`
		Output     float64 `json:"output"`
		CacheRead  float64 `json:"cache_read"`
		CacheWrite float64 `json:"cache_write"`
		Lines      []struct {
			Unit     string  `json:"unit"`
			Variant  string  `json:"variant"`
			USD      float64 `json:"usd"`
			MicroIDR float64 `json:"micro_idr"`
		} `json:"lines"`
	} `json:"pricing"`
	PricingLines []struct {
		Unit     string  `json:"unit"`
		Variant  string  `json:"variant"`
		USD      float64 `json:"usd"`
		MicroIDR float64 `json:"micro_idr"`
	} `json:"pricing_lines"`
}

func (a openaiAdapter) fetchModelsPath(ctx context.Context, hc *http.Client, conn Conn, path string) ([]openAIModelRow, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, joinV1Base(conn.BaseURL, a.DefaultBaseURL(), path), nil)
	if err != nil {
		return nil, err
	}
	if conn.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+conn.APIKey)
	}
	if conn.UserAgent != "" {
		req.Header.Set("User-Agent", conn.UserAgent)
	}
	req.Header.Set("Accept", "application/json")
	resp, err := hc.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("GET %s: HTTP %d", path, resp.StatusCode)
	}
	var payload struct {
		Data []openAIModelRow `json:"data"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 16<<20)).Decode(&payload); err != nil {
		return nil, err
	}
	return payload.Data, nil
}

func (a openaiAdapter) FetchCatalog(ctx context.Context, hc *http.Client, conn Conn) (*catalog.Snapshot, error) {
	rows, err := a.fetchModelsPath(ctx, hc, conn, "/v1/models")
	if err != nil {
		return nil, err
	}
	snap := &catalog.Snapshot{
		Models:  make(map[string]*catalog.Model, len(rows)),
		Fetched: time.Now(),
	}
	addRow := func(r openAIModelRow, fallbackEP string, fallbackProtos []string) {
		if r.ID == "" {
			return
		}
		if _, taken := snap.Models[r.ID]; taken {
			return
		}
		ep, protos := fallbackEP, fallbackProtos
		if ep == "" {
			ep, protos = inferOpenAIModel(r.ID)
		}
		if len(r.Endpoints) > 0 && r.Endpoints[0] != "" {
			ep = r.Endpoints[0]
			if ep != "chat" {
				protos = []string{ep}
			}
		}
		if len(r.Protocols) > 0 {
			protos = r.Protocols
		}
		toolCall := ep == "chat"
		if r.ToolCall != nil {
			toolCall = *r.ToolCall
		}
		effortLevels := r.EffortLevels
		if len(effortLevels) == 0 {
			effortLevels = r.SupportedReasoningLevels
		}
		m := &catalog.Model{
			ID:           r.ID,
			Owner:        r.OwnedBy,
			Endpoint:     ep,
			Endpoints:    []string{ep},
			Protocols:    protos,
			Context:      r.ContextLength,
			Free:         strings.HasSuffix(r.ID, ":free"),
			ToolCall:     toolCall,
			Reasoning:    r.Reasoning,
			EffortLevels: effortLevels,
			EffortToggle: r.EffortToggle || r.ReasoningToggle,
		}
		if r.Modalities != nil {
			for _, in := range r.Modalities.Input {
				if in == "image" {
					m.Vision = true
				}
			}
		}
		if r.Pricing != nil {
			if r.Pricing.Free {
				m.Free = true
			}
			m.InUSD = normalizePriceUSD(r.Pricing.Input, r.Pricing.Currency, r.Pricing.Unit)
			m.OutUSD = normalizePriceUSD(r.Pricing.Output, r.Pricing.Currency, r.Pricing.Unit)
			m.CachedUSD = normalizePriceUSD(r.Pricing.CacheRead, r.Pricing.Currency, r.Pricing.Unit)
			m.CacheWriteUSD = normalizePriceUSD(r.Pricing.CacheWrite, r.Pricing.Currency, r.Pricing.Unit)
			for _, l := range r.Pricing.Lines {
				usd := l.USD
				if usd == 0 && l.MicroIDR > 0 {
					usd = normalizePriceUSD(l.MicroIDR, "IDR", "micro_idr")
				}
				m.Lines = append(m.Lines, catalog.Line{Unit: l.Unit, Variant: l.Variant, USD: usd})
			}
		}
		for _, l := range r.PricingLines {
			if l.Unit == "" || l.Unit == "token_1m" {
				continue
			}
			usd := l.USD
			if usd == 0 && l.MicroIDR > 0 {
				usd = normalizePriceUSD(l.MicroIDR, "IDR", "micro_idr")
			}
			m.Lines = append(m.Lines, catalog.Line{Unit: l.Unit, Variant: l.Variant, USD: usd})
		}
		if p, ok := lookupOpenAIPrice(r.ID); ok {
			if m.InUSD == 0 && m.OutUSD == 0 && !m.Free {
				m.InUSD, m.OutUSD, m.CachedUSD = p.in, p.out, p.cached
			}
			if m.Context == 0 {
				m.Context = p.ctx
			}
			if !m.Vision {
				m.Vision = p.vision
			}
			if !m.Reasoning {
				m.Reasoning = p.reasoning
			}
		}
		if r.Pricing != nil && !m.Free && m.InUSD == 0 && m.OutUSD == 0 && !m.HasPaidLines() {
			m.Free = true
		}
		snap.Models[m.ID] = m
	}
	for _, r := range rows {
		addRow(r, "", nil)
	}
	// Optional modality-filtered listings for OpenAI-compatible gateways that
	// omit systemone or embedding models from the default /v1/models response.
	for _, side := range []struct {
		query  string
		ep     string
		protos []string
	}{
		{"systemone", "systemone", []string{string(ProtoSystemOne)}},
		{"embedding", "embeddings", []string{string(ProtoEmbeddings)}},
	} {
		extra, err := a.fetchModelsPath(ctx, hc, conn, "/v1/models?modality="+side.query)
		if err != nil {
			continue
		}
		for _, r := range extra {
			addRow(r, side.ep, side.protos)
		}
	}
	return snap, nil
}

// currencyPerUSD maps non-USD ISO currency codes to approximate units per 1 USD
// for normalizing provider catalog prices into canonical USD.
var currencyPerUSD = map[string]float64{
	"IDR": 17500.0,
	"CNY": 7.25,
	"JPY": 155.0,
	"EUR": 0.92,
	"GBP": 0.79,
}

func normalizePriceUSD(val float64, currency, unit string) float64 {
	if val == 0 {
		return 0
	}
	u := strings.ToLower(strings.TrimSpace(unit))
	c := strings.ToUpper(strings.TrimSpace(currency))
	if strings.HasPrefix(u, "micro_") {
		val /= 1e6
	}
	if u == "usd_per_token" || u == "per_token" {
		val *= 1e6
	}
	if rate, ok := currencyPerUSD[c]; ok && rate > 0 {
		val /= rate
	} else if c == "" && strings.Contains(u, "idr") {
		val /= currencyPerUSD["IDR"]
	}
	return val
}

func inferOpenAIModel(id string) (string, []string) {
	l := strings.ToLower(id)
	switch {
	case strings.Contains(l, "embedding") || strings.Contains(l, "embed-"):
		return "embeddings", []string{string(ProtoEmbeddings)}
	case strings.Contains(l, "whisper") || strings.Contains(l, "transcribe"):
		return "audio_transcription", []string{string(ProtoAudioTranscribe)}
	case strings.HasPrefix(l, "tts-") || strings.Contains(l, "-tts"):
		return "audio_speech", []string{string(ProtoAudioSpeech)}
	case strings.Contains(l, "dall-e") || strings.Contains(l, "gpt-image") || strings.Contains(l, "flux"):
		return "images", []string{string(ProtoImages)}
	case strings.Contains(l, "sora") || strings.Contains(l, "video"):
		return "videos", []string{string(ProtoVideos)}
	case strings.Contains(l, "rerank"):
		return "rerank", []string{string(ProtoRerank)}
	case strings.Contains(l, "subq-snap") || strings.HasPrefix(l, "jev-") || strings.Contains(l, "systemone"):
		return "systemone", []string{string(ProtoSystemOne)}
	default:
		return "chat", []string{string(ProtoOpenAIChat), string(ProtoOpenAIResponses)}
	}
}

type staticPrice struct {
	in, out, cached float64
	ctx             int
	vision          bool
	reasoning       bool
}

// Known baseline USD / 1M token prices for common OpenAI/DeepSeek models when
// /v1/models does not return pricing metadata.
var openAIPriceTable = []struct {
	prefix string
	p      staticPrice
}{
	{"gpt-4o-mini", staticPrice{0.15, 0.60, 0.075, 128000, true, false}},
	{"gpt-4o", staticPrice{2.50, 10.00, 1.25, 128000, true, false}},
	{"gpt-4.1-nano", staticPrice{0.10, 0.40, 0.025, 1047576, true, false}},
	{"gpt-4.1-mini", staticPrice{0.40, 1.60, 0.10, 1047576, true, false}},
	{"gpt-4.1", staticPrice{2.00, 8.00, 0.50, 1047576, true, false}},
	{"o3-mini", staticPrice{1.10, 4.40, 0.55, 200000, false, true}},
	{"o4-mini", staticPrice{1.10, 4.40, 0.275, 200000, true, true}},
	{"o3", staticPrice{2.00, 8.00, 0.50, 200000, true, true}},
	{"deepseek-reasoner", staticPrice{0.55, 2.19, 0.14, 128000, false, true}},
	{"deepseek-chat", staticPrice{0.27, 1.10, 0.07, 128000, false, false}},
	{"text-embedding-3-small", staticPrice{0.02, 0, 0, 8191, false, false}},
	{"text-embedding-3-large", staticPrice{0.13, 0, 0, 8191, false, false}},
}

func lookupOpenAIPrice(id string) (staticPrice, bool) {
	l := strings.ToLower(id)
	for _, e := range openAIPriceTable {
		if strings.HasPrefix(l, e.prefix) {
			return e.p, true
		}
	}
	return staticPrice{}, false
}
