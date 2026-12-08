// Package provider defines the pluggable upstream adapter interface and
// registry. Every provider-specific wire detail (catalog fetching, USD price
// normalization, auth headers, URL rewriting, error classification, and
// optional key probing or account polling) lives in its adapter here.
package provider

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/axellageraldinc/xellter/internal/catalog"
)

// Protocol names a wire protocol an upstream accepts.
type Protocol string

const (
	ProtoOpenAIChat        Protocol = "openai_chat"         // POST /v1/chat/completions
	ProtoAnthropicMessages Protocol = "anthropic_messages"  // POST /v1/messages
	ProtoOpenAIResponses   Protocol = "openai_responses"    // POST /v1/responses
	ProtoGeminiGenerate    Protocol = "gemini_generate"     // POST /v1beta/models/{model}:generateContent | :streamGenerateContent
	ProtoEmbeddings        Protocol = "embeddings"          // POST /v1/embeddings
	ProtoImages            Protocol = "images"              // POST /v1/images/*
	ProtoAudioSpeech       Protocol = "audio_speech"        // POST /v1/audio/speech
	ProtoAudioTranscribe   Protocol = "audio_transcription" // POST /v1/audio/transcriptions
	ProtoVideos            Protocol = "videos"              // POST /v1/videos*
	ProtoMusic             Protocol = "music"               // POST /v1/music*
	ProtoRerank            Protocol = "rerank"              // POST /v1/rerank
	ProtoSystemOne         Protocol = "systemone"           // POST /v1/systemone*
)

// ProtocolOfPath maps an incoming proxy path to its wire protocol.
func ProtocolOfPath(p string) Protocol {
	switch {
	case strings.HasPrefix(p, "/v1/chat/completions"):
		return ProtoOpenAIChat
	case strings.HasPrefix(p, "/v1/messages"):
		return ProtoAnthropicMessages
	case strings.HasPrefix(p, "/v1/responses"):
		return ProtoOpenAIResponses
	case strings.HasPrefix(p, "/v1beta/models/") && (strings.Contains(p, ":generateContent") || strings.Contains(p, ":streamGenerateContent")):
		return ProtoGeminiGenerate
	case strings.HasPrefix(p, "/v1/embeddings"):
		return ProtoEmbeddings
	case strings.HasPrefix(p, "/v1/images/"):
		return ProtoImages
	case strings.HasPrefix(p, "/v1/audio/speech"):
		return ProtoAudioSpeech
	case strings.HasPrefix(p, "/v1/audio/transcriptions"), strings.HasPrefix(p, "/v1/audio/translations"):
		return ProtoAudioTranscribe
	case strings.HasPrefix(p, "/v1/videos"):
		return ProtoVideos
	case strings.HasPrefix(p, "/v1/music"):
		return ProtoMusic
	case strings.HasPrefix(p, "/v1/rerank"):
		return ProtoRerank
	case strings.HasPrefix(p, "/v1/systemone"):
		return ProtoSystemOne
	default:
		return ""
	}
}

// ModalityOfPath maps an incoming proxy path to a preset category.
func ModalityOfPath(p string) string {
	switch ProtocolOfPath(p) {
	case ProtoOpenAIChat, ProtoAnthropicMessages, ProtoOpenAIResponses, ProtoGeminiGenerate:
		return "chat"
	case ProtoEmbeddings:
		return "embeddings"
	case ProtoImages:
		return "images"
	case ProtoAudioSpeech:
		return "audio_speech"
	case ProtoAudioTranscribe:
		return "audio_transcription"
	case ProtoVideos:
		return "videos"
	case ProtoMusic:
		return "music"
	case ProtoRerank:
		return "rerank"
	case ProtoSystemOne:
		return "systemone"
	default:
		return ""
	}
}

// SupportsProtocol reports whether m natively accepts proto.
// Local models or models without an explicit Protocols list are assumed to
// support the protocol matching their Endpoint category.
func SupportsProtocol(m *catalog.Model, proto Protocol) bool {
	if m == nil || proto == "" {
		return true
	}
	if len(m.Protocols) == 0 {
		return true
	}
	want := string(proto)
	for _, p := range m.Protocols {
		if p == want {
			return true
		}
		// Legacy / kenari protocol aliases.
		switch proto {
		case ProtoOpenAIChat:
			if p == "openai" || p == "openai-chat" || p == "chat" {
				return true
			}
		case ProtoAnthropicMessages:
			if p == "anthropic" || p == "messages" {
				return true
			}
		case ProtoOpenAIResponses:
			if p == "responses" || p == "openai-responses" {
				return true
			}
		case ProtoGeminiGenerate:
			if p == "gemini" || p == "google" {
				return true
			}
		}
	}
	return false
}

// Conn holds the connection parameters passed to a provider adapter.
type Conn struct {
	ID         string
	Type       string
	BaseURL    string
	UserAgent  string
	APIKey     string  // any model key for this provider (used by adapters whose /models endpoint needs auth)
	AccountKey string  // optional read-only account key (e.g. kenari)
	Currency   string  // "" = adapter default
	USDPerUnit float64 // optional explicit FX override
	USDIDR     float64 // fallback IDR-per-USD rate (default catalog.DefaultUSDIDR)
}

// ErrorKind classifies an upstream HTTP error for retry/cooldown/eviction decisions.
type ErrorKind string

const (
	ErrTransient       ErrorKind = "transient"       // 5xx or upstream transient 429: retry next model, may evict
	ErrRateLimitKey    ErrorKind = "rate_limit_key"  // per-key rate limit cooldown
	ErrRateLimitAcct   ErrorKind = "rate_limit_acct" // account-wide rate limit cooldown
	ErrFreeQuotaDaily  ErrorKind = "free_quota_daily"
	ErrFreeQuotaRPM    ErrorKind = "free_quota_rpm"
	ErrPlanLimit       ErrorKind = "plan_limit"
	ErrBalanceEmpty    ErrorKind = "balance_empty"
	ErrAuth            ErrorKind = "auth"
	ErrModelNotAllowed ErrorKind = "model_not_allowed"
	ErrClient          ErrorKind = "client" // 4xx caller bug: do not evict or cool down
)

// ErrorAction tells upstream.Pool and proxy.Server how to react to an upstream error.
type ErrorAction struct {
	Kind          ErrorKind
	Cooldown      time.Duration
	Retriable     bool
	Evict         bool
	AllowedModels []string // populated by providers that report allowed models on 400 (e.g. kenari)
	Detail        string
}

// PlanWindow is one subscription budget window reported by an AccountPoller, in USD.
type PlanWindow struct {
	BudgetUSD    float64
	UsedUSD      float64
	RemainingUSD float64
	UsedFrac     float64
	ResetsAt     time.Time
}

// AccountSnapshot is optional account-level balance and plan state reported by an AccountPoller.
type AccountSnapshot struct {
	HasBalance bool
	BalanceUSD float64
	PlanName   string
	FiveHour   PlanWindow
	Week       PlanWindow
	Month      PlanWindow
}

// Adapter is the contract every provider type implements.
type Adapter interface {
	Type() string
	DefaultBaseURL() string
	Protocols() []Protocol
	FetchCatalog(ctx context.Context, hc *http.Client, conn Conn) (*catalog.Snapshot, error)
	// PrepareRequest configures the outgoing upstream request URL and auth headers.
	// inPath is the incoming request path (e.g. /v1/chat/completions or /v1beta/models/x:generateContent).
	PrepareRequest(req *http.Request, conn Conn, secret, inPath, wireModel string)
	ClassifyError(status int, body []byte, hdr http.Header) ErrorAction
}

// AccountPoller is an optional capability for providers that expose account
// balance and/or subscription quota endpoints (e.g. kenari, openrouter).
type AccountPoller interface {
	PollAccount(ctx context.Context, hc *http.Client, conn Conn) (*AccountSnapshot, error)
}

// KeyProber is an optional capability for providers whose keys carry server-side
// model allow-lists that can be discovered by probing (e.g. kenari).
type KeyProber interface {
	ProbeKey(ctx context.Context, hc *http.Client, conn Conn, secret string) (allowed []string, restricted bool, err error)
}

var registry = map[string]Adapter{}

func register(a Adapter) {
	registry[a.Type()] = a
}

// Get returns the adapter for typ, falling back to openai if unknown.
func Get(typ string) Adapter {
	if a, ok := registry[strings.ToLower(strings.TrimSpace(typ))]; ok {
		return a
	}
	return registry["openai"]
}

// Has reports whether typ is a registered provider type.
func Has(typ string) bool {
	_, ok := registry[strings.ToLower(strings.TrimSpace(typ))]
	return ok
}

// Types returns all supported provider types in display order.
func Types() []string {
	return []string{"openai", "openrouter", "anthropic", "gemini", "typesafe", "kenari"}
}

// DefaultBaseURL returns the default base URL for a provider type.
func DefaultBaseURL(typ string) string {
	return Get(typ).DefaultBaseURL()
}

// joinV1Base joins a provider BaseURL with a /v1/... path, avoiding a doubled
// /v1/v1 when the user pasted a base URL that already ends with /v1.
func joinV1Base(base, def, inPath string) string {
	b := strings.TrimRight(strings.TrimSpace(base), "/")
	if b == "" {
		b = strings.TrimRight(def, "/")
	}
	if strings.HasSuffix(b, "/v1") && (inPath == "/v1" || strings.HasPrefix(inPath, "/v1/")) {
		b = strings.TrimSuffix(b, "/v1")
	}
	return b + inPath
}

// ParseErrorBody extracts (code, message) from common OpenAI/Anthropic/Google error JSON.
func ParseErrorBody(body []byte) (code, msg string) {
	var e struct {
		Error struct {
			Code    any    `json:"code"`
			Type    string `json:"type"`
			Message string `json:"message"`
			Status  string `json:"status"`
		} `json:"error"`
		Message string `json:"message"`
	}
	if json.Unmarshal(body, &e) == nil {
		switch v := e.Error.Code.(type) {
		case string:
			code = v
		case float64:
			code = strconv.Itoa(int(v))
		}
		if code == "" {
			code = e.Error.Type
		}
		if code == "" {
			code = e.Error.Status
		}
		msg = e.Error.Message
		if msg == "" {
			msg = e.Message
		}
	}
	return code, msg
}

// RetryAfter parses an HTTP Retry-After header (seconds or HTTP-date).
func RetryAfter(hdr http.Header) time.Duration {
	if hdr == nil {
		return 0
	}
	v := strings.TrimSpace(hdr.Get("Retry-After"))
	if v == "" {
		return 0
	}
	if secs, err := strconv.Atoi(v); err == nil && secs > 0 {
		return time.Duration(secs) * time.Second
	}
	if t, err := http.ParseTime(v); err == nil {
		if d := time.Until(t); d > 0 {
			return d
		}
	}
	return 0
}

// ClassifyHTTP is the default provider-agnostic HTTP error classifier.
func ClassifyHTTP(status int, body []byte, hdr http.Header) ErrorAction {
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
	case status == 401 || status == 403:
		return ErrorAction{Kind: ErrAuth, Cooldown: 10 * time.Minute, Retriable: true, Detail: detail}
	case status == 402:
		return ErrorAction{Kind: ErrBalanceEmpty, Cooldown: 5 * time.Minute, Retriable: true, Detail: detail}
	case status == 429:
		d := RetryAfter(hdr)
		if d <= 0 {
			d = 30 * time.Second
		}
		return ErrorAction{Kind: ErrRateLimitKey, Cooldown: d, Retriable: true, Detail: detail}
	case status >= 500 || status == 408:
		return ErrorAction{Kind: ErrTransient, Retriable: true, Evict: true, Detail: detail}
	default:
		return ErrorAction{Kind: ErrClient, Retriable: false, Detail: detail}
	}
}

func protoStrings(ps []Protocol) []string {
	out := make([]string, len(ps))
	for i, p := range ps {
		out[i] = string(p)
	}
	return out
}
