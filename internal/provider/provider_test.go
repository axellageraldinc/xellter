package provider

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestKenariAdapterCatalogNormalizesToUSD(t *testing.T) {
	end := time.Now().Add(72 * time.Hour).Unix()
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/models", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("modality") == "embedding" {
			io.WriteString(w, `{"data":[{"id":"bge-m3","endpoints":["embeddings"],"pricing":{"free":false,"input":17000000000}}]}`)
			return
		}
		if r.URL.Query().Get("modality") == "systemone" {
			io.WriteString(w, `{"data":[{"id":"jev-1-14","endpoints":["systemone"],"pricing":{"free":false,"input":1700000000,"output":1700000000}}]}`)
			return
		}
		io.WriteString(w, `{"data":[{"id":"m","endpoints":["chat"],"owned_by":"o","context_length":64000,"tool_call":true,"reasoning":true,"protocols":["openai-chat","anthropic"],"modalities":{"input":["text","image"]},"pricing":{"free":false,"input":17000000000,"output":34000000000,"cache_read":1700000000}}]}`)
	})
	mux.HandleFunc("/api/public/pricing", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"free_tier":{"daily":50,"rpm":5,"next":{"daily":1000,"rpm":10},"plan":{"daily":0,"rpm":25},"threshold_idr":17000},"usd_idr_rate":17000,"items":[{"model":"m","promo":{"percent_off":50,"starts_at":1,"ends_at":%d}}]}`, end)
	})
	mux.HandleFunc("/api/plans", func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `[{"name":"Indie","price_idr":51000,"budget_5h_micro_idr":0,"budget_week_micro_idr":170000000000,"budget_month_micro_idr":340000000000,"scope_models":["m"],"free_cache_models":["m"]}]`)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	snap, err := Get("kenari").FetchCatalog(context.Background(), srv.Client(), Conn{ID: "kenari", Type: "kenari", BaseURL: srv.URL, UserAgent: "xellter-test"})
	if err != nil {
		t.Fatal(err)
	}
	m := snap.Models["m"]
	if m == nil || m.InUSD != 1.0 || m.OutUSD != 2.0 || m.CachedUSD != 0.1 {
		t.Fatalf("expected USD normalized prices (1,2,0.1), got %+v", m)
	}
	if !SupportsProtocol(m, ProtoOpenAIChat) || !SupportsProtocol(m, ProtoAnthropicMessages) || SupportsProtocol(m, ProtoGeminiGenerate) {
		t.Fatalf("unexpected protocol support: %v", m.Protocols)
	}
	if snap.Models["bge-m3"] == nil || snap.Models["bge-m3"].InUSD != 1.0 {
		t.Fatalf("embedding model: %+v", snap.Models["bge-m3"])
	}
	if snap.Models["jev-1-14"] == nil || snap.Models["jev-1-14"].Endpoint != "systemone" {
		t.Fatalf("systemone model: %+v", snap.Models["jev-1-14"])
	}
	if tier, ok := snap.HasTier("kenari"); !ok || tier.ThreshUSD != 1.0 || tier.Free.Daily != 50 {
		t.Fatalf("tier: %+v %v", tier, ok)
	}
	if pl := snap.Plan("kenari", "indie"); pl == nil || pl.BudgetWeekUSD != 10.0 || pl.BudgetMonUSD != 20.0 {
		t.Fatalf("plan: %+v", pl)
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
