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

func init() { register(geminiAdapter{}) }

// geminiAdapter speaks both Google Gemini's native /v1beta/models/{model}:generateContent
// API and Google's OpenAI-compatible /v1beta/openai/ endpoint.
type geminiAdapter struct{}

func (geminiAdapter) Type() string           { return "gemini" }
func (geminiAdapter) DefaultBaseURL() string { return "https://generativelanguage.googleapis.com" }
func (geminiAdapter) Protocols() []Protocol {
	return []Protocol{ProtoGeminiGenerate, ProtoOpenAIChat, ProtoEmbeddings}
}

func (geminiAdapter) PrepareRequest(req *http.Request, conn Conn, secret, inPath, wireModel string) {
	base := strings.TrimRight(conn.BaseURL, "/")
	if base == "" {
		base = "https://generativelanguage.googleapis.com"
	}
	var targetPath string
	if strings.HasPrefix(inPath, "/v1beta/models/") {
		// Rewrite /v1beta/models/<preset>:<action> -> /v1beta/models/<wireModel>:<action>
		rest := strings.TrimPrefix(inPath, "/v1beta/models/")
		if idx := strings.IndexByte(rest, ':'); idx >= 0 {
			targetPath = "/v1beta/models/" + wireModel + rest[idx:]
		} else {
			targetPath = inPath
		}
		if secret != "" {
			req.Header.Set("x-goog-api-key", secret)
			req.Header.Del("Authorization")
		}
	} else {
		// OpenAI-compatible path (/v1/chat/completions, /v1/embeddings) -> /v1beta/openai/...
		suffix := strings.TrimPrefix(inPath, "/v1")
		targetPath = "/v1beta/openai" + suffix
		if secret != "" {
			req.Header.Set("Authorization", "Bearer "+secret)
		}
	}
	if u, err := url.Parse(base + targetPath); err == nil {
		u.RawQuery = req.URL.RawQuery
		req.URL = u
		req.Host = u.Host
	}
	if conn.UserAgent != "" {
		req.Header.Set("User-Agent", conn.UserAgent)
	}
}

func (geminiAdapter) ClassifyError(status int, body []byte, hdr http.Header) ErrorAction {
	return ClassifyHTTP(status, body, hdr)
}

func (a geminiAdapter) FetchCatalog(ctx context.Context, hc *http.Client, conn Conn) (*catalog.Snapshot, error) {
	base := strings.TrimRight(conn.BaseURL, "/")
	if base == "" {
		base = a.DefaultBaseURL()
	}
	snap := &catalog.Snapshot{
		Models:  map[string]*catalog.Model{},
		Fetched: time.Now(),
	}
	if conn.APIKey != "" {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/v1beta/models?pageSize=200", nil)
		if err == nil {
			req.Header.Set("x-goog-api-key", conn.APIKey)
			req.Header.Set("Accept", "application/json")
			resp, err := hc.Do(req)
			if err != nil {
				return nil, err
			}
			defer resp.Body.Close()
			if resp.StatusCode != 200 {
				return nil, fmt.Errorf("GET /v1beta/models: HTTP %d", resp.StatusCode)
			}
			var payload struct {
				Models []struct {
					Name                       string   `json:"name"`
					InputTokenLimit            int      `json:"inputTokenLimit"`
					SupportedGenerationMethods []string `json:"supportedGenerationMethods"`
				} `json:"models"`
			}
			if err := json.NewDecoder(io.LimitReader(resp.Body, 16<<20)).Decode(&payload); err != nil {
				return nil, err
			}
			for _, r := range payload.Models {
				id := strings.TrimPrefix(r.Name, "models/")
				if id == "" {
					continue
				}
				var gen, emb bool
				for _, m := range r.SupportedGenerationMethods {
					if m == "generateContent" {
						gen = true
					}
					if m == "embedContent" {
						emb = true
					}
				}
				if !gen && !emb {
					continue
				}
				snap.Models[id] = buildGeminiModel(id, r.InputTokenLimit, emb && !gen)
			}
		}
	}
	if len(snap.Models) == 0 {
		for _, id := range []string{"gemini-2.5-pro", "gemini-2.5-flash", "gemini-2.5-flash-lite", "text-embedding-004"} {
			snap.Models[id] = buildGeminiModel(id, 1048576, strings.Contains(id, "embedding"))
		}
	}
	return snap, nil
}

func buildGeminiModel(id string, ctxLen int, isEmbed bool) *catalog.Model {
	if isEmbed {
		return &catalog.Model{
			ID: id, Owner: "google", Endpoint: "embeddings", Endpoints: []string{"embeddings"},
			Protocols: []string{string(ProtoEmbeddings)}, Context: ctxLen, InUSD: 0.0,
		}
	}
	l := strings.ToLower(id)
	m := &catalog.Model{
		ID:        id,
		Owner:     "google",
		Endpoint:  "chat",
		Endpoints: []string{"chat"},
		Protocols: []string{string(ProtoGeminiGenerate), string(ProtoOpenAIChat)},
		Context:   ctxLen,
		ToolCall:  true,
		Vision:    true,
		Reasoning: strings.Contains(l, "2.5") || strings.Contains(l, "thinking"),
	}
	switch {
	case strings.Contains(l, "flash-lite"):
		m.InUSD, m.OutUSD, m.CachedUSD = 0.075, 0.30, 0.01875
	case strings.Contains(l, "flash"):
		m.InUSD, m.OutUSD, m.CachedUSD = 0.15, 0.60, 0.0375
	case strings.Contains(l, "pro"):
		m.InUSD, m.OutUSD, m.CachedUSD = 1.25, 10.0, 0.3125
	default:
		m.InUSD, m.OutUSD, m.CachedUSD = 0.15, 0.60, 0.0375
	}
	return m
}
