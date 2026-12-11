package provider

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/axellageraldinc/xellter/internal/catalog"
)

func TestOpenAIAdapterCatalogAndPrepareRequest(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/models", func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"data":[{"id":"gpt-4o-mini","owned_by":"openai","context_length":128000},{"id":"text-embedding-3-small","owned_by":"openai"}]}`)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	snap, err := Get("openai").FetchCatalog(context.Background(), srv.Client(), Conn{ID: "oa", Type: "openai", BaseURL: srv.URL + "/v1", APIKey: "sk-test"})
	if err != nil {
		t.Fatal(err)
	}
	m := snap.Models["gpt-4o-mini"]
	if m == nil || m.InUSD <= 0 || !SupportsProtocol(m, ProtoOpenAIChat) || !SupportsProtocol(m, ProtoOpenAIResponses) {
		t.Fatalf("unexpected chat model: %+v", m)
	}
	if emb := snap.Models["text-embedding-3-small"]; emb == nil || emb.Endpoint != "embeddings" {
		t.Fatalf("unexpected embedding model: %+v", emb)
	}
}

func TestGeminiPrepareRequestRewritesPathAndAuth(t *testing.T) {
	ad := Get("gemini")
	conn := Conn{ID: "gem", Type: "gemini", BaseURL: "https://generativelanguage.googleapis.com"}

	// Native generateContent path
	req, _ := http.NewRequest(http.MethodPost, "http://localhost/v1beta/models/my-preset:streamGenerateContent?alt=sse", nil)
	ad.PrepareRequest(req, conn, "secret-key", "/v1beta/models/my-preset:streamGenerateContent", "gemini-2.5-flash")
	if req.URL.Path != "/v1beta/models/gemini-2.5-flash:streamGenerateContent" || req.URL.RawQuery != "alt=sse" {
		t.Fatalf("unexpected gemini URL: %s", req.URL.String())
	}
	if req.Header.Get("x-goog-api-key") != "secret-key" {
		t.Fatalf("missing x-goog-api-key")
	}

	// OpenAI-compatible path
	req2, _ := http.NewRequest(http.MethodPost, "http://localhost/v1/chat/completions", nil)
	ad.PrepareRequest(req2, conn, "secret-key", "/v1/chat/completions", "gemini-2.5-flash")
	if req2.URL.Path != "/v1beta/openai/chat/completions" || req2.Header.Get("Authorization") != "Bearer secret-key" {
		t.Fatalf("unexpected gemini openai-compat req: %s auth=%s", req2.URL.String(), req2.Header.Get("Authorization"))
	}
}

func TestProtocolAndModalityOfPath(t *testing.T) {
	cases := []struct {
		path, mod string
		proto     Protocol
	}{
		{"/v1/chat/completions", "chat", ProtoOpenAIChat},
		{"/v1/messages", "chat", ProtoAnthropicMessages},
		{"/v1/responses", "chat", ProtoOpenAIResponses},
		{"/v1beta/models/x:generateContent", "chat", ProtoGeminiGenerate},
		{"/v1beta/models/x:streamGenerateContent", "chat", ProtoGeminiGenerate},
		{"/v1/embeddings", "embeddings", ProtoEmbeddings},
		{"/v1/rerank", "rerank", ProtoRerank},
		{"/v1/systemone", "systemone", ProtoSystemOne},
		{"/v1/images/generations", "images", ProtoImages},
		{"/v1/audio/speech", "audio_speech", ProtoAudioSpeech},
		{"/v1/audio/transcriptions", "audio_transcription", ProtoAudioTranscribe},
	}
	for _, tc := range cases {
		if got := ModalityOfPath(tc.path); got != tc.mod {
			t.Errorf("ModalityOfPath(%q) = %q, want %q", tc.path, got, tc.mod)
		}
		if got := ProtocolOfPath(tc.path); got != tc.proto {
			t.Errorf("ProtocolOfPath(%q) = %q, want %q", tc.path, got, tc.proto)
		}
	}
}

func TestJoinV1BaseAndSubQModels(t *testing.T) {
	if got := joinV1Base("https://api.subq.ai/v1", "https://api.openai.com", "/v1/responses"); got != "https://api.subq.ai/v1/responses" {
		t.Fatalf("doubled /v1: got %q", got)
	}
	if got := joinV1Base("https://api.subq.ai/", "https://api.openai.com", "/v1/models"); got != "https://api.subq.ai/v1/models" {
		t.Fatalf("clean base: got %q", got)
	}
	ep, protos := inferOpenAIModel("subq-snap-1.3")
	if ep != "systemone" || len(protos) != 1 || protos[0] != string(ProtoSystemOne) {
		t.Fatalf("subq-snap inference: ep=%q protos=%v", ep, protos)
	}
	ep, protos = inferOpenAIModel("subq-savant-1.4")
	if ep != "chat" || len(protos) != 2 {
		t.Fatalf("subq-savant inference: ep=%q protos=%v", ep, protos)
	}
}

func TestSupportsProtocolAliases(t *testing.T) {
	m := &catalog.Model{
		ID:        "deepseek-v4-1-flash",
		Protocols: []string{"openai-chat", "openai-responses", "anthropic-messages"},
	}
	for _, proto := range []Protocol{ProtoOpenAIChat, ProtoOpenAIResponses, ProtoAnthropicMessages} {
		if !SupportsProtocol(m, proto) {
			t.Errorf("expected model with %v to support %q", m.Protocols, proto)
		}
	}
	if SupportsProtocol(m, ProtoGeminiGenerate) {
		t.Errorf("expected model with %v not to support %q", m.Protocols, ProtoGeminiGenerate)
	}
}
