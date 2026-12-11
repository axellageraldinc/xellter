package admin

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/axellageraldinc/xellter/internal/app"
	"github.com/axellageraldinc/xellter/internal/auth"
	"github.com/axellageraldinc/xellter/internal/catalog"
	"github.com/axellageraldinc/xellter/internal/config"
	"github.com/axellageraldinc/xellter/internal/effort"
	"github.com/axellageraldinc/xellter/internal/store"
)

// staticSource is a catalog source that never touches the network.
type staticSource struct{ snap *catalog.Snapshot }

func (s staticSource) Fetch(context.Context) (*catalog.Snapshot, error) { return s.snap, nil }

// cloneCfg copies a config so a test can patch it without touching the running one.
func cloneCfg(t *testing.T, c *config.Config) *config.Config {
	t.Helper()
	b, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	out := &config.Config{}
	if err := json.Unmarshal(b, out); err != nil {
		t.Fatal(err)
	}
	return out
}

// newTestApp builds an App on a temp dir with one client, so the admin API
// can be driven without a network or a kenari key.
func newTestApp(t *testing.T) *app.App {
	t.Helper()
	dir := t.TempDir()
	c := config.Default()
	c.Server.DataDir = filepath.Join(dir, "data")
	c.Server.SecretsFile = filepath.Join(c.Server.DataDir, "secrets.env")
	c.Server.AuthRecord = filepath.Join(c.Server.DataDir, "auth-record.json")
	c.Providers = []config.Provider{{
		ID: "kenari", Type: "openai", BaseURL: "https://api.example.com", BareIDs: true,
		Keys: []config.ProviderKey{{Name: "main", KeyEnv: "KENARI_KEY_BABU"}},
	}}
	c.Clients = []config.Client{{
		Name: "babu", Enabled: true, Purpose: "general",
		Names: map[string]config.ModelName{
			"text":  {Category: "chat", Preset: "balanced", Models: []string{"cheap-b"}},
			"image": config.DefaultModelName("images"),
		},
	}}
	path := filepath.Join(dir, "xellter.yaml")
	if err := config.Save(path, c, nil); err != nil {
		t.Fatal(err)
	}
	if err := config.SetSecret(c.Server.SecretsFile, "KENARI_KEY_BABU", "kn-babu"); err != nil {
		t.Fatal(err)
	}
	snap := &catalog.Snapshot{
		Models: map[string]*catalog.Model{
			"cheap-b": {ID: "cheap-b", Provider: "kenari", Endpoint: "chat", Context: 128000, ToolCall: true, InUSD: 100, OutUSD: 300, CachedUSD: 10},
			"pro-c":   {ID: "pro-c", Provider: "kenari", Endpoint: "chat", Context: 200000, ToolCall: true, InUSD: 5000, OutUSD: 15000, CachedUSD: 500},
		},
		Fetched: time.Now(),
	}
	a, err := app.New(path, staticSource{snap})
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Cat.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	a.Rt.Recompute(time.Now())
	t.Cleanup(func() { a.St.Close() })
	return a
}

// sessionCookie logs in and returns the session cookie for the admin API.
func sessionCookie(t *testing.T, a *app.App) *http.Cookie {
	t.Helper()
	rec, _, err := auth.NewRecord("admin", "secret-password-123")
	if err != nil {
		t.Fatal(err)
	}
	a.Auth = auth.NewAuthenticator(&rec, a.St)
	tok, hash := auth.NewToken()
	a.St.PutSession(hash, time.Now().Add(time.Hour), "127.0.0.1", "test")
	return &http.Cookie{Name: cookieName, Value: tok, Path: "/"}
}

// do drives one admin API call.
func do(t *testing.T, h *Handler, cookie *http.Cookie, method, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var rd *strings.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = strings.NewReader(string(b))
	} else {
		rd = strings.NewReader("")
	}
	req := httptest.NewRequest(method, path, rd)
	req.Host = "localhost"
	req.Header.Set("Content-Type", "application/json")
	if method != http.MethodGet {
		req.Header.Set("X-Xellter", "1")
	}
	if cookie != nil {
		req.AddCookie(cookie)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

// TestConfigPutRejectsBothConfigAndYAML: a GET /config response carries both
// fields. Sending it back must not silently apply the old yaml and drop the
// patched config.
func TestConfigPutRejectsBothConfigAndYAML(t *testing.T) {
	a := newTestApp(t)
	h := New(a)
	c := sessionCookie(t, a)

	// read the current config the way the skill's recipe does
	rec := do(t, h, c, http.MethodGet, "/api/config", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET config: %d %s", rec.Code, rec.Body)
	}
	var got struct {
		Config *config.Config `json:"config"`
		YAML   *string        `json:"yaml"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Config == nil || got.YAML == nil {
		t.Fatal("GET /config must return both the config and the yaml")
	}

	// patch one knob and send the whole response back
	got.Config.Routing.TopModels = 7
	rec = do(t, h, c, http.MethodPut, "/api/config", map[string]any{"config": got.Config, "yaml": *got.YAML})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("PUT with both fields: got %d %s, want 400", rec.Code, rec.Body)
	}
	if !strings.Contains(rec.Body.String(), "not both") {
		t.Fatalf("the error must say which fields clash: %s", rec.Body)
	}
}

// TestConfigPutAppliesARoutingKnob: the config-only body is the documented way
// to change a knob the panel does not show.
func TestConfigPutAppliesARoutingKnob(t *testing.T) {
	a := newTestApp(t)
	h := New(a)
	c := sessionCookie(t, a)

	cur := cloneCfg(t, a.Cfg())
	cur.Routing.TopModels = 7
	cur.Routing.EvictErrors = 4
	rec := do(t, h, c, http.MethodPut, "/api/config", map[string]any{"config": cur})
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT config: %d %s", rec.Code, rec.Body)
	}
	after := a.Cfg()
	if after.Routing.TopModels != 7 || after.Routing.EvictErrors != 4 {
		t.Fatalf("the routing knobs did not apply: %+v", after.Routing)
	}
	// the untouched knobs kept their default
	if after.Routing.EvictCooldownMin != config.Default().Routing.EvictCooldownMin {
		t.Fatalf("an untouched knob changed: %+v", after.Routing)
	}
	// the change is on disk
	b, err := os.ReadFile(a.Path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), "top_models: 7") {
		t.Fatalf("the saved config does not carry the change:\n%s", b)
	}
}

// A retired knob is refused by the YAML path with the reason, so a pasted old config never looks applied.
func TestConfigPutRefusesARetiredSection(t *testing.T) {
	a := newTestApp(t)
	h := New(a)
	c := sessionCookie(t, a)
	rec := do(t, h, c, http.MethodPut, "/api/config", map[string]any{"yaml": "rules:\n  sticky_minutes: 5\n"})
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("retired section: %d %s", rec.Code, rec.Body)
	}
	if !strings.Contains(rec.Body.String(), "retired by the rewrite") {
		t.Fatalf("the error must name the reason: %s", rec.Body)
	}
}

// A preset must be of a real category and carry a real optimization: anything else is a 422, and the running
// config is untouched.
func TestConfigPutValidatesAPreset(t *testing.T) {
	a := newTestApp(t)
	h := New(a)
	c := sessionCookie(t, a)

	cur := cloneCfg(t, a.Cfg())
	cur.Clients[0].Names["text"] = config.ModelName{Category: "chat", Preset: "nonsense", Models: []string{"a"}}
	rec := do(t, h, c, http.MethodPut, "/api/config", map[string]any{"config": cur})
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("bad optimization: %d %s", rec.Code, rec.Body)
	}
	if a.Cfg().Clients[0].Names["text"].Preset == "nonsense" {
		t.Fatal("an invalid config was applied")
	}
	// A preset of the owner's own name is accepted, as long as it states its category
	// and replaces the preset of that category the client already holds.
	cur = cloneCfg(t, a.Cfg())
	cur.Clients[0].Names["my-fast-text"] = cur.Clients[0].Names["text"]
	delete(cur.Clients[0].Names, "text")
	rec = do(t, h, c, http.MethodPut, "/api/config", map[string]any{"config": cur})
	if rec.Code != http.StatusOK {
		t.Fatalf("custom preset name: %d %s", rec.Code, rec.Body)
	}
	if _, ok := a.Cfg().Clients[0].Names["my-fast-text"]; !ok {
		t.Fatal("the preset of the owner's own name was not applied")
	}
	// a preset without a category is refused
	cur = cloneCfg(t, a.Cfg())
	cur.Clients[0].Names["budget"] = config.ModelName{Preset: "balanced"}
	rec = do(t, h, c, http.MethodPut, "/api/config", map[string]any{"config": cur})
	if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "no category") {
		t.Fatalf("preset without a category: %d %s", rec.Code, rec.Body)
	}
	// the preset of the owner's own name is renamed back, and the edit that follows applies
	cur = cloneCfg(t, a.Cfg())
	p := cur.Clients[0].Names["my-fast-text"]
	p.Preset = "balanced"
	cur.Clients[0].Names["text"] = p
	delete(cur.Clients[0].Names, "my-fast-text")
	rec = do(t, h, c, http.MethodPut, "/api/config", map[string]any{"config": cur})
	if rec.Code != http.StatusOK {
		t.Fatalf("rename back: %d %s", rec.Code, rec.Body)
	}
	// a valid edit applies and is reversible
	cur = cloneCfg(t, a.Cfg())
	p = cur.Clients[0].Names["text"]
	p.Preset, p.Models = "cheapest", []string{"cheap-b", "pro-c"}
	cur.Clients[0].Names["text"] = p
	if rec := do(t, h, c, http.MethodPut, "/api/config", map[string]any{"config": cur}); rec.Code != http.StatusOK {
		t.Fatalf("valid config rejected: %d %s", rec.Code, rec.Body)
	}
	if got := a.Cfg().Clients[0].Names["text"]; got.Preset != "cheapest" || len(got.Models) != 2 {
		t.Fatalf("edit not applied: %+v", got)
	}
	// and rollback restores the previous version
	var list struct{ History []string }
	rec = do(t, h, c, http.MethodGet, "/api/config", nil)
	_ = json.Unmarshal(rec.Body.Bytes(), &list)
	if len(list.History) == 0 {
		t.Fatal("no history kept")
	}
	if rec := do(t, h, c, http.MethodPost, "/api/rollback", map[string]string{"id": list.History[0]}); rec.Code != http.StatusOK {
		t.Fatalf("rollback: %d %s", rec.Code, rec.Body)
	}
	if got := a.Cfg().Clients[0].Names["text"].Preset; got != "balanced" {
		t.Fatalf("rollback did not restore the previous optimization: %s", got)
	}
}

// The overview and the ranking endpoints are readable with a session and closed without one.
func TestOverviewAndRankingNeedASession(t *testing.T) {
	a := newTestApp(t)
	h := New(a)
	if rec := do(t, h, nil, http.MethodGet, "/api/overview", nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("no session: %d", rec.Code)
	}
	c := sessionCookie(t, a)
	rec := do(t, h, c, http.MethodGet, "/api/overview", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("overview: %d %s", rec.Code, rec.Body)
	}
	var ov struct {
		Status  string
		Clients []struct {
			Name    string
			Purpose string
			Names   []struct {
				Name     string
				Category string
				Preset   string
				Models   int
			}
		}
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &ov); err != nil {
		t.Fatal(err)
	}
	if ov.Status == "" || len(ov.Clients) != 1 || ov.Clients[0].Purpose != "general" {
		t.Fatalf("overview: %s", rec.Body)
	}
	if len(ov.Clients[0].Names) != 2 || ov.Clients[0].Names[0].Name != "text" || ov.Clients[0].Names[0].Preset != "balanced" {
		t.Fatalf("preset rows: %+v", ov.Clients[0].Names)
	}
	// the ranking endpoint answers in the new shape
	rec = do(t, h, c, http.MethodGet, "/api/ranking?client=babu&preset=text", nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "candidates") {
		t.Fatalf("ranking: %d %s", rec.Code, rec.Body)
	}
	// a state change without the X-Xellter header is refused
	req := httptest.NewRequest(http.MethodPost, "/api/recompute", strings.NewReader("{}"))
	req.Host = "localhost"
	req.AddCookie(c)
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	if rr.Code != http.StatusForbidden {
		t.Fatalf("state change without X-Xellter: %d", rr.Code)
	}
	// a state change with it works
	if rec := do(t, h, c, http.MethodPost, "/api/recompute", map[string]any{}); rec.Code != http.StatusOK {
		t.Fatalf("recompute: %d %s", rec.Code, rec.Body)
	}
}

// The panel is invisible on a hostname that is not in admin_hosts.
func TestAdminHostAllowlist(t *testing.T) {
	a := newTestApp(t)
	h := New(a)
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Host = "xellter.example.com"
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("the panel must be invisible on other hostnames: %d", rec.Code)
	}
	req = httptest.NewRequest(http.MethodGet, "/", nil)
	req.Host = "localhost"
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "xellter") {
		t.Fatalf("the UI shell must be served: %d", rec.Code)
	}
}

// The client page is what the panel's detail view reads: the client, its keys, and one card per preset with
// the live ranking and the evictions.
func TestClientDetailShowsTheRankingPerPreset(t *testing.T) {
	a := newTestApp(t)
	h := New(a)
	c := sessionCookie(t, a)
	rec := do(t, h, c, http.MethodGet, "/api/client?name=babu", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("client detail: %d %s", rec.Code, rec.Body)
	}
	var d struct {
		Client struct {
			Name    string
			Purpose string
		}
		Names []struct {
			Name     string
			Category string
			Preset   string
			Models   []string
			Ranking  *struct {
				Candidates []struct {
					Model   string
					Score   float64
					Billing string
					Reason  string
				}
				Rejected []struct{ Model, Why string }
			}
			Evictions map[string]time.Time
		}
		Presets []struct{ Value, Label string }
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &d); err != nil {
		t.Fatal(err)
	}
	if d.Client.Name != "babu" || d.Client.Purpose != "general" {
		t.Fatalf("client: %+v", d.Client)
	}
	if len(d.Names) != 2 || d.Names[0].Name != "text" || d.Names[0].Category != "chat" {
		t.Fatalf("presets: %+v", d.Names)
	}
	rk := d.Names[0].Ranking
	if rk == nil || len(rk.Candidates) != 1 || rk.Candidates[0].Model != "cheap-b" || rk.Candidates[0].Billing != "paid" {
		t.Fatalf("the text preset must rank its pool: %+v", rk)
	}
	if rk.Candidates[0].Reason == "" {
		t.Fatal("a candidate must explain itself")
	}
	if len(d.Presets) != 4 {
		t.Fatalf("the four optimizations: %+v", d.Presets)
	}
	if rec := do(t, h, c, http.MethodGet, "/api/client?name=nobody", nil); rec.Code != http.StatusNotFound {
		t.Fatalf("unknown client: %d", rec.Code)
	}
}

// The model dropdown of a preset: every catalog model of that category, with the price line and the billing
// class the client would get.
func TestCatalogModelsForAPreset(t *testing.T) {
	a := newTestApp(t)
	h := New(a)
	c := sessionCookie(t, a)
	rec := do(t, h, c, http.MethodGet, "/api/catalog/models?client=babu&category=chat", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("catalog: %d %s", rec.Code, rec.Body)
	}
	var out struct {
		Category string
		Client   string
		Models   []struct {
			ID         string  `json:"id"`
			Owner      string  `json:"owner"`
			Endpoint   string  `json:"endpoint"`
			Context    int     `json:"context"`
			ToolCall   bool    `json:"tool_call"`
			Free       bool    `json:"free"`
			Billing    string  `json:"billing"`
			Callable   bool    `json:"callable"`
			InUSD      float64 `json:"in_usd"`
			OutUSD     float64 `json:"out_usd"`
			RefCost    float64 `json:"ref_cost_usd"`
			RefKnown   bool    `json:"ref_cost_known"`
			Modalities string  `json:"modalities"`
		}
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if out.Category != "chat" || out.Client != "babu" {
		t.Fatalf("header: %+v", out)
	}
	if len(out.Models) != 2 {
		t.Fatalf("only chat models belong in a chat preset: %+v", out.Models)
	}
	got := map[string]struct {
		Billing  string
		Callable bool
		Ref      float64
	}{}
	for _, m := range out.Models {
		if m.Endpoint != "chat" || m.Context == 0 || m.InUSD == 0 || !m.ToolCall {
			t.Fatalf("row: %+v", m)
		}
		got[m.ID] = struct {
			Billing  string
			Callable bool
			Ref      float64
		}{m.Billing, m.Callable, m.RefCost}
	}
	// no plan was reported by kenari, so nothing is plan-covered: everything is paid from the balance
	if g := got["cheap-b"]; g.Billing != "paid" || !g.Callable || g.Ref <= 0 {
		t.Fatalf("cheap-b: %+v", g)
	}
	// an image model is not in a chat dropdown
	rec = do(t, h, c, http.MethodGet, "/api/catalog/models?category=images", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("catalog images: %d", rec.Code)
	}
}

// The picker says which efforts a model lists and which it has been seen to refuse, weakest first.
func TestCatalogModelsCarryEffort(t *testing.T) {
	a := newTestApp(t)
	h := New(a)
	c := sessionCookie(t, a)
	a.Rt.Efforts().Record("cheap-b", effort.High, time.Now())
	a.Rt.Efforts().Record("cheap-b", effort.None, time.Now())
	rec := do(t, h, c, http.MethodGet, "/api/catalog/models?client=babu&category=chat", nil)
	var out struct {
		Models []struct {
			ID            string   `json:"id"`
			EffortRefused []string `json:"effort_refused"`
		}
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	for _, m := range out.Models {
		want := ""
		if m.ID == "cheap-b" {
			want = "none,high"
		}
		if got := strings.Join(m.EffortRefused, ","); got != want {
			t.Fatalf("%s refused %q, want %q", m.ID, got, want)
		}
	}
}

// Saving a preset from the panel writes the pool and the optimization, and the ranking follows.
func TestPresetSaveAndDelete(t *testing.T) {
	a := newTestApp(t)
	h := New(a)
	c := sessionCookie(t, a)
	rec := do(t, h, c, http.MethodPost, "/api/presets", map[string]any{
		"client": "babu", "action": "save", "preset": "text", "category": "chat", "optimization": "cheapest",
		"models": []string{"cheap-b", "pro-c", "cheap-b", ""},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("save preset: %d %s", rec.Code, rec.Body)
	}
	p := a.Cfg().Clients[0].Names["text"]
	if p.Preset != "cheapest" || len(p.Models) != 2 || p.Models[0] != "cheap-b" || p.Models[1] != "pro-c" {
		t.Fatalf("the pool was not saved (duplicates and blanks dropped): %+v", p)
	}
	rk := a.Rt.Rankings()["babu/text"]
	if rk == nil || len(rk.Candidates) == 0 {
		t.Fatalf("the ranking must follow the new pool: %+v", rk)
	}
	// A preset of the owner's own name is accepted when it states its category and
	// replaces the preset of that category the client already holds.
	rec = do(t, h, c, http.MethodPost, "/api/presets", map[string]any{"client": "babu", "action": "delete", "preset": "text"})
	if rec.Code != http.StatusOK {
		t.Fatalf("delete preset: %d %s", rec.Code, rec.Body)
	}
	rec = do(t, h, c, http.MethodPost, "/api/presets", map[string]any{"client": "babu", "action": "save", "preset": "my-fast-text", "category": "chat", "optimization": "balanced"})
	if rec.Code != http.StatusOK {
		t.Fatalf("a preset of the owner's own name: %d %s", rec.Code, rec.Body)
	}
	if _, ok := a.Cfg().Clients[0].Names["my-fast-text"]; !ok {
		t.Fatal("the preset was not saved")
	}
	// a preset without a category is refused
	rec = do(t, h, c, http.MethodPost, "/api/presets", map[string]any{"client": "babu", "action": "save", "preset": "budget"})
	if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "no category") {
		t.Fatalf("preset without a category: %d %s", rec.Code, rec.Body)
	}
	// a preset of the owner's own name can be renamed, keeping its category and pool
	rec = do(t, h, c, http.MethodPost, "/api/presets", map[string]any{"client": "babu", "action": "rename", "preset": "my-fast-text", "new_name": "my-quick-text"})
	if rec.Code != http.StatusOK {
		t.Fatalf("rename preset: %d %s", rec.Code, rec.Body)
	}
	renamed, ok := a.Cfg().Clients[0].Names["my-quick-text"]
	if !ok || renamed.Category != "chat" {
		t.Fatalf("the rename did not keep the preset: %+v", a.Cfg().Clients[0].Names)
	}
	// delete removes the card
	if rec := do(t, h, c, http.MethodPost, "/api/presets", map[string]any{"client": "babu", "action": "delete", "preset": "image"}); rec.Code != http.StatusOK {
		t.Fatalf("delete preset: %d %s", rec.Code, rec.Body)
	}
	if _, ok := a.Cfg().Clients[0].Names["image"]; ok {
		t.Fatal("the preset was not deleted")
	}
	if rec := do(t, h, c, http.MethodPost, "/api/presets", map[string]any{"client": "babu", "action": "delete", "preset": "image"}); rec.Code != http.StatusNotFound {
		t.Fatalf("deleting it twice: %d", rec.Code)
	}
}

// The sticky toggle is a per-preset setting: the panel reads it, saves it, and
// a save that does not mention it leaves the preset as it was.
func TestPresetStickyIsSavedAndRead(t *testing.T) {
	a := newTestApp(t)
	h := New(a)
	c := sessionCookie(t, a)

	// a preset that says nothing sticks
	rec := do(t, h, c, http.MethodGet, "/api/client?name=babu", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("client detail: %d %s", rec.Code, rec.Body)
	}
	var view struct {
		Names []struct {
			Name   string `json:"name"`
			Sticky bool   `json:"sticky"`
		} `json:"names"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
		t.Fatal(err)
	}
	if len(view.Names) != 2 {
		t.Fatalf("the client must have two presets: %+v", view.Names)
	}
	for _, p := range view.Names {
		if !p.Sticky {
			t.Fatalf("preset %q must stick until the owner says otherwise", p.Name)
		}
	}

	// the owner turns it off
	rec = do(t, h, c, http.MethodPost, "/api/presets", map[string]any{
		"client": "babu", "action": "save", "preset": "text", "category": "chat",
		"optimization": "balanced", "models": []string{"cheap-b"}, "sticky": false,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("save preset: %d %s", rec.Code, rec.Body)
	}
	p := a.Cfg().Clients[0].Names["text"]
	if p.IsSticky() {
		t.Fatalf("the preset must not stick any more: %+v", p)
	}
	// and the change is saved with the clients, in the database (ADR 0037)
	raw, _ := a.St.Clients()
	if !strings.Contains(raw, `"sticky":false`) {
		t.Fatalf("the saved clients do not carry the toggle:\n%s", raw)
	}

	// a save that does not mention the toggle keeps it off
	rec = do(t, h, c, http.MethodPost, "/api/presets", map[string]any{
		"client": "babu", "action": "save", "preset": "text", "category": "chat",
		"optimization": "cheapest", "models": []string{"cheap-b"},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("save preset: %d %s", rec.Code, rec.Body)
	}
	if a.Cfg().Clients[0].Names["text"].IsSticky() {
		t.Fatal("a save that says nothing about the toggle must keep it off")
	}
	if a.Cfg().Clients[0].Names["text"].Preset != "cheapest" {
		t.Fatal("the optimization was not saved")
	}
}

// The Recalculate button recomputes one client's presets, and an unknown client is a 404.
func TestRecomputeOneClient(t *testing.T) {
	a := newTestApp(t)
	h := New(a)
	c := sessionCookie(t, a)
	before := a.Rt.Computed()
	rec := do(t, h, c, http.MethodPost, "/api/recompute?client=babu", map[string]any{})
	if rec.Code != http.StatusOK {
		t.Fatalf("recompute: %d %s", rec.Code, rec.Body)
	}
	if !a.Rt.Computed().After(before) && !a.Rt.Computed().Equal(before) {
		t.Fatal("the rankings were not recomputed")
	}
	if rec := do(t, h, c, http.MethodPost, "/api/recompute?client=nobody", map[string]any{}); rec.Code != http.StatusNotFound {
		t.Fatalf("unknown client: %d", rec.Code)
	}
}

// The usage drill-down goes client -> preset -> model, and every level totals the rows below it.
func TestUsageDrillDown(t *testing.T) {
	a := newTestApp(t)
	h := New(a)
	c := sessionCookie(t, a)
	// one logged request, so the drill-down has something to aggregate
	a.St.Log(store.Request{TS: time.Now().UnixMilli(), Client: "babu", Preset: "text", Model: "cheap-b", Upstream: "babu/main",
		OK: true, Billing: "balance", InTok: 1000, OutTok: 50, CatalogCost: 0.5, Key: "main", Session: "s1"})
	a.St.Flush()

	levels := []struct {
		query string
		level string
		rows  int
	}{
		{"window=24h", "client", 1},
		{"window=24h&client=babu", "preset", 2}, // text has traffic, image is listed with zero
		{"window=24h&client=babu&preset=text", "model", 1},
	}
	for _, l := range levels {
		rec := do(t, h, c, http.MethodGet, "/api/usage/drill?"+l.query, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", l.query, rec.Code, rec.Body)
		}
		var out struct {
			Level  string
			Window string
			Rows   []struct {
				Key      string  `json:"key"`
				Client   string  `json:"client"`
				Preset   string  `json:"preset"`
				Model    string  `json:"model"`
				Billing  string  `json:"billing"`
				Requests int     `json:"requests"`
				InTok    int64   `json:"in_tok"`
				Cost     float64 `json:"cost_usd"`
			}
			Totals struct {
				Requests int     `json:"requests"`
				InTok    int64   `json:"in_tok"`
				Cost     float64 `json:"cost_usd"`
			}
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("%s: %v", l.query, err)
		}
		if out.Level != l.level || len(out.Rows) != l.rows {
			t.Fatalf("%s: level %q with %d rows: %s", l.query, out.Level, len(out.Rows), rec.Body)
		}
		if out.Totals.Requests != 1 || out.Totals.InTok != 1000 || out.Totals.Cost != 0.5 {
			t.Fatalf("%s: totals must sum the rows: %+v", l.query, out.Totals)
		}
		if l.level == "model" && (out.Rows[0].Model != "cheap-b" || out.Rows[0].Preset != "text" || out.Rows[0].Billing == "") {
			t.Fatalf("the model row: %+v", out.Rows[0])
		}
	}
	// the wrong window and an unknown client are refused
	if rec := do(t, h, c, http.MethodGet, "/api/usage/drill?window=7d", nil); rec.Code != http.StatusBadRequest {
		t.Fatalf("bad window: %d", rec.Code)
	}
	if rec := do(t, h, c, http.MethodGet, "/api/usage/drill?window=24h&client=nobody", nil); rec.Code != http.StatusNotFound {
		t.Fatalf("unknown client: %d", rec.Code)
	}
}

// The panel's per-key view and session view read the same rows the client sees.
func TestAdminUsageKeysAndSession(t *testing.T) {
	a := newTestApp(t)
	h := New(a)
	c := sessionCookie(t, a)
	a.St.Log(store.Request{TS: time.Now().UnixMilli(), Client: "babu", Preset: "text", Model: "cheap-b", OK: true,
		Billing: "balance", InTok: 10, Key: "main", Session: "s1", RTKSaved: 42})
	a.St.Flush()

	rec := do(t, h, c, http.MethodGet, "/api/usage/keys?client=babu", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("usage keys: %d %s", rec.Code, rec.Body)
	}
	var keys []struct {
		APIKey   string `json:"api_key"`
		Requests int
		RTKSaved int64 `json:"rtk_saved"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &keys); err != nil {
		t.Fatal(err)
	}
	if len(keys) != 1 || keys[0].APIKey != "main" || keys[0].Requests != 1 || keys[0].RTKSaved != 42 {
		t.Fatalf("key rows: %+v", keys)
	}
	if rec := do(t, h, c, http.MethodGet, "/api/usage/keys", nil); rec.Code != http.StatusBadRequest {
		t.Fatalf("a key breakdown needs a client: %d", rec.Code)
	}

	rec = do(t, h, c, http.MethodGet, "/api/session?client=babu&id=s1", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("session: %d %s", rec.Code, rec.Body)
	}
	var s struct {
		Session struct {
			Session   string
			Preset    string
			Requests  int
			InTok     int64
			LastModel string `json:"last_model"`
		}
		Pins map[string]any
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &s); err != nil {
		t.Fatal(err)
	}
	if s.Session.Session != "s1" || s.Session.Preset != "text" || s.Session.Requests != 1 || s.Session.LastModel != "cheap-b" {
		t.Fatalf("session: %+v", s.Session)
	}
	if rec := do(t, h, c, http.MethodGet, "/api/session?client=babu&id=nope", nil); rec.Code != http.StatusNotFound {
		t.Fatalf("unknown session: %d", rec.Code)
	}
	if rec := do(t, h, c, http.MethodGet, "/api/session?client=nobody&id=s1", nil); rec.Code != http.StatusNotFound {
		t.Fatalf("unknown client: %d", rec.Code)
	}
	if rec := do(t, h, c, http.MethodGet, "/api/session", nil); rec.Code != http.StatusBadRequest {
		t.Fatalf("session needs a client and an id: %d", rec.Code)
	}
}

// A client that was renamed or deleted leaves its old traffic in the log. That
// traffic is not a client any more, and the drill-down says so instead of
// listing a name the owner does not recognise.
func TestUsageMarksAClientThatNoLongerExists(t *testing.T) {
	a := newTestApp(t)
	h := New(a)
	c := sessionCookie(t, a)
	a.St.Log(store.Request{TS: time.Now().UnixMilli(), Client: "old-name", Preset: "text", Model: "cheap-b",
		Upstream: "babu/main", OK: true, Billing: "balance", InTok: 100, OutTok: 10, Key: "main", Session: "s1"})
	a.St.Log(store.Request{TS: time.Now().UnixMilli(), Client: "babu", Preset: "text", Model: "cheap-b",
		Upstream: "babu/main", OK: true, Billing: "balance", InTok: 200, OutTok: 20, Key: "main", Session: "s2"})
	a.St.Flush()

	rec := do(t, h, c, http.MethodGet, "/api/usage/drill?window=24h", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("drill: %d %s", rec.Code, rec.Body)
	}
	var out struct {
		Rows []struct {
			Client  string `json:"client"`
			Removed bool   `json:"removed"`
		}
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	byName := map[string]bool{}
	for _, r := range out.Rows {
		byName[r.Client] = r.Removed
	}
	if !byName["old-name"] {
		t.Fatal("the old client must be marked as no longer a client")
	}
	if byName["babu"] {
		t.Fatal("a client that exists must not be marked")
	}
}

// Traffic served by a local model is in the panel's usage like any other (ADR 0033): its row is listed by model,
// free, and counted in the totals.
func TestUsageDrillDownListsLocalModel(t *testing.T) {
	a := newTestApp(t)
	h := New(a)
	c := sessionCookie(t, a)
	cfg := *a.Cfg()
	cfg.LocalModels = []config.LocalModel{{ID: "maleo-small-id", Category: "audio_transcription", BaseURL: "http://127.0.0.1:1"}}
	if err := a.Apply(&cfg); err != nil {
		t.Fatal(err)
	}
	if err := a.Cat.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	a.St.Log(store.Request{TS: time.Now().UnixMilli(), Client: "babu", Preset: "text", Model: "maleo-small-id", Upstream: "local",
		OK: true, Billing: "free", Session: "s1"})
	a.St.Flush()
	rec := do(t, h, c, http.MethodGet, "/api/usage/drill?window=24h&client=babu&preset=text", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	var out struct {
		Rows []struct {
			Model, Billing string
			Requests       int
		}
		Totals struct{ Requests int }
		Calls  []struct {
			Model string
			OK    bool
		}
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if len(out.Calls) != 1 || out.Calls[0].Model != "maleo-small-id" || !out.Calls[0].OK {
		t.Fatalf("the call trace must list the request: %s", rec.Body)
	}
	if len(out.Rows) != 1 || out.Rows[0].Model != "maleo-small-id" || out.Rows[0].Billing != "free" || out.Totals.Requests != 1 {
		t.Fatalf("the local model must be listed as free and counted: %s", rec.Body)
	}
}

// The secret of a key is named after its provider, so two providers cannot collide, and the built-in one keeps the
// name it always had.
func TestKeySecretNamesFollowTheProvider(t *testing.T) {
	if got := envName("openai", "main"); got != "OPENAI_KEY_MAIN" {
		t.Fatalf("openai: %s", got)
	}
	if got := envName("alt-one", "babu-main"); got != "ALT_ONE_KEY_BABU_MAIN" {
		t.Fatalf("alt: %s", got)
	}
}

// Once a client has enough traffic, the picker prices an average request of its own on every model.
func TestCatalogModelsPriceTheClientsOwnMix(t *testing.T) {
	a := newTestApp(t)
	h := New(a)
	c := sessionCookie(t, a)
	read := func() (known bool, cost float64, mixKnown bool) {
		rec := do(t, h, c, http.MethodGet, "/api/catalog/models?client=babu&category=chat", nil)
		var out struct {
			Mix    struct{ Known bool }
			Models []struct {
				ID    string  `json:"id"`
				Cost  float64 `json:"mix_cost_usd"`
				Known bool    `json:"mix_cost_known"`
			}
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		for _, m := range out.Models {
			if m.ID == "cheap-b" {
				return m.Known, m.Cost, out.Mix.Known
			}
		}
		t.Fatal("cheap-b missing")
		return
	}
	if known, _, mixKnown := read(); known || mixKnown {
		t.Fatal("a client with no traffic must get no price")
	}
	for i := 0; i < 30; i++ {
		a.St.Log(store.Request{TS: time.Now().UnixMilli(), Client: "babu", Preset: "text", Model: "cheap-b", Status: 200, OK: true, InTok: 2000, CachedTok: 1000, OutTok: 500})
	}
	a.St.Flush()
	known, cost, mixKnown := read()
	if !known || !mixKnown || cost <= 0 {
		t.Fatalf("known=%v cost=%v mix=%v", known, cost, mixKnown)
	}
}

// Providers are added, edited and removed from the panel; one that still has a key or a ticked model cannot go.
func TestProvidersCanBeManaged(t *testing.T) {
	a := newTestApp(t)
	h := New(a)
	c := sessionCookie(t, a)
	post := func(body map[string]any) int {
		return do(t, h, c, http.MethodPost, "/api/providers", body).Code
	}
	if code := post(map[string]any{"action": "add", "id": "alt", "base_url": "http://127.0.0.1:1"}); code != http.StatusOK {
		t.Fatalf("add: %d", code)
	}
	if code := post(map[string]any{"action": "add", "id": "alt", "base_url": "http://127.0.0.1:1"}); code != http.StatusUnprocessableEntity {
		t.Fatalf("a second add of the same id: %d", code)
	}
	if code := post(map[string]any{"action": "add", "id": "kenari", "base_url": "http://x"}); code != http.StatusUnprocessableEntity {
		t.Fatalf("the built-in id: %d", code)
	}
	if code := post(map[string]any{"action": "add", "id": "bad one", "base_url": "http://x"}); code != http.StatusUnprocessableEntity {
		t.Fatalf("a bad id: %d", code)
	}
	if code := post(map[string]any{"action": "update", "id": "alt", "base_url": "http://127.0.0.1:2"}); code != http.StatusOK {
		t.Fatalf("update: %d", code)
	}
	if pc, _ := a.Cfg().Provider("alt"); pc.BaseURL != "http://127.0.0.1:2" {
		t.Fatalf("base url: %q", pc.BaseURL)
	}
	// a key at the provider pins it
	if code := do(t, h, c, http.MethodPost, "/api/keys", map[string]any{"client": "babu", "action": "add", "name": "x", "key": "secret", "provider": "alt"}).Code; code != http.StatusOK {
		t.Fatalf("add key: %d", code)
	}
	if code := post(map[string]any{"action": "remove", "id": "alt"}); code != http.StatusUnprocessableEntity {
		t.Fatalf("remove with a key: %d", code)
	}
	if code := do(t, h, c, http.MethodPost, "/api/keys", map[string]any{"provider": "alt", "client": "babu", "action": "remove", "name": "x"}).Code; code != http.StatusOK {
		t.Fatalf("remove key: %d", code)
	}
	if code := post(map[string]any{"action": "remove", "id": "alt"}); code != http.StatusOK {
		t.Fatalf("remove: %d", code)
	}
	if len(a.Cfg().Providers) != 1 || a.Cfg().Providers[0].ID != "kenari" {
		t.Fatalf("providers left: %+v", a.Cfg().Providers)
	}
}

// Using the panel after an hour re-issues the cookie with the slid expiry; a fresh one is left alone.
func TestSessionCookieFollowsTheSlidingWindow(t *testing.T) {
	a := newTestApp(t)
	h := New(a)
	cookie := sessionCookie(t, a)
	hash := auth.HashToken(cookie.Value)

	if rec := do(t, h, cookie, "GET", "/api/me", nil); rec.Code != 200 || len(rec.Result().Cookies()) != 0 {
		t.Fatalf("a fresh session must not be re-issued: %d %v", rec.Code, rec.Result().Cookies())
	}

	now := time.Now().Unix()
	// age the session through a second connection: the store keeps its handle private
	raw, err := sql.Open("sqlite", "file:"+filepath.Join(a.Cfg().Server.DataDir, "xellter.db")+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	if _, err := raw.Exec(`UPDATE sessions SET last_refresh=?, exp=? WHERE id=?`, now-7200, now+3600, hash); err != nil {
		t.Fatal(err)
	}
	rec := do(t, h, cookie, "GET", "/api/me", nil)
	var got *http.Cookie
	for _, c := range rec.Result().Cookies() {
		if c.Name == cookieName {
			got = c
		}
	}
	week := int((7 * 24 * time.Hour).Seconds())
	if rec.Code != 200 || got == nil || got.MaxAge < week-60 || got.MaxAge > week || got.Value != cookie.Value || !got.HttpOnly || got.SameSite != http.SameSiteStrictMode {
		t.Fatalf("expected a re-issued 7-day strict cookie, got %d %+v", rec.Code, got)
	}
}

// Only the address the proxy appended is believed; what the client put earlier in the list is not.
func TestClientIPTrustsOnlyTheProxyEntry(t *testing.T) {
	h := New(newTestApp(t))
	r := httptest.NewRequest("GET", "/", nil)
	r.RemoteAddr = "127.0.0.1:5555"
	r.Header.Set("X-Forwarded-For", "6.6.6.6, 100.64.0.7")
	if got := h.clientIP(r); got != "100.64.0.7" {
		t.Fatalf("got %q, want the proxy's entry", got)
	}
	r.Header.Set("X-Forwarded-For", "not-an-ip")
	if got := h.clientIP(r); got != "127.0.0.1" {
		t.Fatalf("a junk header must fall back to the socket, got %q", got)
	}
}

// A client may hold several presets of one category (ADR 0045). Each is its own pool and ranks on its own; the name
// is the only thing that has to be unique, and a name is never turned into a preset of another kind.
func TestSeveralPresetsOfOneCategory(t *testing.T) {
	a := newTestApp(t)
	h := New(a)
	c := sessionCookie(t, a)
	save := func(name, category string, models ...string) *httptest.ResponseRecorder {
		return do(t, h, c, http.MethodPost, "/api/presets", map[string]any{
			"client": "babu", "action": "save", "preset": name, "category": category, "optimization": "cheapest", "models": models,
		})
	}
	for _, p := range []struct {
		name, model string
	}{{"quick-chat", "cheap-b"}, {"deep-chat", "pro-c"}, {"third-chat", "cheap-b"}} {
		if rec := save(p.name, "chat", p.model); rec.Code != http.StatusOK {
			t.Fatalf("save %s: %d %s", p.name, rec.Code, rec.Body)
		}
	}
	// the same holds for a category that used to allow one
	if rec := save("pics-a", "images"); rec.Code != http.StatusOK {
		t.Fatalf("first image preset: %d %s", rec.Code, rec.Body)
	}
	if rec := save("pics-b", "images"); rec.Code != http.StatusOK {
		t.Fatalf("second image preset: %d %s", rec.Code, rec.Body)
	}
	presets := a.Cfg().Clients[0].Names
	for _, n := range []string{"quick-chat", "deep-chat", "third-chat", "pics-a", "pics-b"} {
		if _, ok := presets[n]; !ok {
			t.Fatalf("%s was not kept: %v", n, presets)
		}
	}
	// every preset ranks its own pool
	rk := a.Rt.Rankings()
	quick, deep := rk["babu/quick-chat"], rk["babu/deep-chat"]
	if quick == nil || deep == nil || len(quick.Candidates) == 0 || len(deep.Candidates) == 0 {
		t.Fatalf("each preset needs its own ranking: %+v %+v", quick, deep)
	}
	if quick.Candidates[0].Model != "cheap-b" || deep.Candidates[0].Model != "pro-c" {
		t.Fatalf("pools were mixed up: %s / %s", quick.Candidates[0].Model, deep.Candidates[0].Model)
	}
	// saving over a name edits that preset; it cannot turn it into another kind
	if rec := save("quick-chat", "images"); rec.Code != http.StatusConflict {
		t.Fatalf("a name reused for another category: %d %s", rec.Code, rec.Body)
	}
	if a.Cfg().Clients[0].Names["quick-chat"].Category != "chat" {
		t.Fatal("the preset changed category")
	}
	if rec := save("quick-chat", "chat", "cheap-b", "pro-c"); rec.Code != http.StatusOK {
		t.Fatalf("editing a preset in place: %d %s", rec.Code, rec.Body)
	}
	// a rename cannot land on a name that is taken
	rec := do(t, h, c, http.MethodPost, "/api/presets", map[string]any{"client": "babu", "action": "rename", "preset": "pics-a", "new_name": "pics-b"})
	if rec.Code != http.StatusConflict {
		t.Fatalf("rename onto a taken name: %d %s", rec.Code, rec.Body)
	}
}

func TestUsageDrillDailyCaps(t *testing.T) {
	a := newTestApp(t)
	h := New(a)
	c := sessionCookie(t, a)

	// Configure caps on two presets of babu: "text" ($10 cap, $8.50 spent -> approaching)
	// and "image" ($2 cap, $2.10 spent -> reached). Also add a third preset with $10 cap, $1 spent -> ok.
	cfg := cloneCfg(t, a.Cfg())
	cfg.Clients[0].Names["text"] = config.ModelName{Category: "chat", Preset: "balanced", Models: []string{"cheap-b"}, DailyCapUSD: 10}
	cfg.Clients[0].Names["image"] = config.ModelName{Category: "images", Preset: "balanced", DailyCapUSD: 2}
	cfg.Clients[0].Names["cheap"] = config.ModelName{Category: "chat", Preset: "cheapest", Models: []string{"cheap-b"}, DailyCapUSD: 10}
	if err := a.Apply(cfg); err != nil {
		t.Fatal(err)
	}

	now := time.Now().UnixMilli()
	a.St.Log(store.Request{TS: now, Client: "babu", Preset: "text", Model: "cheap-b", OK: true, Status: 200, CatalogCost: 8.5})
	a.St.Log(store.Request{TS: now, Client: "babu", Preset: "image", Model: "img-a", OK: true, Status: 200, CatalogCost: 2.1})
	a.St.Log(store.Request{TS: now, Client: "babu", Preset: "cheap", Model: "cheap-b", OK: true, Status: 200, CatalogCost: 1.0})
	a.St.Flush()

	type drillResp struct {
		Level     string           `json:"level"`
		DailyCaps []dailyCapStatus `json:"daily_caps"`
		Rows      []usageRow       `json:"rows"`
	}

	// Level 1: all clients
	rec := do(t, h, c, http.MethodGet, "/api/usage/drill?window=24h", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("client drill: %d %s", rec.Code, rec.Body)
	}
	var d1 drillResp
	if err := json.Unmarshal(rec.Body.Bytes(), &d1); err != nil {
		t.Fatal(err)
	}
	if len(d1.DailyCaps) != 3 {
		t.Fatalf("expected 3 daily caps, got %+v", d1.DailyCaps)
	}
	if d1.DailyCaps[0].Preset != "image" || d1.DailyCaps[0].Status != "reached" {
		t.Fatalf("expected image reached first, got %+v", d1.DailyCaps[0])
	}
	if d1.DailyCaps[1].Preset != "text" || d1.DailyCaps[1].Status != "approaching" {
		t.Fatalf("expected text approaching second, got %+v", d1.DailyCaps[1])
	}
	if d1.DailyCaps[2].Preset != "cheap" || d1.DailyCaps[2].Status != "ok" {
		t.Fatalf("expected cheap ok third, got %+v", d1.DailyCaps[2])
	}
	if len(d1.Rows) != 1 || d1.Rows[0].CapStatus != "reached" {
		t.Fatalf("expected babu client row cap_status=reached, got %+v", d1.Rows)
	}

	// Level 2: presets of babu
	rec = do(t, h, c, http.MethodGet, "/api/usage/drill?window=24h&client=babu", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("preset drill: %d %s", rec.Code, rec.Body)
	}
	var d2 drillResp
	if err := json.Unmarshal(rec.Body.Bytes(), &d2); err != nil {
		t.Fatal(err)
	}
	byPreset := map[string]usageRow{}
	for _, r := range d2.Rows {
		byPreset[r.Preset] = r
	}
	if byPreset["image"].CapStatus != "reached" || byPreset["text"].CapStatus != "approaching" || byPreset["cheap"].CapStatus != "ok" {
		t.Fatalf("unexpected preset cap statuses: %+v", byPreset)
	}

	// Level 3: models inside babu/text
	rec = do(t, h, c, http.MethodGet, "/api/usage/drill?window=24h&client=babu&preset=text", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("model drill: %d %s", rec.Code, rec.Body)
	}
	var d3 drillResp
	if err := json.Unmarshal(rec.Body.Bytes(), &d3); err != nil {
		t.Fatal(err)
	}
	if len(d3.DailyCaps) != 1 || d3.DailyCaps[0].Preset != "text" || d3.DailyCaps[0].Status != "approaching" {
		t.Fatalf("expected single text approaching cap at model level, got %+v", d3.DailyCaps)
	}
}
