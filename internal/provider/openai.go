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

func (a openaiAdapter) FetchCatalog(ctx context.Context, hc *http.Client, conn Conn) (*catalog.Snapshot, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, joinV1Base(conn.BaseURL, a.DefaultBaseURL(), "/v1/models"), nil)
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
		return nil, fmt.Errorf("GET /v1/models: HTTP %d", resp.StatusCode)
	}
	var payload struct {
		Data []struct {
			ID            string `json:"id"`
			OwnedBy       string `json:"owned_by"`
			ContextLength int    `json:"context_length"`
		} `json:"data"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 16<<20)).Decode(&payload); err != nil {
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
		ep, protos := inferOpenAIModel(r.ID)
		m := &catalog.Model{
			ID:        r.ID,
			Owner:     r.OwnedBy,
			Endpoint:  ep,
			Endpoints: []string{ep},
			Protocols: protos,
			Context:   r.ContextLength,
			ToolCall:  ep == "chat",
		}
		if p, ok := lookupOpenAIPrice(r.ID); ok {
			m.InUSD, m.OutUSD, m.CachedUSD = p.in, p.out, p.cached
			if m.Context == 0 {
				m.Context = p.ctx
			}
			m.Vision = p.vision
			m.Reasoning = p.reasoning
		}
		snap.Models[m.ID] = m
	}
	return snap, nil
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
