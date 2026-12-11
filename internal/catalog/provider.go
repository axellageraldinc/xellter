package catalog

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"
)

// Named is a catalog source paired with its provider ID.
// When BareIDs is true (legacy migrated configs), models keep their bare IDs;
// otherwise every model is qualified as "<ID>/<model>".
type Named struct {
	ID      string
	BareIDs bool
	Src     Source
}

// Merge returns one source out of any number of providers. Every provider is
// treated equally: a provider that cannot be reached keeps the models of its
// last good fetch so one flaky upstream never takes down other providers.
// Fetch only returns an error if zero providers succeeded and no cached models
// exist.
func Merge(sources ...Named) Source {
	return &merged{
		sources: sources,
		last:    map[string]*Snapshot{},
	}
}

type merged struct {
	sources []Named
	mu      sync.Mutex
	last    map[string]*Snapshot // provider ID -> last good snapshot (models already qualified)
}

func (m *merged) Fetch(ctx context.Context) (*Snapshot, error) {
	out := &Snapshot{
		Models:  map[string]*Model{},
		Fetched: time.Now(),
	}
	if len(m.sources) == 0 {
		return out, nil
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	var (
		okCount int
		errs    []string
	)
	for _, n := range m.sources {
		s, err := n.Src.Fetch(ctx)
		if err == nil {
			okCount++
			q := qualifySnapshot(n.ID, n.BareIDs, s)
			m.last[n.ID] = q
			mergeInto(out, n.ID, q)
		} else {
			errs = append(errs, fmt.Sprintf("%s: %v", n.ID, err))
			if prev, ok := m.last[n.ID]; ok {
				out.Degraded = true
				mergeInto(out, n.ID, prev)
			}
		}
	}
	if okCount == 0 && len(out.Models) == 0 {
		return nil, fmt.Errorf("all providers failed (%s)", strings.Join(errs, "; "))
	}
	if okCount < len(m.sources) {
		out.Degraded = true
	}
	return out, nil
}

func qualifySnapshot(provider string, bare bool, s *Snapshot) *Snapshot {
	cp := &Snapshot{
		Models:  make(map[string]*Model, len(s.Models)),
		Fetched: s.Fetched,
	}
	for id, m := range s.Models {
		mc := *m
		mc.Provider = provider
		if mc.UpstreamModel == "" {
			mc.UpstreamModel = id
		}
		if !mc.Free && mc.InUSD == 0 && mc.OutUSD == 0 && !mc.HasPaidLines() {
			mc.Free = true
		}
		if !bare {
			mc.ID = provider + "/" + id
			if mc.FreeSibling != "" && !strings.HasPrefix(mc.FreeSibling, provider+"/") {
				mc.FreeSibling = provider + "/" + mc.FreeSibling
			}
		}
		cp.Models[mc.ID] = &mc
	}
	return cp
}

func mergeInto(dst *Snapshot, provider string, src *Snapshot) {
	if src == nil {
		return
	}
	for id, mod := range src.Models {
		if _, taken := dst.Models[id]; !taken {
			dst.Models[id] = mod
		}
	}
}
