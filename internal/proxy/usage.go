package proxy

import (
	"encoding/json"
	"math"
	"net/http"
	"strings"
	"time"

	"github.com/axellageraldinc/xellter/internal/catalog"
	"github.com/axellageraldinc/xellter/internal/config"
	"github.com/axellageraldinc/xellter/internal/store"
)

// sessionInfo is what a caller needs to know about the model its session is using.
type sessionInfo struct {
	Object     string   `json:"object"`
	Session    string   `json:"session"`
	Client     string   `json:"client"`
	Preset     string   `json:"preset"`
	Model      string   `json:"model"`
	Vendor     string   `json:"vendor"`
	Billing    string   `json:"billing"` // free | plan | balance
	Context    int      `json:"context_window"`
	Modalities string   `json:"modalities"`
	ToolCall   bool     `json:"tool_call"`
	PinnedAt   int64    `json:"pinned_at"`
	Requests   int      `json:"requests"`
	Errors     int      `json:"errors"`
	InTok      int64    `json:"in_tok"`
	OutTok     int64    `json:"out_tok"`
	CachedTok  int64    `json:"cached_tok"`
	CostUSD    float64  `json:"cost_usd"`
	LastModel  string   `json:"last_model"`
	Models     []string `json:"models"`
}

// session answers GET /v1/session: which real model this session is using right now, and what it has cost.
func (s *Server) session(w http.ResponseWriter, r *http.Request, cl *config.Client) {
	id := r.URL.Query().Get("session")
	if id == "" {
		id = sessionKey(r, &reqBody{})
	}
	if id == "" {
		writeErr(w, r.URL.Path, 400, "bad_request", "no session: send X-Session-Id or ?session=", 0)
		return
	}
	u, err := s.st.Session(cl.Name, id)
	if err != nil {
		writeErr(w, r.URL.Path, 500, "internal_error", "cannot read the request log", 0)
		return
	}
	if u == nil {
		preset, pinned, _ := s.rt.PinFor(cl.Name, id)
		if pinned == "" {
			writeErr(w, r.URL.Path, 404, "no_session", "this session has no traffic yet", 0)
			return
		}
		u = &store.SessionUsage{Preset: preset, LastModel: pinned, Models: []string{pinned}}
	}
	out := sessionInfo{
		Object: "session", Session: id, Client: cl.Name, Preset: u.Preset,
		Requests: u.Requests, Errors: u.Errors, InTok: u.InTok, OutTok: u.OutTok, CachedTok: u.Cached,
		CostUSD: math.Round(u.Cost*1e6) / 1e6, LastModel: u.LastModel, Models: u.Models,
	}
	model := u.LastModel
	if u.Preset != "" {
		if pinned, at := s.rt.PinOf(cl.Name, u.Preset, id); pinned != "" {
			model, out.PinnedAt = pinned, at.Unix()
		}
	}
	out.Model = model
	if snap := s.cat.Snapshot(); snap != nil && model != "" {
		if m := snap.Models[model]; m != nil {
			out.Vendor, out.Context, out.ToolCall = m.Owner, m.Context, m.ToolCall
			out.Modalities = modalities(m)
			out.Billing = billingClass(s, cl, m, snap, s.Now())
		}
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(out)
}

func modalities(m *catalog.Model) string {
	out := []string{"text"}
	if m.Vision {
		out = append(out, "image")
	}
	if !tokenBilled(m.Endpoint) {
		out = []string{m.Endpoint}
	}
	return strings.Join(out, "+")
}

func billingClass(s *Server, cl *config.Client, m *catalog.Model, snap *catalog.Snapshot, now time.Time) string {
	if m.Free {
		return "free"
	}
	for _, k := range s.pool.ClientKeys(cl.Name) {
		if k.Offers(m) && k.Covered(m, snap, now) {
			return "plan"
		}
	}
	return "balance"
}
