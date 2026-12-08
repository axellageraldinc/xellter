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

func (openrouterAdapter) PrepareRequest(req *http.Request, conn Conn, secret, inPath, _ string) {
	base := strings.TrimRight(conn.BaseURL, "/")
	if base == "" {
		base = "https://openrouter.ai/api"
	}
	if u, err := url.Parse(base + inPath); err == nil {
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
	base := strings.TrimRight(conn.BaseURL, "/")
	if base == "" {
		base = a.DefaultBaseURL()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/v1/models", nil)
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
		inUSD := parsePerTokUSD(r.Pricing.Prompt) * 1e6
		outUSD := parsePerTokUSD(r.Pricing.Completion) * 1e6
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

// PollAccount checks OpenRouter's key credit limit if an API key is available.
func (a openrouterAdapter) PollAccount(ctx context.Context, hc *http.Client, conn Conn) (*AccountSnapshot, error) {
	key := conn.AccountKey
	if key == "" {
		key = conn.APIKey
	}
	if key == "" {
		return nil, nil
	}
	base := strings.TrimRight(conn.BaseURL, "/")
	if base == "" {
		base = a.DefaultBaseURL()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/v1/credits", nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+key)
	resp, err := hc.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil, nil
	}
	var out struct {
		Data struct {
			TotalCredits float64 `json:"total_credits"`
			TotalUsage   float64 `json:"total_usage"`
		} `json:"data"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&out); err != nil {
		return nil, err
	}
	rem := out.Data.TotalCredits - out.Data.TotalUsage
	if rem < 0 {
		rem = 0
	}
	return &AccountSnapshot{HasBalance: true, BalanceUSD: rem}, nil
}

func parsePerTokUSD(s string) float64 {
	v, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
	if err != nil || v < 0 {
		return 0
	}
	return v
}
