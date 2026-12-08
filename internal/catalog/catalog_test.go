package catalog

import (
	"context"
	"errors"
	"testing"
	"time"
)

type fakeSource struct {
	snap *Snapshot
	err  error
}

func (f *fakeSource) Fetch(context.Context) (*Snapshot, error) {
	if f.err != nil {
		return nil, f.err
	}
	return f.snap, nil
}

type kvMap map[string]string

func (m kvMap) KVGet(k string) string { return m[k] }
func (m kvMap) KVSet(k, v string)     { m[k] = v }

func TestEffectiveAndUndiscountedPrices(t *testing.T) {
	end := time.Now().Add(72 * time.Hour)
	m := &Model{
		ID: "m", Endpoint: "chat", InUSD: 0.10, OutUSD: 0.40, CachedUSD: 0.02,
		Promo:    &Promo{PercentOff: 90, StartsAt: time.Now().Add(-time.Hour), EndsAt: end},
		Upcoming: &Upcoming{EffectiveAt: end, InUSD: 1.0, OutUSD: 4.0},
	}
	if in, _ := m.Undiscounted(); in < 0.99 || in > 1.01 {
		t.Fatalf("undiscounted: %v", in)
	}
	if in, _, _ := m.Effective(time.Now(), 96*time.Hour); in != 1.0 {
		t.Fatalf("lookahead price: %v", in)
	}
	if in, _, _ := m.Effective(time.Now(), 0); in != 0.10 {
		t.Fatalf("current price: %v", in)
	}
}

func TestFailedRefreshKeepsLastSnapshotAndMarksItStale(t *testing.T) {
	src := &fakeSource{snap: &Snapshot{Models: map[string]*Model{"a": {ID: "a", Endpoint: "chat", Free: true}}, Fetched: time.Now()}}
	cache := kvMap{}
	c := New(src, cache)
	if err := c.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	src.err = errors.New("upstream down")
	if err := c.Refresh(context.Background()); err == nil {
		t.Fatal("expected error")
	}
	s := c.Snapshot()
	if s == nil || len(s.Models) != 1 || !s.Degraded {
		t.Fatalf("snapshot should be kept and flagged stale: %+v", s)
	}
	c2 := New(src, cache)
	if s := c2.Snapshot(); s == nil || len(s.Models) != 1 || !s.Degraded {
		t.Fatalf("cached catalog must load after restart: %+v", s)
	}
}

func TestMergeTreatsAllProvidersEqually(t *testing.T) {
	s1 := &fakeSource{snap: &Snapshot{Models: map[string]*Model{"gpt-4o": {ID: "gpt-4o", Endpoint: "chat", InUSD: 2.5}}, Fetched: time.Now()}}
	s2 := &fakeSource{snap: &Snapshot{Models: map[string]*Model{"claude-sonnet": {ID: "claude-sonnet", Endpoint: "chat", InUSD: 3.0}}, Fetched: time.Now()}}
	m := Merge(Named{ID: "openai", Src: s1}, Named{ID: "anthropic", Src: s2})
	snap, err := m.Fetch(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if snap.Models["openai/gpt-4o"] == nil || snap.Models["anthropic/claude-sonnet"] == nil {
		t.Fatalf("expected qualified models: %v", snap.IDs())
	}
	// Primary provider failing does NOT break secondary provider!
	s1.err = errors.New("timeout")
	snap, err = m.Fetch(context.Background())
	if err != nil {
		t.Fatalf("merge should degrade gracefully when first provider fails: %v", err)
	}
	if !snap.Degraded || snap.Models["openai/gpt-4o"] == nil || snap.Models["anthropic/claude-sonnet"] == nil {
		t.Fatalf("expected degraded snapshot keeping last good models: %+v", snap)
	}
}
