package upstream

import (
	"sync"
	"time"
)

// Account holds per-provider shared cooldown state (rate limits and balance exhaustion).
type Account struct {
	Name     string // provider ID
	Provider string // provider ID

	mu           sync.Mutex
	cooldown     time.Time // provider-wide rate limit cooldown
	balanceEmpty time.Time // provider-wide insufficient-balance cooldown
	blockN       int
}

// AccountStatus is the dashboard view of one provider's shared cooldown state.
type AccountStatus struct {
	Name     string    `json:"name"`
	Provider string    `json:"provider"`
	Cooldown time.Time `json:"cooldown_until"`
}

// Status snapshots the account cooldown state.
func (a *Account) Status() AccountStatus {
	a.mu.Lock()
	defer a.mu.Unlock()
	return AccountStatus{
		Name:     a.Name,
		Provider: a.Provider,
		Cooldown: a.cooldown,
	}
}
