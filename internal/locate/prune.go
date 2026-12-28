package locate

import (
	"math"
	"sort"
)

// When the discs don't intersect, choose the largest consistent subset.
// Capped residuals break ties without favoring a single very tight disc.
func (e *Estimator) consensus(obs observations) []Ping {
	best, count, cost := vector{}, 0, math.Inf(1)

	score := func(v vector) {
		n, sum := 0, 0.
		for i := range obs {
			r := &obs[i]
			dot := v.dot(r.pos)
			if dot >= r.cosMax {
				n++
				sum += min(16, square((arc(dot)-r.LikelyKm)*r.invSigma))
			}
		}

		if n > count || n == count && sum < cost {
			best, count, cost = v, n, sum
		}
	}

	for _, c := range e.grid {
		score(c.v)
	}
	for _, r := range obs {
		if r.MaxKm < 300 {
			score(r.pos)
		}
	}

	if count < 5 || count == len(obs) || len(obs)-count > max(1, len(obs)*15/100) {
		return nil
	}

	clean := make([]Ping, 0, count)
	for _, r := range obs {
		if best.dot(r.pos) >= r.cosMax {
			clean = append(clean, r.Ping)
		}
	}

	return clean
}

func early(r Ping, d, excess, delay, k float64) (gap, spread float64) {
	trip := k * travel(d, excess)
	return delay + trip - r.perTrip(), math.Hypot(2+.1*trip, uncertainty(r.Anchor))
}

// Overlapping discs can hide a mislocated anycast endpoint. A suspect must
// still be implausibly fast after refitting without it.
func (e *Estimator) rejectEarly(results []Ping, center Point, fit regression) *Estimate {
	type suspect struct {
		index int
		z     float64
	}

	var suspects []suspect
	for i, r := range results {
		d := center.Distance(r.Anchor.Point)
		if d <= 400 || r.perTrip() >= fit.delay+physical(d, r.Anchor)+3 {
			continue
		}

		gap, spread := early(r, d, fit.excess[i], fit.delay, fit.k)
		if gap > max(18, 2.8*spread) {
			suspects = append(suspects, suspect{i, gap / spread})
		}
	}

	sort.SliceStable(suspects, func(i, j int) bool { return suspects[i].z > suspects[j].z })

	var best *Estimate
	dropped := make(map[int]bool)
	for _, s := range suspects {
		if len(dropped) >= max(1, len(results)/10) {
			break
		}

		clean := make([]Ping, 0, len(results)-1)
		for i, r := range results {
			if i != s.index && !dropped[i] {
				clean = append(clean, r)
			}
		}

		est := e.solve(clean, false)
		if est.Inflation == 0 {
			continue
		}

		r := results[s.index]
		d := est.Center.Distance(r.Anchor.Point)
		gap, spread := early(r, d, fit.excess[s.index], est.OverheadMs, est.Inflation)
		if d > r.MaxKm || gap > max(20, 3*spread) {
			dropped[s.index] = true
			best = &est
		}
	}

	return best
}
