package app_test

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

func (e *env) get(t testing.TB, key, path string, headers ...string) (*http.Response, string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, e.px.URL+path, nil)
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	for i := 0; i+1 < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, string(b)
}

// Kenari-specific proxy compatibility endpoints (/v1/usage, /v1/account/*) were
// intentionally dropped in the generic multi-provider refactor; /v1/session stays.
func TestKenariCompatEndpointsAreRemoved(t *testing.T) {
	e := setup(t, nil)
	for _, p := range []string{"/v1/usage?range=24h", "/v1/usage/keys", "/v1/usage/models", "/v1/account/balance", "/v1/account/quota"} {
		if r, _ := e.get(t, e.keyCl, p); r.StatusCode != 405 {
			t.Errorf("GET %s = %d, want 405", p, r.StatusCode)
		}
	}
}

func TestSessionEndpointNamesThePinnedModel(t *testing.T) {
	e := setup(t, nil)
	if r, b := e.get(t, e.keyCl, "/v1/session?session=s-none"); r.StatusCode != 404 {
		t.Fatalf("an unknown session must be 404: %d %s", r.StatusCode, b)
	}
	if r, _ := e.get(t, e.keyCl, "/v1/session"); r.StatusCode != 400 {
		t.Fatalf("no session at all must be 400: %d", r.StatusCode)
	}
	if r, _ := e.get(t, "", "/v1/session?session=s1"); r.StatusCode != 401 {
		t.Fatalf("no key: %d", r.StatusCode)
	}

	resp, body := e.post(t, e.keyCl, "/v1/chat/completions", fmt.Sprintf(chatBody, "text"), "X-Xellter-Session", "s1")
	if resp.StatusCode != 200 {
		t.Fatalf("chat: %d %s", resp.StatusCode, body)
	}
	served := resp.Header.Get("X-Xellter-Model")
	e.a.St.Flush()

	resp, body = e.get(t, e.keyCl, "/v1/session", "X-Xellter-Session", "s1")
	if resp.StatusCode != 200 {
		t.Fatalf("session: %d %s", resp.StatusCode, body)
	}
	var s struct {
		Object   string   `json:"object"`
		Session  string   `json:"session"`
		Client   string   `json:"client"`
		Preset   string   `json:"preset"`
		Model    string   `json:"model"`
		Billing  string   `json:"billing"`
		Context  int      `json:"context_window"`
		ToolCall bool     `json:"tool_call"`
		PinnedAt int64    `json:"pinned_at"`
		Requests int      `json:"requests"`
		InTok    int64    `json:"in_tok"`
		OutTok   int64    `json:"out_tok"`
		Models   []string `json:"models"`
	}
	if err := json.Unmarshal([]byte(body), &s); err != nil {
		t.Fatalf("session is not json: %v %s", err, body)
	}
	if s.Object != "session" || s.Client != "babu" || s.Preset != "text" {
		t.Fatalf("session header: %+v", s)
	}
	if s.Model != served || s.Model == "text" || s.Model == "" {
		t.Fatalf("the session must name the real model (%q): %+v", served, s)
	}
	if s.Billing == "" || s.Context == 0 || !s.ToolCall || s.PinnedAt == 0 {
		t.Fatalf("the model's numbers are missing: %+v", s)
	}
	if s.Requests != 1 || s.InTok != 1000 || s.OutTok != 50 || len(s.Models) != 1 || s.Models[0] != served {
		t.Fatalf("session traffic: %+v", s)
	}

	resp, body = e.get(t, e.keyCl, "/v1/session?session="+s.Session)
	if resp.StatusCode != 200 || !strings.Contains(body, `"model":"`+served+`"`) {
		t.Fatalf("session by query: %d %s", resp.StatusCode, body)
	}
	if r, _ := e.get(t, e.keyCl, "/v1/session", "X-Xellter-Session", "s2"); r.StatusCode != 404 {
		t.Fatalf("another session has no traffic: %d", r.StatusCode)
	}
	if r, _ := e.get(t, "xl-direct", "/v1/session?session="+s.Session); r.StatusCode != 404 {
		t.Fatalf("a session belongs to one client: %d", r.StatusCode)
	}
}

func TestSessionEndpointNamesTheModelBeforeTheFirstReplyIsLogged(t *testing.T) {
	e := setup(t, nil)
	e.a.Rt.Pin("babu", "text", "s-first", "free-a:free", time.Now())
	resp, body := e.get(t, e.keyCl, "/v1/session?session=s-first")
	if resp.StatusCode != 200 {
		t.Fatalf("a pinned session with no log yet must answer: %d %s", resp.StatusCode, body)
	}
	var s struct {
		Model  string `json:"model"`
		Preset string `json:"preset"`
	}
	if err := json.Unmarshal([]byte(body), &s); err != nil {
		t.Fatal(err)
	}
	if s.Model != "free-a:free" || s.Preset != "text" {
		t.Fatalf("got model %q preset %q", s.Model, s.Preset)
	}
}
