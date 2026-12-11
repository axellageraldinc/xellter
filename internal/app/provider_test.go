package app_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/axellageraldinc/xellter/internal/app"
	"github.com/axellageraldinc/xellter/internal/config"
	"github.com/axellageraldinc/xellter/internal/proxy"
	"github.com/axellageraldinc/xellter/internal/rank"
)

func twoProviders(t *testing.T) (*env, *fake) {
	t.Helper()
	alt := newFake(t)
	e := setupWith(t, func(c *config.Config) {
		c.Providers[0].Keys = append(c.Providers[0].Keys,
			config.ProviderKey{Name: "multi-k", KeyEnv: "KEY_MULTI"},
			config.ProviderKey{Name: "solo-k", KeyEnv: "KEY_SOLO"},
		)
		c.Providers = append(c.Providers, config.Provider{
			ID: "alt", Type: "openai", BaseURL: alt.srv.URL, UserAgent: "test",
			Keys: []config.ProviderKey{{Name: "multi-a", KeyEnv: "ALT_KEY_MULTI"}},
		})
		c.Clients = append(c.Clients,
			config.Client{Name: "multi", Enabled: true, Purpose: "general", KeyHash: proxy.HashKey("xl-multi"),
				Names: map[string]config.ModelName{
					"own":   {Category: "chat", Preset: "cheapest", Models: []string{"cheap-b"}},
					"other": {Category: "chat", Preset: "cheapest", Models: []string{"alt/cheap-b"}},
				}},
			config.Client{Name: "solo", Enabled: true, Purpose: "general", KeyHash: proxy.HashKey("xl-solo"),
				Names: map[string]config.ModelName{"other": {Category: "chat", Preset: "cheapest", Models: []string{"alt/cheap-b"}}}},
		)
	}, nil)
	for k, v := range map[string]string{"KEY_MULTI": "secret-multi", "ALT_KEY_MULTI": "secret-alt", "KEY_SOLO": "secret-solo"} {
		if err := e.a.SetSecret(k, v); err != nil {
			t.Fatal(err)
		}
	}
	return e, alt
}

// lastFor is the latest call for a model. The background key probes call the fakes too, so "the last call" is not
// the request a test just made.
func lastFor(f *fake, model string) call {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := len(f.calls) - 1; i >= 0; i-- {
		if f.calls[i].Model == model {
			return f.calls[i]
		}
	}
	return call{}
}

const hi = `{"messages":[{"role":"user","content":"hi"}]}`

// A model of the built-in provider is served by its upstream with its key, and a model of another provider by
// that provider's upstream, under the name that provider knows, with that provider's key.
func TestEachModelGoesToItsOwnProvider(t *testing.T) {
	e, alt := twoProviders(t)

	resp, body := e.post(t, "xl-multi", "/v1/chat/completions", strings.Replace(hi, "{", `{"model":"own",`, 1))
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("own: %d %s", resp.StatusCode, body)
	}
	if got := lastFor(e.f, "cheap-b"); got.Model != "cheap-b" || got.Auth == "" || got.Auth == "Bearer secret-alt" {
		t.Fatalf("first provider saw %+v", got)
	}
	if alt.count("cheap-b") != 0 {
		t.Fatal("the other provider was called for a model of kenari")
	}

	before := e.f.count("cheap-b")
	resp, body = e.post(t, "xl-multi", "/v1/chat/completions", strings.Replace(hi, "{", `{"model":"other",`, 1))
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("other: %d %s", resp.StatusCode, body)
	}
	if got := lastFor(alt, "cheap-b"); got.Model != "cheap-b" || got.Auth != "Bearer secret-alt" {
		t.Fatalf("the second provider saw %+v: it must get the bare model name and its own key", got)
	}
	if e.f.count("cheap-b") != before {
		t.Fatal("kenari was called for a model of the second provider")
	}
	if got := resp.Header.Get("X-Xellter-Model"); got != "alt/cheap-b" {
		t.Fatalf("the model that served is named %q, want alt/cheap-b", got)
	}
}

// A key is never used for another provider's model: if a second provider has no key,
// requests never send the first provider's key to it; free models of the first provider still answer.
func TestAKeyOfAnotherProviderIsNotUsed(t *testing.T) {
	alt := newFake(t)
	e := setupWith(t, func(c *config.Config) {
		c.Providers = append(c.Providers, config.Provider{
			ID: "alt", Type: "openai", BaseURL: alt.srv.URL, UserAgent: "test",
		})
		c.Clients = append(c.Clients,
			config.Client{Name: "solo", Enabled: true, Purpose: "general", KeyHash: proxy.HashKey("xl-solo"),
				Names: map[string]config.ModelName{"other": {Category: "chat", Preset: "cheapest", Models: []string{"alt/cheap-b", "free-a:free"}}}},
		)
	}, nil)
	resp, body := e.post(t, "xl-solo", "/v1/chat/completions", strings.Replace(hi, "{", `{"model":"other",`, 1))
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("%d %s", resp.StatusCode, body)
	}
	if got := resp.Header.Get("X-Xellter-Model"); got != "free-a:free" {
		t.Fatalf("served by %q, want the free model of the keyed provider", got)
	}
	if alt.count("cheap-b") != 0 || alt.count("free-a:free") != 0 {
		t.Fatal("a request reached the second provider although it has no key")
	}
	rk := e.a.Rt.Rankings()[rank.Key("solo", "other")]
	if rk == nil {
		t.Fatal("no ranking")
	}
	found := false
	for _, r := range rk.Rejected {
		if r.Model == "alt/cheap-b" {
			found = true
		}
	}
	if !found {
		t.Fatalf("the model without a key must be rejected with a reason: %+v", rk.Rejected)
	}
}

func TestDuplicateProviderIDIsRefused(t *testing.T) {
	cfg := config.Default()
	cfg.Providers = []config.Provider{
		{ID: "openai", Type: "openai", BaseURL: "https://api.openai.com"},
		{ID: "openai", Type: "openai", BaseURL: "https://api.openai.com"},
	}
	if err := config.Normalize(cfg); err == nil {
		t.Fatal("duplicate provider id must be refused")
	}
}

func TestProviderTypeChangeRebuildsCatalogSource(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{
			"data": [{
				"id": "anthropic/claude-sonnet-4",
				"context_length": 200000,
				"architecture": {"modality": "text->text", "input_modalities": ["text"]},
				"pricing": {"prompt": "0.000003", "completion": "0.000015"},
				"supported_parameters": ["tools"]
			}]
		}`))
	}))
	defer srv.Close()

	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "xellter.yaml")
	cfg := config.Default()
	cfg.Server.DataDir = filepath.Join(dir, "data")
	cfg.Server.SecretsFile = filepath.Join(dir, "secrets.env")
	cfg.Server.AuthRecord = filepath.Join(dir, "auth.json")
	cfg.Providers = []config.Provider{{
		ID: "or", Type: "openai", BaseURL: srv.URL + "/api/v1", UserAgent: "test",
	}}
	if err := config.Save(cfgPath, cfg, nil); err != nil {
		t.Fatalf("save: %v", err)
	}

	a, err := app.New(cfgPath, nil)
	if err != nil {
		t.Fatalf("app.New: %v", err)
	}
	defer a.Close()

	if err := a.Cat.Refresh(context.Background()); err != nil {
		t.Fatalf("initial refresh: %v", err)
	}
	if m := a.Cat.Snapshot().Models["or/anthropic/claude-sonnet-4"]; m == nil || !m.Free {
		t.Fatalf("expected openai adapter to misparse string pricing as free, got %+v", m)
	}

	next := *a.Cfg()
	next.Providers = []config.Provider{{
		ID: "or", Type: "openrouter", BaseURL: srv.URL + "/api/v1", UserAgent: "test",
	}}
	if err := a.Apply(&next); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if err := a.Cat.Refresh(context.Background()); err != nil {
		t.Fatalf("refresh after type change: %v", err)
	}
	m := a.Cat.Snapshot().Models["or/anthropic/claude-sonnet-4"]
	if m == nil || m.Free || m.InUSD != 3 || m.OutUSD != 15 {
		t.Fatalf("expected openrouter adapter after Apply, got %+v", m)
	}
}
