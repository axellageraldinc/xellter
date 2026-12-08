package upstream

import (
	"sync"
	"time"

	"github.com/axellageraldinc/xellter/internal/catalog"
	"github.com/axellageraldinc/xellter/internal/config"
	"github.com/axellageraldinc/xellter/internal/store"
)

// Window is one subscription budget window reported by a provider AccountPoller, in USD.
type Window struct {
	BudgetUSD    float64   `json:"budget_usd"`
	UsedUSD      float64   `json:"used_usd"`
	RemainingUSD float64   `json:"remaining_usd"`
	UsedFrac     float64   `json:"used_frac"`
	ResetsAt     time.Time `json:"resets_at"`
}

// PlanInfo is a provider's reported subscription plan state.
type PlanInfo struct {
	Name    string            `json:"name"`    // empty = no active plan
	Windows map[string]Window `json:"windows"` // e.g. five_hour, week, month
	Fetched time.Time         `json:"fetched"`
}

const infoFresh = 30 * time.Minute

// Account holds per-provider shared state (optional subscription plan, balance,
// and account-wide rate limits for providers that enforce them).
type Account struct {
	Name     string // provider ID
	Provider string // provider ID

	mu                sync.Mutex
	spend             []store.TimedCost // estimated plan-billed spend in USD
	rpm               []int64           // request times (ms), last minute
	free              []int64           // free-model request times (ms) since 00:00 UTC
	cooldown          time.Time         // account-wide rate limit cooldown
	freeRPMUntil      time.Time
	freeDailyUntil    time.Time
	planBlocked       time.Time
	balanceEmpty      time.Time
	blockN            int
	info              *PlanInfo
	infoKey           string // key that read quota/balance, "" = none
	balanceUSD        float64
	balanceAt         time.Time
	topupThresholdUSD float64
}

func startOfUTCDay(t time.Time) time.Time {
	u := t.UTC()
	return time.Date(u.Year(), u.Month(), u.Day(), 0, 0, 0, 0, time.UTC)
}

// SetInfo stores a provider's reported plan state.
func (a *Account) SetInfo(info *PlanInfo, key string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.info, a.infoKey = info, key
	if info != nil && info.Name != "" {
		a.planBlocked = time.Time{}
	}
}

// SetTopupThreshold sets the USD balance threshold above which tiered free limits lift.
func (a *Account) SetTopupThreshold(usd float64) {
	a.mu.Lock()
	a.topupThresholdUSD = usd
	a.mu.Unlock()
}

// SetBalance stores the account balance in USD.
func (a *Account) SetBalance(usd float64, at time.Time) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.balanceUSD, a.balanceAt = usd, at
	if usd > 0 {
		a.balanceEmpty = time.Time{}
	}
}

// QuotaKey returns the name of the key that read quota/balance ("" if none).
func (a *Account) QuotaKey() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.infoKey
}

// Tier returns the account's effective tier: "plan", "topup", or "free".
func (a *Account) Tier(now time.Time) string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.tier(now)
}

func (a *Account) tier(now time.Time) string {
	if a.info != nil {
		if a.info.Name != "" {
			return "plan"
		}
		if now.Sub(a.info.Fetched) < infoFresh {
			return "free"
		}
	}
	if !a.balanceAt.IsZero() && a.balanceUSD >= a.topupThresholdUSD {
		return "topup"
	}
	return "free"
}

func (a *Account) planName(now time.Time) string {
	if a.info != nil && a.info.Name != "" {
		return a.info.Name
	}
	return ""
}

func (a *Account) limits(t catalog.FreeTier, now time.Time) (rpm, daily int) {
	var tl catalog.TierLimit
	switch a.tier(now) {
	case "plan":
		tl = t.Plan
	case "topup":
		tl = t.Topup
	default:
		tl = t.Free
	}
	return tl.RPM, tl.Daily
}

func (a *Account) inScope(m *catalog.Model, snap *catalog.Snapshot, now time.Time) bool {
	if snap == nil || a.tier(now) != "plan" {
		return false
	}
	pl := snap.Plan(a.Provider, a.planName(now))
	return pl != nil && (config.MatchAny(pl.Scope, m.ID) || config.MatchAny(pl.Scope, m.WireID()))
}

func (a *Account) sums(now time.Time) (s5, sw, sm float64) {
	for _, s := range a.spend {
		age := now.Sub(time.UnixMilli(s.TS))
		if age <= 5*time.Hour {
			s5 += s.Cost
		}
		if age <= 7*24*time.Hour {
			sw += s.Cost
		}
		if age <= 30*24*time.Hour {
			sm += s.Cost
		}
	}
	return
}

func (a *Account) spentSince(t, now time.Time) float64 {
	var v float64
	for _, s := range a.spend {
		if ts := time.UnixMilli(s.TS); ts.After(t) && !ts.After(now) {
			v += s.Cost
		}
	}
	return v
}

// covered reports whether the model is currently covered by the account's plan.
func (a *Account) covered(m *catalog.Model, snap *catalog.Snapshot, now time.Time) bool {
	if now.Before(a.planBlocked) || !a.inScope(m, snap, now) {
		return false
	}
	over := func(spent, budget float64) bool { return budget > 0 && spent >= budget*0.97 }
	if a.info != nil && now.Sub(a.info.Fetched) < infoFresh && a.info.Name != "" {
		extra := a.spentSince(a.info.Fetched, now)
		for _, w := range a.info.Windows {
			if w.ResetsAt.After(now) && over(w.UsedUSD+extra, w.BudgetUSD) {
				return false
			}
		}
		return true
	}
	pl := snap.Plan(a.Provider, a.planName(now))
	if pl == nil {
		return false
	}
	s5, sw, sm := a.sums(now)
	return !(over(s5, pl.Budget5hUSD) || over(sw, pl.BudgetWeekUSD) || over(sm, pl.BudgetMonUSD))
}

// check applies account-wide limits. Tiered free-quota limits are enforced ONLY
// for providers that publish a FreeTier in the catalog snapshot.
func (a *Account) check(m *catalog.Model, snap *catalog.Snapshot, now time.Time) string {
	if now.Before(a.cooldown) {
		return Cooldown
	}
	inPlan := a.inScope(m, snap, now)
	switch {
	case m.Free:
		if now.Before(a.freeDailyUntil) {
			return DailyLimit
		}
		if now.Before(a.freeRPMUntil) {
			return RPMLimit
		}
	case inPlan && now.Before(a.planBlocked):
		return PlanLimit
	case !inPlan && now.Before(a.balanceEmpty):
		return NoBalance
	}
	if tier, ok := snap.HasTier(a.Provider); ok {
		rpm, daily := a.limits(tier, now)
		if rpm > 0 {
			a.rpm = prune(a.rpm, now.Add(-time.Minute).UnixMilli())
			if len(a.rpm) >= rpm {
				return RPMLimit
			}
		}
		if m.Free && daily > 0 {
			a.free = prune(a.free, startOfUTCDay(now).UnixMilli())
			if len(a.free) >= daily {
				return DailyLimit
			}
		}
	}
	return OK
}

func (a *Account) reserve(m *catalog.Model, now time.Time) {
	a.rpm = append(a.rpm, now.UnixMilli())
	if m.Free {
		a.free = append(a.free, now.UnixMilli())
	}
}

func (a *Account) reset() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.cooldown, a.freeRPMUntil, a.freeDailyUntil, a.planBlocked, a.balanceEmpty = time.Time{}, time.Time{}, time.Time{}, time.Time{}, time.Time{}
	a.blockN = 0
}

// AccountStatus is the dashboard view of a provider account.
type AccountStatus struct {
	Name        string            `json:"name"`
	Provider    string            `json:"provider"`
	Tier        string            `json:"tier"`
	Plan        string            `json:"plan"`
	PlanSource  string            `json:"plan_source"` // api | detected
	QuotaKey    string            `json:"quota_key"`
	Windows     map[string]Window `json:"windows,omitempty"`
	Estimated   [3]float64        `json:"estimated_spend"` // 5h, week, month in USD
	Budget      [3]float64        `json:"plan_budget"`     // 5h, week, month in USD
	RPMLimit    int               `json:"rpm_limit"`
	RPMUsed     int               `json:"rpm_used"`
	DailyLimit  int               `json:"daily_limit"`
	DailyUsed   int               `json:"daily_used"`
	BalanceUSD  float64           `json:"balance_usd"`
	BalanceAt   time.Time         `json:"balance_at"`
	Cooldown    time.Time         `json:"cooldown_until"`
	FreeBlocked time.Time         `json:"free_blocked_until"`
	PlanBlocked time.Time         `json:"plan_blocked_until"`
}

// Status snapshots the account for display.
func (a *Account) Status(snap *catalog.Snapshot, now time.Time) AccountStatus {
	a.mu.Lock()
	defer a.mu.Unlock()
	var rpm, daily int
	if tier, ok := snap.HasTier(a.Provider); ok {
		rpm, daily = a.limits(tier, now)
	}
	a.rpm = prune(a.rpm, now.Add(-time.Minute).UnixMilli())
	a.free = prune(a.free, startOfUTCDay(now).UnixMilli())
	st := AccountStatus{
		Name: a.Name, Provider: a.Provider, Tier: a.tier(now), Plan: a.planName(now),
		PlanSource: "detected", QuotaKey: a.infoKey,
		RPMLimit: rpm, RPMUsed: len(a.rpm), DailyLimit: daily, DailyUsed: len(a.free),
		BalanceUSD: a.balanceUSD, BalanceAt: a.balanceAt,
		Cooldown: a.cooldown, PlanBlocked: a.planBlocked,
	}
	st.FreeBlocked = a.freeDailyUntil
	if a.freeRPMUntil.After(st.FreeBlocked) {
		st.FreeBlocked = a.freeRPMUntil
	}
	if a.info != nil && a.info.Name != "" {
		st.PlanSource, st.Windows = "api", a.info.Windows
	}
	if snap != nil {
		if pl := snap.Plan(a.Provider, st.Plan); pl != nil {
			st.Estimated[0], st.Estimated[1], st.Estimated[2] = a.sums(now)
			st.Budget = [3]float64{pl.Budget5hUSD, pl.BudgetWeekUSD, pl.BudgetMonUSD}
		}
	}
	return st
}
