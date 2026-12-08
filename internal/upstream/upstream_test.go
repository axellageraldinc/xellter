package upstream

import (
	"testing"
	"time"

	"github.com/axellageraldinc/xellter/internal/catalog"
	"github.com/axellageraldinc/xellter/internal/config"
)

func testPool(t *testing.T) (*Pool, *catalog.Model) {
	t.Helper()
	cfg := config.Default()
	cfg.Providers = []config.Provider{{
		ID: "oa", Type: "openai", BaseURL: "https://api.openai.com",
		Keys: []config.ProviderKey{{Name: "main", KeyEnv: "OA_KEY"}},
	}}
	p := NewPool()
	p.Reload(cfg, map[string]string{"OA_KEY": "sk-test"}, nil)
	m := &catalog.Model{ID: "oa/gpt-4o", Provider: "oa", Endpoint: "chat", InUSD: 2.5, OutUSD: 10}
	return p, m
}

func TestKeyCheckCooldownBreakerAndReset(t *testing.T) {
	p, m := testPool(t)
	k := p.Get("oa/main")
	now := time.Now()
	if why := k.Check(m, nil, now); why != "" {
		t.Fatalf("expected usable key, got %q", why)
	}

	// 429 cools the key down.
	v := k.Failure(m.ID, 429, []byte(`{"error":{"message":"rate limit"}}`), 30*time.Second, now)
	if !v.Retry {
		t.Fatalf("429 must be retriable: %+v", v)
	}
	if why := k.Check(m, nil, now.Add(5*time.Second)); why == "" {
		t.Fatal("expected cooldown after 429")
	}
	if why := k.Check(m, nil, now.Add(31*time.Second)); why != "" {
		t.Fatalf("cooldown should have expired: %q", why)
	}

	// 5xx blocks the model temporarily on the key, not other models.
	k.ResetState()
	k.Failure(m.ID, 503, []byte(`upstream down`), 0, now)
	if why := k.Check(m, nil, now.Add(time.Second)); why == "" {
		t.Fatal("expected model blocked after 503")
	}
	other := &catalog.Model{ID: "oa/gpt-4o-mini", Provider: "oa", Endpoint: "chat", InUSD: 0.15, OutUSD: 0.6}
	if why := k.Check(other, nil, now.Add(time.Second)); why != "" {
		t.Fatalf("other model must stay usable: %q", why)
	}

	// Network errors open the circuit breaker after breakerFails.
	k.ResetState()
	for i := 0; i < breakerFails; i++ {
		k.Failure(m.ID, 0, nil, 0, now)
	}
	if why := k.Check(other, nil, now.Add(time.Second)); why != "circuit open" {
		t.Fatalf("expected circuit open, got %q", why)
	}

	// ResetState clears cooldowns and blocks.
	k.ResetState()
	if why := k.Check(m, nil, now.Add(time.Second)); why != "" {
		t.Fatalf("expected usable after ResetState, got %q", why)
	}
}

func TestBalanceEmptyBlocksPaidNotFree(t *testing.T) {
	p, paid := testPool(t)
	free := &catalog.Model{ID: "oa/free", Provider: "oa", Endpoint: "chat", Free: true}
	k := p.Get("oa/main")
	now := time.Now()
	k.Failure(paid.ID, 402, []byte(`{"error":{"code":"insufficient_quota"}}`), 0, now)
	if why := k.Check(paid, nil, now.Add(time.Second)); why == "" {
		t.Fatal("paid model should be paused after 402")
	}
	if why := k.Check(free, nil, now.Add(time.Second)); why != "" {
		t.Fatalf("free model should still be usable after 402: %q", why)
	}
}
