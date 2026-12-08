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

func init() { register(anthropicAdapter{}) }

// anthropicAdapter speaks Anthropic's native /v1/messages API.
type anthropicAdapter struct{}

func (anthropicAdapter) Type() string           { return "anthropic" }
func (anthropicAdapter) DefaultBaseURL() string { return "https://api.anthropic.com" }
func (anthropicAdapter) Protocols() []Protocol  { return []Protocol{ProtoAnthropicMessages} }

func (anthropicAdapter) PrepareRequest(req *http.Request, conn Conn, secret, inPath, _ string) {
	base := strings.TrimRight(conn.BaseURL, "/")
	if base == "" {
		base = "https://api.anthropic.com"
	}
	if u, err := url.Parse(base + inPath); err == nil {
		u.RawQuery = req.URL.RawQuery
		req.URL = u
		req.Host = u.Host
	}
	if secret != "" {
		req.Header.Set("x-api-key", secret)
		req.Header.Del("Authorization")
	}
	if req.Header.Get("anthropic-version") == "" {
		req.Header.Set("anthropic-version", "2023-06-01")
	}
	if conn.UserAgent != "" {
		req.Header.Set("User-Agent", conn.UserAgent)
	}
}

func (anthropicAdapter) ClassifyError(status int, body []byte, hdr http.Header) ErrorAction {
	if status == 529 { // Anthropic overloaded_error
		return ErrorAction{Kind: ErrTransient, Retriable: true, Evict: true, Detail: "overloaded"}
	}
	return ClassifyHTTP(status, body, hdr)
}

func (a anthropicAdapter) FetchCatalog(ctx context.Context, hc *http.Client, conn Conn) (*catalog.Snapshot, error) {
	base := strings.TrimRight(conn.BaseURL, "/")
	if base == "" {
		base = a.DefaultBaseURL()
	}
	snap := &catalog.Snapshot{
		Models:  map[string]*catalog.Model{},
		Fetched: time.Now(),
	}
	// If we have an API key, query /v1/models; otherwise fall back to built-in Claude catalog.
	if conn.APIKey != "" {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/v1/models?limit=100", nil)
		if err == nil {
			req.Header.Set("x-api-key", conn.APIKey)
			req.Header.Set("anthropic-version", "2023-06-01")
			req.Header.Set("Accept", "application/json")
			if resp, err := hc.Do(req); err == nil {
				defer resp.Body.Close()
				if resp.StatusCode == 200 {
					var payload struct {
						Data []struct {
							ID string `json:"id"`
						} `json:"data"`
					}
					if json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(&payload) == nil {
						for _, r := range payload.Data {
							if r.ID == "" {
								continue
							}
							snap.Models[r.ID] = buildAnthropicModel(r.ID)
						}
					}
				} else {
					return nil, fmt.Errorf("GET /v1/models: HTTP %d", resp.StatusCode)
				}
			} else {
				return nil, err
			}
		}
	}
	if len(snap.Models) == 0 {
		for _, id := range []string{"claude-opus-4-6", "claude-sonnet-4-6", "claude-sonnet-4-5", "claude-haiku-4-5"} {
			snap.Models[id] = buildAnthropicModel(id)
		}
	}
	return snap, nil
}

func buildAnthropicModel(id string) *catalog.Model {
	l := strings.ToLower(id)
	m := &catalog.Model{
		ID:        id,
		Owner:     "anthropic",
		Endpoint:  "chat",
		Endpoints: []string{"chat"},
		Protocols: []string{string(ProtoAnthropicMessages)},
		Context:   200000,
		ToolCall:  true,
		Vision:    true,
		Reasoning: true,
	}
	switch {
	case strings.Contains(l, "opus"):
		m.InUSD, m.OutUSD, m.CachedUSD, m.CacheWriteUSD = 15.0, 75.0, 1.5, 18.75
	case strings.Contains(l, "haiku"):
		m.InUSD, m.OutUSD, m.CachedUSD, m.CacheWriteUSD = 0.80, 4.0, 0.08, 1.0
	default: // sonnet
		m.InUSD, m.OutUSD, m.CachedUSD, m.CacheWriteUSD = 3.0, 15.0, 0.30, 3.75
	}
	return m
}
