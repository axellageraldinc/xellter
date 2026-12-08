// Package spend finds a client whose spending has jumped (ADR 0041). It is pure: the caller reads the request log.
//
// It alerts and never blocks: a budget that refuses requests is a routing knob, and the gateway has none (ADR 0017).
// The point is to notice a runaway loop within the hour instead of at the end of the month.
package spend

import "sort"

// Spike is a client that spent far more in the last hour than it usually does.
type Spike struct {
	Client   string
	HourUSD  float64 // spent in the last hour (USD)
	UsualUSD float64 // the usual spend per hour over the rest of the week (USD)
}

// Window is how many hours the baseline covers.
const Window = 7 * 24

// Find returns the clients whose last hour cost at least factor times their usual hour and at least floor USD.
func Find(hour, week map[string]float64, factor, floor float64) []Spike {
	if factor <= 0 {
		return nil
	}
	var out []Spike
	for client, h := range hour {
		if h < floor {
			continue
		}
		usual := (week[client] - h) / float64(Window-1)
		if usual < 0 {
			usual = 0
		}
		if h >= factor*usual {
			out = append(out, Spike{Client: client, HourUSD: h, UsualUSD: usual})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].HourUSD != out[j].HourUSD {
			return out[i].HourUSD > out[j].HourUSD
		}
		return out[i].Client < out[j].Client
	})
	return out
}
