package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/axellageraldinc/xellter/internal/catalog"
)

func init() { register(openrouterAdapter{}) }

// openrouterAdapter speaks OpenRouter's public /v1/models (with live USD
// pricing) and OpenAI/Anthropic compatible inference endpoints.
type openrouterAdapter struct{}

func (openrouterAdapter) Type() string           { return "openrouter" }
func (openrouterAdapter) DefaultBaseURL() string { return "https://openrouter.ai/api" }
func (openrouterAdapter) Protocols() []Protocol {
	return []Protocol{ProtoOpenAIChat, ProtoAnthropicMessages, ProtoEmbeddings}
}

func (a openrouterAdapter) PrepareRequest(req *http.Request, conn Conn, secret, inPath, _ string) {
	if u, err := url.Parse(joinV1Base(conn.BaseURL, a.DefaultBaseURL(), inPath)); err == nil {
		u.RawQuery = req.URL.RawQuery
		req.URL = u
		req.Host = u.Host
	}
	if secret != "" {
		req.Header.Set("Authorization", "Bearer "+secret)
	}
	req.Header.Set("X-Title", "xellter")
	if conn.UserAgent != "" {
		req.Header.Set("User-Agent", conn.UserAgent)
	}
}

func (openrouterAdapter) ClassifyError(status int, body []byte, hdr http.Header) ErrorAction {
	return ClassifyHTTP(status, body, hdr)
}

func (a openrouterAdapter) FetchCatalog(ctx context.Context, hc *http.Client, conn Conn) (*catalog.Snapshot, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, joinV1Base(conn.BaseURL, a.DefaultBaseURL(), "/v1/models"), nil)
	if err != nil {
		return nil, err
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
		return nil, fmt.Errorf("GET /v1/models: HTTP %d", resp.StatusCode)
	}
	var payload struct {
		Data []struct {
			ID            string `json:"id"`
			ContextLength int    `json:"context_length"`
			Architecture  struct {
				Modality        string   `json:"modality"`
				InputModalities []string `json:"input_modalities"`
			} `json:"architecture"`
			Pricing struct {
				Prompt          string `json:"prompt"`
				Completion      string `json:"completion"`
				InputCacheRead  string `json:"input_cache_read"`
				InputCacheWrite string `json:"input_cache_write"`
			} `json:"pricing"`
			SupportedParameters []string `json:"supported_parameters"`
		} `json:"data"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 32<<20)).Decode(&payload); err != nil {
		return nil, err
	}
	snap := &catalog.Snapshot{
		Models:  make(map[string]*catalog.Model, len(payload.Data)),
		Fetched: time.Now(),
	}
	for _, r := range payload.Data {
		if r.ID == "" {
			continue
		}
		inRaw, inOK := parsePerTokUSDOK(r.Pricing.Prompt)
		outRaw, outOK := parsePerTokUSDOK(r.Pricing.Completion)
		// OpenRouter uses "-1" for dynamic/variable-priced meta-routers (e.g. openrouter/auto).
		// Skip them so they are never treated as $0.00 free models.
		if !inOK || !outOK {
			continue
		}
		inUSD := inRaw * 1e6
		outUSD := outRaw * 1e6
		cacheRead := parsePerTokUSD(r.Pricing.InputCacheRead) * 1e6
		cacheWrite := parsePerTokUSD(r.Pricing.InputCacheWrite) * 1e6
		if cacheRead == 0 {
			cacheRead = inUSD
		}
		free := strings.HasSuffix(r.ID, ":free") || (inUSD == 0 && outUSD == 0)
		vision := strings.Contains(strings.ToLower(r.Architecture.Modality), "image")
		for _, im := range r.Architecture.InputModalities {
			if im == "image" {
				vision = true
			}
		}
		var tools, reasoning bool
		for _, sp := range r.SupportedParameters {
			if sp == "tools" {
				tools = true
			}
			if sp == "reasoning" || sp == "include_reasoning" {
				reasoning = true
			}
		}
		m := &catalog.Model{
			ID:            r.ID,
			Owner:         strings.Split(r.ID, "/")[0],
			Endpoint:      "chat",
			Endpoints:     []string{"chat"},
			Protocols:     []string{string(ProtoOpenAIChat), string(ProtoAnthropicMessages)},
			Context:       r.ContextLength,
			Free:          free,
			ToolCall:      tools,
			Reasoning:     reasoning,
			Vision:        vision,
			InUSD:         inUSD,
			OutUSD:        outUSD,
			CachedUSD:     cacheRead,
			CacheWriteUSD: cacheWrite,
		}
		if strings.HasSuffix(r.ID, ":free") {
			m.FreeSibling = strings.TrimSuffix(r.ID, ":free")
		}
		snap.Models[m.ID] = m
	}
	return snap, nil
}

func parsePerTokUSD(s string) float64 {
	v, ok := parsePerTokUSDOK(s)
	if !ok {
		return 0
	}
	return v
}

func parsePerTokUSDOK(s string) (float64, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, true
	}
	v, err := strconv.ParseFloat(s, 64)
	if err != nil || v < 0 {
		return 0, false
	}
	return v, true
}
