package upstream

import (
	"testing"
	"time"

	"github.com/axellageraldinc/xellter/internal/catalog"
	"github.com/axellageraldinc/xellter/internal/config"
	"github.com/axellageraldinc/xellter/internal/provider"
	"github.com/axellageraldinc/xellter/internal/store"
)

var now = time.Date(2026, 10, 24, 12, 0, 0, 0, time.UTC)

func snap() *catalog.Snapshot {
	return &catalog.Snapshot{
		Models: map[string]*catalog.Model{},
		Tiers: map[string]catalog.FreeTier{
			"kenari": {Free: catalog.TierLimit{RPM: 5, Daily: 50}, Topup: catalog.TierLimit{RPM: 10, Daily: 1000}, Plan: catalog.TierLimit{RPM: 25}},
		},
		Plans: map[string][]catalog.Plan{
			"kenari": {{Name: "Indie", BudgetWeekUSD: 1000, BudgetMonUSD: 4000, Scope: []string{"plan-*"}, FreeCache: []string{"plan-a"}}},
		},
	}
}

func snapWithFree(rpm, daily int) *catalog.Snapshot {
	s := snap()
	tier := s.Tiers["kenari"]
	tier.Free = catalog.TierLimit{RPM: rpm, Daily: daily}
	s.Tiers["kenari"] = tier
	return s
}

func key(t *testing.T, u config.ProviderKey) *Key {
	t.Helper()
	cfg := config.Default()
	cfg.Providers = []config.Provider{{ID: "kenari", Type: "kenari", BaseURL: "https://kenari.id", Keys: []config.ProviderKey{u}}}
	cfg.Clients = []config.Client{{Name: "c", Enabled: true}}
	p := NewPool()
	p.Reload(cfg, map[string]string{u.KeyEnv: "secret"}, nil)
	return p.Keys()[0]
}

func planKey(t *testing.T, u config.ProviderKey) *Key {
	t.Helper()
	k := key(t, u)
	k.Account().SetInfo(&PlanInfo{Name: "Indie", Windows: map[string]Window{
		"week": {BudgetUSD: 1000, UsedUSD: 0, ResetsAt: now.Add(7 * 24 * time.Hour)},
	}, Fetched: now}, k.Name)
	return k
}

func TestRPMAndDailyFreeLimits(t *testing.T) {
	k := key(t, config.ProviderKey{Name: "k", KeyEnv: "K"})
	free := &catalog.Model{ID: "f:free", Provider: "kenari", Free: true}
	for i := range 5 {
		if r := k.Reserve(free, snap(), now); r != OK {
			t.Fatalf("request %d: %s", i, r)
		}
	}
	if r := k.Reserve(free, snap(), now); r != RPMLimit {
		t.Fatalf("6th request in a minute: %q", r)
	}
	if r := k.Reserve(free, snap(), now.Add(61*time.Second)); r != OK {
		t.Fatalf("after the minute: %q", r)
	}
	k2 := key(t, config.ProviderKey{Name: "k2", KeyEnv: "K"})
	s2 := snapWithFree(1000, 50)
	for i := range 50 {
		if r := k2.Reserve(free, s2, now.Add(time.Duration(i)*time.Second)); r != OK {
			t.Fatalf("daily %d: %s", i, r)
		}
	}
	if r := k2.Reserve(free, s2, now.Add(time.Hour)); r != DailyLimit {
		t.Fatalf("51st free request: %q", r)
	}
	paid := &catalog.Model{ID: "p", Provider: "kenari", InUSD: 1}
	if r := k2.Reserve(paid, s2, now.Add(time.Hour)); r != OK {
		t.Fatalf("daily free quota must not block paid models: %q", r)
	}
	if r := k2.Reserve(free, s2, now.Add(25*time.Hour)); r != OK {
		t.Fatalf("window must roll: %q", r)
	}
}

func TestPlanCoverageAndBudgetExhaustion(t *testing.T) {
	k := planKey(t, config.ProviderKey{Name: "k", KeyEnv: "K"})
	in := &catalog.Model{ID: "plan-a", Provider: "kenari", InUSD: 1}
	out := &catalog.Model{ID: "other", Provider: "kenari", InUSD: 1}
	if !k.Covered(in, snap(), now) || k.Covered(out, snap(), now) {
		t.Fatal("scope wrong")
	}
	if !k.FreeCache(in, snap(), now) || k.FreeCache(&catalog.Model{ID: "plan-b", Provider: "kenari"}, snap(), now) {
		t.Fatal("free-cache wrong")
	}
	k.RecordSpend(now.Add(time.Minute), 980)
	if k.Covered(in, snap(), now.Add(2*time.Minute)) {
		t.Fatal("exhausted weekly budget must uncover plan models")
	}
	if !k.Covered(in, snap(), now.Add(8*24*time.Hour)) {
		t.Fatal("budget must recover when the window has reset")
	}
}

func TestFailureClassification(t *testing.T) {
	k := planKey(t, config.ProviderKey{Name: "k", KeyEnv: "K"})
	m := &catalog.Model{ID: "plan-a", Provider: "kenari", InUSD: 1}
	s := snap()

	v := k.Failure("plan-a", 429, []byte(`{"error":{"code":"plan_limit_reached","message":"x"}}`), 0, now)
	if !v.Retry || k.Check(m, s, now.Add(time.Second)) != PlanLimit {
		t.Fatalf("plan limit: %+v / %s", v, k.Check(m, s, now.Add(time.Second)))
	}
	k.ResetState()

	v = k.Failure("plan-a", 429, []byte(`{}`), 20*time.Second, now)
	if !v.Retry || k.Check(m, s, now.Add(5*time.Second)) != Cooldown || k.Check(m, s, now.Add(25*time.Second)) != OK {
		t.Fatal("429 with Retry-After must cool the key for that long")
	}
	k.ResetState()

	if v = k.Failure("plan-a", 400, []byte(`{"error":{"code":"bad_request","message":"messages is required"}}`), 0, now); v.Retry {
		t.Fatal("genuine client errors must not be retried")
	}
	v = k.Failure("plan-a", 400, []byte(`{"error":{"message":"Allowed models: plan-b, free-x:free"}}`), 0, now)
	if !v.Retry || k.Check(m, s, now) != NotAllowed || !k.AllowedModel("plan-b") {
		t.Fatal("allow list not learned from 400")
	}
	k.ResetState()

	// A 5xx is the model's or the provider's problem: it blocks that model and must NOT trip the key's
	// breaker, or one bad model would take every healthy model down with it.
	for range breakerFails {
		k.Failure("plan-a", 503, nil, 0, now)
	}
	if k.Check(&catalog.Model{ID: "other", Provider: "kenari", InUSD: 1}, s, now.Add(time.Second)) != OK {
		t.Fatal("a 5xx on one model must not make the whole key unusable")
	}
	if k.Check(&catalog.Model{ID: "plan-a", Provider: "kenari", InUSD: 1}, s, now.Add(time.Second)) != Blocked {
		t.Fatal("the model that failed must be blocked")
	}
	k.ResetState()
	// A transport failure says nothing about a model, so it does trip the breaker.
	for range breakerFails {
		k.Failure("plan-a", 0, nil, 0, now)
	}
	if k.Check(&catalog.Model{ID: "zzz", Provider: "kenari", InUSD: 1}, s, now.Add(time.Second)) != BreakerOpen {
		t.Fatal("breaker should open after repeated network errors")
	}
	if k.Check(&catalog.Model{ID: "zzz", Provider: "kenari", InUSD: 1}, s, now.Add(breakerOpen+time.Second)) != OK {
		t.Fatal("breaker should close after its open time")
	}
}

func TestAccountWideFailures(t *testing.T) {
	k := planKey(t, config.ProviderKey{Name: "k", KeyEnv: "K"})
	s := snap()
	free := &catalog.Model{ID: "f:free", Provider: "kenari", Free: true}
	paid := &catalog.Model{ID: "p", Provider: "kenari", InUSD: 1}

	if v := k.Failure("f:free", 429, []byte(`{"error":{"code":"free_quota_daily"}}`), 0, now); !v.Retry {
		t.Fatal("the free daily quota is retriable")
	}
	if r := k.Check(free, s, now); r != DailyLimit {
		t.Fatalf("free daily quota: %q", r)
	}
	if r := k.Check(paid, s, now); r != OK {
		t.Fatalf("a used free quota must not block paid models: %q", r)
	}
	k.ResetState()

	k.Failure("f:free", 429, []byte(`{"error":{"code":"free_quota_rpm"}}`), 0, now)
	if r := k.Check(free, s, now.Add(time.Second)); r != RPMLimit {
		t.Fatalf("free per-minute quota: %q", r)
	}
	k.ResetState()

	if v := k.Failure("p", 402, []byte(`{"error":{"code":"insufficient_balance"}}`), 0, now); !v.Retry || v.Reason != "insufficient balance" {
		t.Fatalf("402: %+v", v)
	}
	if r := k.Check(paid, s, now); r != NoBalance {
		t.Fatalf("empty balance: %q", r)
	}
	k.ResetState()

	// a provider rate limiting one model blocks that model only
	if v := k.Failure("plan-a", 429, []byte(`{"error":{"code":"upstream_error"}}`), 0, now); !v.Retry {
		t.Fatal("upstream_error is retriable")
	}
	if r := k.Check(&catalog.Model{ID: "plan-a", Provider: "kenari"}, s, now); r != Blocked {
		t.Fatalf("the model must be blocked: %q", r)
	}
	if r := k.Check(&catalog.Model{ID: "plan-b", Provider: "kenari"}, s, now); r != OK {
		t.Fatalf("another model must stay usable: %q", r)
	}
	k.ResetState()

	// a rejected key cools down on its own
	if v := k.Failure("p", 401, nil, 0, now); !v.Retry {
		t.Fatal("401 is retriable on another key")
	}
	if r := k.Check(paid, s, now.Add(time.Second)); r != Cooldown {
		t.Fatalf("rejected key: %q", r)
	}
	if r := k.Check(paid, s, now.Add(6*time.Minute)); r != OK {
		t.Fatalf("the cooldown must end: %q", r)
	}
}

func TestBlockBackoffGrowsAndSuccessResets(t *testing.T) {
	k := key(t, config.ProviderKey{Name: "k", KeyEnv: "K"})
	m := &catalog.Model{ID: "x", Provider: "kenari", InUSD: 1}
	k.Failure("x", 500, nil, 0, now)
	if k.Check(m, snap(), now.Add(10*time.Second)) != Blocked || k.Check(m, snap(), now.Add(cooldownBase+time.Second)) != OK {
		t.Fatal("first block should last the base cooldown")
	}
	k.Failure("x", 500, nil, 0, now.Add(time.Minute))
	if k.Check(m, snap(), now.Add(time.Minute+45*time.Second)) != Blocked {
		t.Fatal("second block should be longer (exponential)")
	}
	k.Success("x", now.Add(10*time.Minute))
	if k.Check(m, snap(), now.Add(10*time.Minute)) != OK {
		t.Fatal("success must clear the block")
	}
}

// A rejection that later succeeds must not stay in the panel: the key row shows
// the last error as current state, so a success has to clear it.
func TestSuccessClearsLastError(t *testing.T) {
	k := key(t, config.ProviderKey{Name: "k", KeyEnv: "K"})
	body := []byte(`{"error":{"code":"upstream_rejected","message":"the model's provider rejected the request."}}`)
	k.Failure("x", 400, body, 0, now)
	if st := k.Status(now); st.LastError == "" {
		t.Fatal("a rejected request must be reported")
	} else if st.LastOK.Equal(now) {
		t.Fatal("a failure must not count as an OK")
	}
	k.Success("x", now.Add(time.Minute))
	st := k.Status(now.Add(time.Minute))
	if st.LastError != "" {
		t.Fatalf("success must clear the last error, still %q", st.LastError)
	}
	if !st.LastOK.Equal(now.Add(time.Minute)) {
		t.Fatalf("success must record the OK time, got %v", st.LastOK)
	}
}

func TestSeededFromStoreAndLearnedAllowList(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	st.Log(store.Request{TS: time.Now().UnixMilli(), Upstream: "kenari/k", Model: "f:free", OK: true, Billing: "free"})
	st.Flush()
	cfg := config.Default()
	cfg.Providers = []config.Provider{{ID: "kenari", Type: "kenari", BaseURL: "https://kenari.id", Keys: []config.ProviderKey{{Name: "k", KeyEnv: "K"}}}}
	cfg.Clients = []config.Client{{Name: "c", Enabled: true}}
	p := NewPool()
	p.Reload(cfg, map[string]string{"K": "s"}, st)
	k := p.Keys()[0]
	if k.Account().Status(snap(), time.Now()).DailyUsed != 1 {
		t.Fatal("counters must be rebuilt from the request log after a restart")
	}
	k.SetAllowed([]string{"deepseek-v4"})
	if k.AllowedModel("glm-5") || !k.AllowedModel("deepseek-v4") {
		t.Fatal("learned allow list ignored")
	}
	k.SetAllowed(nil)
	if !k.AllowedModel("glm-5") {
		t.Fatal("an unrestricted key may call every model")
	}
}

func TestReloadKeepsStateAndMarksTheAccountKey(t *testing.T) {
	cfg := config.Default()
	cfg.Providers = []config.Provider{{ID: "kenari", Type: "kenari", BaseURL: "https://kenari.id", AccountKeyEnv: "KENARI_ACCOUNT_KEY", Keys: []config.ProviderKey{{Name: "k", KeyEnv: "K"}}}}
	cfg.Clients = []config.Client{{Name: "c", Enabled: true}}
	p := NewPool()
	p.Reload(cfg, map[string]string{"K": "s", "KENARI_ACCOUNT_KEY": "a"}, nil)
	k := p.Get("kenari/k")
	k.Failure("m", 500, nil, 0, now)
	p.Reload(cfg, map[string]string{"K": "s", "KENARI_ACCOUNT_KEY": "a"}, nil)
	if again := p.Get("kenari/k"); again != k || again.Check(&catalog.Model{ID: "m", Provider: "kenari"}, snap(), now.Add(time.Second)) != Blocked {
		t.Fatal("a reload must keep the key's failure state")
	}
	if p.Get("kenari/k").ReadOnly() {
		t.Fatal("a model key is not read-only")
	}
	acct := p.Get("account/kenari")
	if acct == nil || !acct.ReadOnly() {
		t.Fatalf("the account key: %+v", acct)
	}
	if keys := p.ClientKeys("c"); len(keys) != 1 {
		t.Fatalf("client keys: %v", keys)
	}
	if len(p.Accounts()) != 1 || p.Accounts()[0].Name != "kenari" {
		t.Fatalf("there is exactly one kenari account: %v", p.Accounts())
	}
}

func TestParseAllowed(t *testing.T) {
	list := provider.ParseKenariAllowed([]byte(`{"error":{"message":"model 'x' is not allowed by this key. Allowed models: cheap-b, free-a:free"}}`))
	if len(list) != 2 || list[0] != "cheap-b" || list[1] != "free-a:free" {
		t.Fatalf("allow list: %v", list)
	}
	if list := provider.ParseKenariAllowed([]byte(`{"error":{"message":"bad request"}}`)); len(list) != 0 {
		t.Fatal("an error without a list must not be parsed as one")
	}
}
