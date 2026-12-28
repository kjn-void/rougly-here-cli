package locate

import (
	"math"
	"slices"
)

type Anchor struct {
	Point
	ID          string  `json:"id"`
	City        string  `json:"city,omitempty"`
	Country     string  `json:"country,omitempty"`
	Provider    string  `json:"provider,omitempty"`
	URL         string  `json:"url,omitempty"`
	Uncertainty float64 `json:"uncertaintyKm,omitempty"`
	RoundTrips  float64 `json:"roundTrips,omitempty"`
}

type Ping struct {
	Anchor                        Anchor
	SamplesMs                     []float64
	JitterMs                      float64
	RTT, MaxKm, LikelyKm, SigmaKm float64
	// Zero selects the default for simulated or imported measurements.
	NoiseMs float64
}

func (p Ping) perTrip() float64 { return p.RTT / max(1, p.Anchor.RoundTrips) }

func (p Ping) jitterPerTrip() float64 { return p.JitterMs / max(1, p.Anchor.RoundTrips) }

// Measure keeps the fastest reply for the distance limit and estimates
// timing jitter from the sample standard deviation of all valid replies.
func Measure(a Anchor, samples ...float64) Ping {
	p := Ping{Anchor: a, SamplesMs: make([]float64, 0, len(samples))}
	var mean, sumSquares float64

	for _, ms := range samples {
		if !(ms > 0) || math.IsInf(ms, 0) {
			continue
		}

		p.SamplesMs = append(p.SamplesMs, ms)
		if p.RTT == 0 || ms < p.RTT {
			p.RTT = ms
		}

		// Welford's update avoids cancellation for nearly identical timings.
		delta := ms - mean
		mean += delta / float64(len(p.SamplesMs))
		sumSquares += delta * (ms - mean)
	}

	if n := len(p.SamplesMs); n > 1 {
		p.JitterMs = math.Sqrt(sumSquares / float64(n-1))
	}

	p.MaxKm = min(MaxDistance, p.RTT/2*FibreLimit+a.Uncertainty)

	// Only the soft estimate discounts multiple trips. The hard bound uses the whole RTT.
	const defaultSlope = msPerKm * 1.5
	p.LikelyKm = clamp((p.perTrip()-6)/defaultSlope, 0, p.MaxKm)
	p.SigmaKm = 150 + .25*p.LikelyKm
	if a.RoundTrips > 1 {
		p.SigmaKm *= 1.6
	}

	// Before calibration, convert jitter using the default route inflation.
	p.SigmaKm = math.Hypot(p.SigmaKm, p.jitterPerTrip()/defaultSlope)
	return p
}

func Merge(prev, next []Ping) []Ping {
	out := slices.Clone(prev)
	byID := make(map[string]int, len(prev)+len(next))
	for i, r := range prev {
		byID[r.Anchor.ID] = i
	}

	for _, r := range next {
		if !(r.RTT > 0) || math.IsInf(r.RTT, 0) {
			continue
		}

		i, ok := byID[r.Anchor.ID]
		if !ok {
			byID[r.Anchor.ID] = len(out)
			out = append(out, r)
			continue
		}

		// Keep the fastest reply's metadata, but pool every timed sample.
		old := out[i]
		best := old
		if r.RTT < old.RTT {
			best = r
		}

		samples := slices.Concat(old.SamplesMs, r.SamplesMs)
		out[i] = Measure(best.Anchor, samples...)
		out[i].NoiseMs = best.NoiseMs
	}

	return out
}

// Mulberry32 matches the browser's seeded shuffle and per-route jitter.
func mulberry32(seed uint32) func() float64 {
	return func() float64 {
		seed += 0x6d2b79f5
		t := seed
		t = (t ^ (t >> 15)) * (t | 1)
		t ^= t + (t^(t>>7))*(t|61)
		return float64(t^(t>>14)) / 4294967296
	}
}

func Simulate(origin Point, seed uint32) []Ping {
	rng := mulberry32(seed)
	order := slices.Clone(simAnchors)
	for i := len(order) - 1; i > 0; i-- {
		j := int(rng() * float64(i+1))
		order[i], order[j] = order[j], order[i]
	}

	out := make([]Ping, len(order))
	for i, a := range order {
		inflation := 1.6 * (.8 + .5*rng())
		ms := 2*origin.Distance(a.Point)*inflation/200 + 8 + 1 + 3*rng()
		out[i] = Measure(a, ms)
	}

	return out
}

type Verdict struct {
	Claim    City    `json:"claim"`
	RuledOut bool    `json:"ruledOut"`
	ExcessKm float64 `json:"excessKm"`
}

func CheckClaim(claim City, results []Ping) Verdict {
	v := Verdict{Claim: claim}
	for _, r := range results {
		v.ExcessKm = max(v.ExcessKm, claim.Distance(r.Anchor.Point)-r.MaxKm)
	}

	v.RuledOut = v.ExcessKm > 0
	return v
}
