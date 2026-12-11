package provider

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestOpenRouterFetchCatalog(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/models" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(`{
			"data": [
				{
					"id": "anthropic/claude-sonnet-4",
					"context_length": 200000,
					"architecture": {"modality": "text+image->text", "input_modalities": ["text", "image"]},
					"pricing": {"prompt": "0.000003", "completion": "0.000015", "input_cache_read": "0.0000003"},
					"supported_parameters": ["tools", "reasoning"]
				},
				{
					"id": "google/gemma-3-27b-it:free",
					"context_length": 131072,
					"architecture": {"modality": "text->text", "input_modalities": ["text"]},
					"pricing": {"prompt": "0", "completion": "0"},
					"supported_parameters": []
				},
				{
					"id": "openrouter/auto",
					"context_length": 2000000,
					"architecture": {"modality": "text->text", "input_modalities": ["text"]},
					"pricing": {"prompt": "-1", "completion": "-1"},
					"supported_parameters": []
				}
			]
		}`))
	}))
	defer srv.Close()

	ad := Get("openrouter")
	snap, err := ad.FetchCatalog(context.Background(), srv.Client(), Conn{
		ID:      "openrouter",
		Type:    "openrouter",
		BaseURL: srv.URL + "/api/v1",
	})
	if err != nil {
		t.Fatalf("FetchCatalog: %v", err)
	}
	if _, ok := snap.Models["openrouter/auto"]; ok {
		t.Fatalf("expected dynamic-priced openrouter/auto (-1) to be skipped, got %+v", snap.Models["openrouter/auto"])
	}
	paid := snap.Models["anthropic/claude-sonnet-4"]
	if paid == nil || paid.Free || paid.InUSD != 3 || paid.OutUSD != 15 || !paid.ToolCall || !paid.Reasoning || !paid.Vision {
		t.Fatalf("unexpected paid model: %+v", paid)
	}
	free := snap.Models["google/gemma-3-27b-it:free"]
	if free == nil || !free.Free || free.FreeSibling != "google/gemma-3-27b-it" {
		t.Fatalf("unexpected free model: %+v", free)
	}
}
