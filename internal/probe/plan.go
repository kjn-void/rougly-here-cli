package probe

import (
	"cmp"
	"math"
	"math/rand/v2"
	"slices"
	"sort"

	"roughly-here-cli/internal/locate"
)

const samePlaceKm = 60

func scoutProvider(s string) bool {
	switch s {
	case "aws", "azure", "oracle", "vultr", "linode", "digitalocean", "ovh", "scaleway", "hetzner", "exoscale":
		return true
	}
	return false
}

// Farthest-first traversal from a random start spreads both coverage and load.
func spread(anchors []locate.Anchor, n int) []locate.Anchor {
	var pool []locate.Anchor
	for _, a := range anchors {
		if scoutProvider(a.Provider) {
			pool = append(pool, a)
		}
	}
	if len(pool) < n {
		pool = slices.Clone(anchors)
	}

	rand.Shuffle(len(pool), func(i, j int) { pool[i], pool[j] = pool[j], pool[i] })
	tight := func(i int) bool { return pool[i].Uncertainty <= 100 }
	sort.SliceStable(pool, func(i, j int) bool { return tight(i) && !tight(j) })
	if len(pool) <= n {
		return pool
	}

	picked := make([]locate.Anchor, 0, n)
	gap := make([]float64, len(pool))
	for i := range gap {
		gap[i] = math.Inf(1)
	}

	best := 0
	for len(picked) < n {
		a := pool[best]
		picked = append(picked, a)
		gap[best] = -1

		best = -1
		for i, b := range pool {
			if gap[i] < 0 {
				continue
			}

			gap[i] = min(gap[i], a.Distance(b.Point))
			if best < 0 || gap[i] > gap[best]+150 || math.Abs(gap[i]-gap[best]) <= 150 && tight(i) && !tight(best) {
				best = i
			}
		}
	}

	return picked
}

func nearby(remaining, answered []locate.Anchor, center locate.Point, n int) []locate.Anchor {
	type candidate struct {
		a            locate.Anchor
		bucket, dist float64
	}

	pool := make([]candidate, len(remaining))
	for i, a := range remaining {
		d := a.Distance(center)
		bucket := math.Round(d/15) * 15
		if a.Uncertainty >= 120 {
			bucket += 35
		}
		pool[i] = candidate{a, bucket, d}
	}

	slices.SortFunc(pool, func(a, b candidate) int {
		return cmp.Or(
			cmp.Compare(a.bucket, b.bucket),
			cmp.Compare(a.dist, b.dist),
			cmp.Compare(a.a.Uncertainty, b.a.Uncertainty),
			cmp.Compare(a.a.ID, b.a.ID),
		)
	})

	taken := slices.Clone(answered)
	// First fill slots with different providers, then relax provider diversity.
	for pass := range 2 {
		for _, c := range pool {
			if len(taken)-len(answered) >= n {
				break
			}

			here, duplicate := 0, false
			for _, a := range taken {
				if a.Distance(c.a.Point) < samePlaceKm {
					here++
					if a.ID == c.a.ID || pass == 0 && a.Provider != "" && a.Provider == c.a.Provider {
						duplicate = true
					}
				}
			}

			if here < 2 && !duplicate {
				taken = append(taken, c.a)
			}
		}
	}

	return taken[len(answered):]
}

func refinePool(est locate.Estimate) []locate.Ping {
	pool := slices.Clone(est.Calibrated)
	var picked []locate.Ping

	take := func(candidates []locate.Ping, limit int, distinct bool) {
		for _, r := range candidates {
			if len(picked) >= limit {
				return
			}
			if slices.ContainsFunc(picked, func(p locate.Ping) bool {
				return p.Anchor.ID == r.Anchor.ID || distinct && p.Anchor.Distance(r.Anchor.Point) < samePlaceKm
			}) {
				continue
			}

			picked = append(picked, r)
		}
	}

	sort.SliceStable(pool, func(i, j int) bool { return pool[i].RTT < pool[j].RTT })
	take(pool, 4, true)

	byDist := slices.Clone(pool)
	sort.SliceStable(byDist, func(i, j int) bool {
		return byDist[i].Anchor.Distance(est.Center) < byDist[j].Anchor.Distance(est.Center)
	})
	take(byDist, 8, true)

	take(pool, 8, false)
	return picked
}
