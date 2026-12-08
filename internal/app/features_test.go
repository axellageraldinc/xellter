package app_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/axellageraldinc/xellter/internal/config"
	"github.com/axellageraldinc/xellter/internal/proxy"
	"github.com/axellageraldinc/xellter/internal/store"
)

func twoEqualModels(c *config.Config) {
	c.Clients[0].Names["text"] = config.ModelName{Category: "chat", Preset: "cheapest", Models: []string{"cheap-b", "pro-c"}}
}

func TestRoundRobinRotatesAndSessionsStick(t *testing.T) {
	e := setup(t, twoEqualModels)
	seen := map[string]int{}
	for i := 0; i < 6; i++ { // different prompts = different sessions (identical prompts stick to one model)
		r, _ := e.post(t, e.keyCl, "/v1/chat/completions", fmt.Sprintf(`{"model":"text","messages":[{"role":"user","content":"question %d"}]}`, i))
		seen[r.Header.Get("X-Xellter-Model")]++
	}
	if seen["cheap-b"] == 0 || seen["pro-c"] == 0 {
		t.Fatalf("round robin must use both models: %v", seen)
	}
	// with a session header, every request of the session lands on the same model
	first := ""
	for i := 0; i < 6; i++ {
		r, _ := e.post(t, e.keyCl, "/v1/chat/completions", fmt.Sprintf(chatBody, "text"), "X-Xellter-Session", "s1")
		m := r.Header.Get("X-Xellter-Model")
		if first == "" {
			first = m
		}
		if m != first {
			t.Fatalf("session moved from %s to %s", first, m)
		}
	}
}

// The sticky toggle is per preset, and it reaches the request path: a preset
// that does not stick serves the same session from a different model on the
// next turn, while a sticky one holds its model.
func TestTheStickyToggleIsPerPreset(t *testing.T) {
	roaming := func(c *config.Config) {
		c.Clients[0].Names["text"] = config.ModelName{Category: "chat", Preset: "cheapest", Models: []string{"cheap-b", "pro-c"}, Sticky: new(false)}
	}
	e := setup(t, roaming)
	seen := map[string]bool{}
	for i := 0; i < 6; i++ {
		r, _ := e.post(t, e.keyCl, "/v1/chat/completions", fmt.Sprintf(chatBody, "text"), "X-Xellter-Session", "s1")
		seen[r.Header.Get("X-Xellter-Model")] = true
	}
	if len(seen) < 2 {
		t.Fatalf("a preset that does not stick must route every turn again, used %v", seen)
	}

	// the same client, the same session, a sticky preset: one model only
	e2 := setup(t, twoEqualModels)
	first := ""
	for i := 0; i < 6; i++ {
		r, _ := e2.post(t, e2.keyCl, "/v1/chat/completions", fmt.Sprintf(chatBody, "text"), "X-Xellter-Session", "s1")
		m := r.Header.Get("X-Xellter-Model")
		if first == "" {
			first = m
		}
		if m != first {
			t.Fatalf("a sticky preset moved from %s to %s", first, m)
		}
	}
}

// A model that fails falls back to the next one in the list.
func TestAFailingModelFallsBackToTheNext(t *testing.T) {
	e := setup(t, nil)
	rk := e.a.Rt.Rankings()["babu/text"]
	if len(rk.Candidates) < 2 {
		t.Fatalf("the preset needs more than one candidate: %+v", rk)
	}
	first := rk.Candidates[0].Model
	e.f.chat = func(c call, n int) (int, string) {
		if c.Model == first {
			return 503, `{"error":{"message":"boom"}}`
		}
		return 0, ""
	}
	e.a.Pool.Keys()[0].ResetState()
	e.a.Pool.Keys()[1].ResetState()
	r, body := e.post(t, e.keyCl, "/v1/chat/completions", fmt.Sprintf(chatBody, "text"))
	if r.StatusCode != 200 || r.Header.Get("X-Xellter-Model") == first {
		t.Fatalf("a failing model must fall back: %d %s %s", r.StatusCode, r.Header.Get("X-Xellter-Model"), body)
	}
}

// A model name must not answer an endpoint xellter does not serve.
func TestUnknownEndpointDoesNotReachTheModel(t *testing.T) {
	e := setup(t, nil)
	e.f.calls = nil
	r, body := e.post(t, e.keyCl, "/v1/not-an-endpoint", fmt.Sprintf(chatBody, "text"))
	if r.StatusCode != 404 {
		t.Fatalf("status = %d, want 404: %s", r.StatusCode, body)
	}
	if len(e.f.calls) != 0 {
		t.Fatalf("nothing must reach the upstream: %+v", e.f.calls)
	}
}

func TestClientsNeverSeeEachOthersModels(t *testing.T) {
	noAuto := false
	e := setup(t, func(c *config.Config) {
		c.Clients = append(c.Clients,
			config.Client{Name: "one", Enabled: true, Purpose: "general", KeyHash: proxy.HashKey("xl-one"),
				Names: map[string]config.ModelName{"text": {Category: "chat", Preset: "cheapest", Models: []string{"cheap-b"}, AutoAdd: &noAuto}}},
			config.Client{Name: "two", Enabled: true, Purpose: "general", KeyHash: proxy.HashKey("xl-two"),
				Names: map[string]config.ModelName{"text": {Category: "chat", Preset: "cheapest", Models: []string{"pro-c", "promo-d"}, AutoAdd: &noAuto}}},
		)
	})
	e.a.Rt.Recompute(time.Now())
	models := func(client string) []string {
		rk := e.a.Rt.Rankings()[client+"/text"]
		if rk == nil {
			t.Fatalf("no ranking for %s", client)
		}
		var out []string
		for _, c := range rk.Candidates {
			out = append(out, c.Model)
		}
		return out
	}
	if got := models("one"); len(got) != 1 || got[0] != "cheap-b" {
		t.Fatalf("client one may only reach cheap-b, got %v", got)
	}
	if got := models("two"); len(got) != 2 {
		t.Fatalf("client two may only reach pro-c and promo-d, got %v", got)
	}
	// and the request path agrees: client one cannot reach a model of client two
	r, _ := e.post(t, "xl-one", "/v1/chat/completions", `{"model":"text","messages":[{"role":"user","content":"hi"}]}`)
	if r.Header.Get("X-Xellter-Model") != "cheap-b" {
		t.Fatalf("served by %q", r.Header.Get("X-Xellter-Model"))
	}
	if r2, _ := e.post(t, "xl-one", "/v1/chat/completions", `{"model":"pro-c","messages":[{"role":"user","content":"hi"}]}`); r2.StatusCode != 403 {
		t.Fatalf("client one reached client two's model: %d", r2.StatusCode)
	}
}

// Quality comes from the published leaderboards, fetched and stored, never typed into the config.
func TestLeaderboardScoresFeedTheRanking(t *testing.T) {
	e := setup(t, nil)
	hf := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		row := func(name string, rating float64) map[string]any {
			return map[string]any{"row": map[string]any{"model_name": name, "rating": rating, "rating_lower": rating - 5, "rating_upper": rating + 5, "vote_count": 500, "category": "overall", "leaderboard_publish_date": "2026-10-22"}}
		}
		var rows []map[string]any
		if r.URL.Query().Get("config") == "text" && r.URL.Query().Get("offset") == "0" {
			rows = []map[string]any{row("Pro C (High)", 1500), row("Cheap B", 1300), row("Promo D", 1200), row("Filler One", 1100), row("Filler Two", 1000)}
		}
		json.NewEncoder(w).Encode(map[string]any{"rows": rows, "num_rows_total": len(rows)})
	}))
	defer hf.Close()
	e.a.BenchBase = hf.URL
	e.a.SWEPage = hf.URL + "/swe"
	e.a.AiderYAML = hf.URL + "/aider"
	if err := e.a.SyncBench(context.Background()); err != nil {
		t.Fatal(err)
	}
	scores, _ := e.a.St.Bench()
	if len(scores) != 3 || scores["pro-c"]["text"].Value <= scores["cheap-b"]["text"].Value ||
		scores["cheap-b"]["text"].Value <= scores["promo-d"]["text"].Value {
		t.Fatalf("scores: %+v", scores)
	}
	rk := e.a.Rt.Rankings()["babu/text"]
	found := map[string]string{}
	for _, c := range rk.Candidates {
		found[c.Model] = c.BenchSource
	}
	if found["pro-c"] != "text" || found["cheap-b"] != "text" {
		t.Fatalf("the ranking must use the leaderboard score: %v", found)
	}
	if e.a.BenchFetched().IsZero() {
		t.Fatal("fetch time not recorded")
	}
	// a restart re-maps the stored rows without a download
	e.a.BenchBase = "http://127.0.0.1:1"
	e.a.Cat.Refresh(context.Background())
	if again, _ := e.a.St.Bench(); len(again) != 3 {
		t.Fatalf("catalog refresh must re-match the stored leaderboard: %d", len(again))
	}
}

// Requirement 7 + the purpose decision: the same catalog and the same preset are scored differently for a
// coding client than for a general one, and a model with no coding score falls back to the general arena
// with the "general score" flag instead of being dropped.
func TestPurposeChangesHowTheTextPresetIsScored(t *testing.T) {
	e := setup(t, func(c *config.Config) {
		// both clients hold the same pool and the same optimization, so only the purpose can differ
		for _, name := range []string{"babu", "coded"} {
			for i := range c.Clients {
				if c.Clients[i].Name == name {
					c.Clients[i].Names["text"] = config.ModelName{Category: "chat", Preset: "best_quality", Models: []string{"cheap-b", "pro-c", "promo-d"}}
				}
			}
		}
	})
	// the stored leaderboards: pro-c is the best coder, cheap-b the best generalist, promo-d is only
	// rated in general
	if err := e.a.St.ReplaceAllBench(map[string][]store.BenchRow{
		"pro-c":   {{Arena: "swebench", Value: 0.9}, {Arena: "text", Value: 0.30}},
		"cheap-b": {{Arena: "swebench", Value: 0.2}, {Arena: "text", Value: 0.90}},
		"promo-d": {{Arena: "text", Value: 0.40}},
	}); err != nil {
		t.Fatal(err)
	}
	e.a.Rt.Recompute(time.Now())

	rk := e.a.Rt.Rankings()["babu/text"]
	if rk.Purpose != "general" {
		t.Fatalf("babu is a general client: %q", rk.Purpose)
	}
	if len(rk.Candidates) == 0 || rk.Candidates[0].Model != "cheap-b" || rk.Candidates[0].BenchSource != "text" {
		t.Fatalf("a general client must rank on the general arena: %+v", rk.Candidates)
	}
	// the discounted model is served even though it is not the owner's own pick (ADR 0022)
	served := false
	for _, c := range rk.Candidates {
		if c.Model == "promo-d" {
			served = true
		}
	}
	if !served {
		t.Fatalf("a discounted model must be served: %+v", rk.Candidates)
	}

	// the same preset for the coding client
	coded := e.a.Rt.Rankings()["coded/text"]
	if coded == nil || coded.Purpose != "coding" {
		t.Fatalf("the coding client must be ranked: %+v", coded)
	}
	if len(coded.Candidates) == 0 || coded.Candidates[0].Model != "pro-c" || coded.Candidates[0].BenchSource != "swebench" {
		t.Fatalf("a coding client must rank on the coding arenas: %+v", coded.Candidates)
	}
	// a model with no coding score falls back to the general arena and says so
	for _, c := range coded.Candidates {
		if c.Model == "promo-d" && !containsStr(c.Flags, "general score") {
			t.Fatalf("a model with no coding score must be flagged: %+v", c)
		}
	}
	// and the request path serves that model
	r, body := e.post(t, "xl-coded", "/v1/chat/completions", fmt.Sprintf(chatBody, "text"))
	if r.StatusCode != 200 {
		t.Fatalf("chat: %d %s", r.StatusCode, body)
	}
	if got := r.Header.Get("X-Xellter-Model"); got != "pro-c" {
		t.Fatalf("the coding client must be served by the model its purpose ranks first, got %q", got)
	}
}

func containsStr(l []string, v string) bool {
	for _, x := range l {
		if x == v {
			return true
		}
	}
	return false
}

// A preset that has spent its daily cap refuses further requests; one without a cap, and another preset's cap,
// are not affected (ADR 0043).
func TestADailyCapStopsThePresetThatSpentIt(t *testing.T) {
	capped := func(c *config.Config) {
		c.Clients[0].Names["text"] = config.ModelName{Category: "chat", Preset: "cheapest", Models: []string{"cheap-b", "pro-c"}, Excluded: []string{"free-a:free", "promo-d"}, DailyCapUSD: 1e-9}
	}
	e := setup(t, capped)
	r, _ := e.post(t, e.keyCl, "/v1/chat/completions", fmt.Sprintf(chatBody, "text"))
	if r.StatusCode != 200 {
		t.Fatalf("the first request is under the cap, got %d", r.StatusCode)
	}
	var last int
	var body string
	for i := 0; i < 50; i++ { // the cost is booked when the request finishes
		r, body = e.post(t, e.keyCl, "/v1/chat/completions", fmt.Sprintf(chatBody, "text"))
		if last = r.StatusCode; last == 429 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if last != 429 || !strings.Contains(string(body), "daily_cap_reached") {
		t.Fatalf("a preset past its cap must answer 429 daily_cap_reached, got %d %s", last, body)
	}
	if r.Header.Get("Retry-After") == "" {
		t.Fatal("the refusal must say when to come back")
	}

	// no cap = no limit, however much it has spent
	e2 := setup(t, twoEqualModels)
	for i := 0; i < 5; i++ {
		if r, _ := e2.post(t, e2.keyCl, "/v1/chat/completions", fmt.Sprintf(chatBody, "text")); r.StatusCode != 200 {
			t.Fatalf("a preset without a cap must keep serving, got %d", r.StatusCode)
		}
	}
}
