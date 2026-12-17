package proxy

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/axellageraldinc/xellter/internal/catalog"
	"github.com/axellageraldinc/xellter/internal/config"
	"github.com/axellageraldinc/xellter/internal/route"
	"github.com/axellageraldinc/xellter/internal/store"
	"github.com/axellageraldinc/xellter/internal/upstream"
)

type testSnapSource struct{ snap *catalog.Snapshot }

func (s testSnapSource) Fetch(context.Context) (*catalog.Snapshot, error) { return s.snap, nil }

func TestCooldownFailuresEvictAndResetPresetPool(t *testing.T) {
	// Mock upstream for model "a" (succeeds once pool resets) and model "b" (returns 429).
	upA := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"1","choices":[{"message":{"role":"assistant","content":"ok from a"}}]}`))
	}))
	defer upA.Close()

	upB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Retry-After", "60")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"error":{"message":"rate limit exceeded: free-models-per-day"}}`))
	}))
	defer upB.Close()

	cfg := config.Default()
	cfg.Routing.EvictErrors = 3
	cfg.Routing.EvictWindowMin = 1
	cfg.Routing.EvictCooldownMin = 5
	cfg.Routing.Retries = 0
	cfg.Providers = []config.Provider{
		{ID: "pa", Type: "openai", BaseURL: upA.URL, Keys: []config.ProviderKey{{Name: "ka", KeyEnv: "KEY_A"}}},
		{ID: "pb", Type: "openai", BaseURL: upB.URL, Keys: []config.ProviderKey{{Name: "kb", KeyEnv: "KEY_B"}}},
	}
	cfg.Clients = []config.Client{
		{
			Name:    "cli",
			Enabled: true,
			Purpose: "general",
			KeyHash: fmt.Sprintf("%x", sha256.Sum256([]byte("cli-key"))),
			Names: map[string]config.ModelName{
				"text": {Category: "chat", Preset: "cheapest", Models: []string{"a", "b"}},
			},
		},
	}

	snap := &catalog.Snapshot{
		Models: map[string]*catalog.Model{
			"a": {ID: "a", Owner: "test", Provider: "pa", Endpoint: "chat", Endpoints: []string{"chat"}, Context: 128000, InUSD: 1, OutUSD: 1},
			"b": {ID: "b", Owner: "test", Provider: "pb", Endpoint: "chat", Endpoints: []string{"chat"}, Context: 128000, InUSD: 2, OutUSD: 2},
		},
	}
	cat := catalog.New(testSnapSource{snap: snap}, nil)
	if err := cat.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}

	pool := upstream.NewPool()
	pool.Reload(cfg, map[string]string{"KEY_A": "secret-a", "KEY_B": "secret-b"}, nil)

	st, err := store.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	rt := route.New(cfg, cat, pool, st)
	rt.Recompute(now)

	srv := New(cfg, cat, pool, rt, st)
	srv.Now = func() time.Time { return now }

	// Pre-evict model "a" so "b" is the only model in SERVING NOW.
	for range 3 {
		if evicted := rt.FailedWhy("cli", "text", "a", "upstream 500", now); evicted {
			break
		}
	}
	if ev := rt.Evictions("cli", "text", now); len(ev) != 1 || ev["a"].IsZero() {
		t.Fatalf("expected only model a evicted, got %+v", ev)
	}

	doReq := func() *httptest.ResponseRecorder {
		body, _ := json.Marshal(map[string]any{
			"model":    "text",
			"messages": []map[string]string{{"role": "user", "content": "hi"}},
		})
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(body))
		req.Header.Set("Authorization", "Bearer cli-key")
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		return rec
	}

	// Request 1: hits upB -> 429 -> puts up-b in key cooldown + 1st failure on "b".
	if rec := doReq(); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("req 1: expected 429, got %d (%s)", rec.Code, rec.Body.String())
	}

	// Request 2: up-b is in key cooldown and "a" was evicted, so the preset pool resets
	// and falls back to model "a", which serves 200 OK.
	if rec := doReq(); rec.Code != http.StatusOK {
		t.Fatalf("req 2: expected 200 from reset pool model a, got %d (%s)", rec.Code, rec.Body.String())
	}

	if ev := rt.Evictions("cli", "text", now); len(ev) != 0 {
		t.Fatalf("expected preset pool to reset all evictions, got %+v", ev)
	}
}
