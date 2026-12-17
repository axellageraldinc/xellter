package provider

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestOpenAIPriceClassification(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"data": [
				{"id": "opencode/gpt-image-2.5-sunburst", "owned_by": "opencode"},
				{"id": "explicit-zero", "owned_by": "test", "pricing": {"input": 0, "output": 0}},
				{"id": "explicit-free-flag", "owned_by": "test", "pricing": {"free": true}},
				{"id": "suffix-model:free", "owned_by": "test"}
			]
		}`))
	}))
	defer srv.Close()

	snap, err := (openaiAdapter{}).FetchCatalog(context.Background(), srv.Client(), Conn{BaseURL: srv.URL})
	if err != nil {
		t.Fatalf("Fetch: %v", err)
	}

	unpriced := snap.Models["opencode/gpt-image-2.5-sunburst"]
	if unpriced == nil {
		t.Fatal("missing unpriced model")
	}
	if unpriced.Free {
		t.Errorf("unpriced model should not be marked Free=true")
	}

	zero := snap.Models["explicit-zero"]
	if zero == nil || !zero.Free {
		t.Errorf("explicit-zero should be marked Free=true, got %+v", zero)
	}

	flag := snap.Models["explicit-free-flag"]
	if flag == nil || !flag.Free {
		t.Errorf("explicit-free-flag should be marked Free=true, got %+v", flag)
	}

	suffix := snap.Models["suffix-model:free"]
	if suffix == nil || !suffix.Free {
		t.Errorf("suffix-model:free should be marked Free=true, got %+v", suffix)
	}
}
