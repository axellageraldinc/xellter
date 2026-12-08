package provider

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/axellageraldinc/xellter/internal/catalog"
)

func init() { register(typesafeAdapter{}) }

// typesafeAdapter speaks TypeSafe AI's System One API (fast calibrated decision
// models such as Jev: choice / score / noul primitives).
type typesafeAdapter struct{}

func (typesafeAdapter) Type() string           { return "typesafe" }
func (typesafeAdapter) DefaultBaseURL() string { return "https://api.typesafe.ai" }
func (typesafeAdapter) Protocols() []Protocol  { return []Protocol{ProtoSystemOne} }

func (typesafeAdapter) PrepareRequest(req *http.Request, conn Conn, secret, inPath, _ string) {
	base := strings.TrimRight(conn.BaseURL, "/")
	if base == "" {
		base = "https://api.typesafe.ai"
	}
	if u, err := url.Parse(base + inPath); err == nil {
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

func (typesafeAdapter) ClassifyError(status int, body []byte, hdr http.Header) ErrorAction {
	return ClassifyHTTP(status, body, hdr)
}

func (a typesafeAdapter) FetchCatalog(ctx context.Context, hc *http.Client, conn Conn) (*catalog.Snapshot, error) {
	base := strings.TrimRight(conn.BaseURL, "/")
	if base == "" {
		base = a.DefaultBaseURL()
	}
	snap := &catalog.Snapshot{
		Models:  map[string]*catalog.Model{},
		Fetched: time.Now(),
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/v1/models", nil)
	if err == nil {
		if conn.APIKey != "" {
			req.Header.Set("Authorization", "Bearer "+conn.APIKey)
		}
		req.Header.Set("Accept", "application/json")
		if resp, err := hc.Do(req); err == nil {
			defer resp.Body.Close()
			if resp.StatusCode == 200 {
				var payload struct {
					Data []struct {
						ID            string `json:"id"`
						ContextLength int    `json:"context_length"`
					} `json:"data"`
				}
				if json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&payload) == nil {
					for _, r := range payload.Data {
						if r.ID == "" {
							continue
						}
						snap.Models[r.ID] = &catalog.Model{
							ID: r.ID, Owner: "typesafe", Endpoint: "systemone", Endpoints: []string{"systemone"},
							Protocols: []string{string(ProtoSystemOne)}, Context: r.ContextLength,
						}
					}
				}
			}
		}
	}
	if len(snap.Models) == 0 {
		// Known public TypeSafe System One model fallback.
		snap.Models["jev-1-14"] = &catalog.Model{
			ID: "jev-1-14", Owner: "typesafe", Endpoint: "systemone", Endpoints: []string{"systemone"},
			Protocols: []string{string(ProtoSystemOne)}, Context: 128000, InUSD: 0.10, OutUSD: 0.10, CachedUSD: 0.10,
		}
	}
	return snap, nil
}
