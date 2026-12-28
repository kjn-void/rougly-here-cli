package locate

import "math"

const (
	nearKm       = 3000.
	nearExtra    = .2
	minInflation = 1.2
	ridge        = .08
	ridgeTarget  = 1.45
)

func travel(d, excess float64) float64 { return (d + excess + nearExtra*min(d, nearKm)) * msPerKm }

// Combine independent location and timing errors in milliseconds per trip.
// The route noise floor still applies when jitter is zero or unknown.
func (p Ping) uncertaintyMs() float64 {
	return math.Hypot(.55*p.Anchor.Uncertainty*msPerKm, p.jitterPerTrip())
}

func physical(d float64, a Anchor) float64 { return max(0, d-a.Uncertainty) * (2 / FibreLimit) }

type regression struct {
	p              Point
	delay, k, cost float64
	excess         []float64
}

type sample struct {
	rtt, noise, cluster, trust, weight float64
}

type model struct {
	obs               observations
	samples           []sample
	kernel            []float32
	excess            []float64
	minRTT, kMin, syy float64
}

func newModel(obs observations) *model {
	n := len(obs)
	m := &model{
		obs:     obs,
		samples: make([]sample, n),
		kernel:  make([]float32, n*n),
		excess:  make([]float64, n),
		minRTT:  math.Inf(1),
		kMin:    minInflation,
	}

	for i, r := range obs {
		m.minRTT = min(m.minRTT, r.perTrip())
		m.samples[i] = sample{rtt: r.perTrip(), trust: 1}

		for j := i; j < n; j++ {
			d := arc(r.pos.dot(obs[j].pos))
			if d < 3.5*150 {
				val := float32(math.Exp(-d * d / (2 * 150 * 150)))
				m.kernel[i*n+j], m.kernel[j*n+i] = val, val
			}
		}
	}

	return m
}

// Start with raw RTTs. In subsequent rounds downweight only late arrivals,
// then discount clusters of nearby servers according to their remaining trust.
func (m *model) reweight(fit regression) {
	quad := 0.
	if fit.k > 0 {
		quad = .005 * clamp((30-max(0, m.minRTT-fit.delay))/15, 0, 1)
	}

	pos := fit.p.unit()
	for i, r := range m.obs {
		s := &m.samples[i]
		tr := max(0, s.rtt-fit.delay)

		noise := r.NoiseMs
		if noise == 0 {
			noise = 2
		}
		s.noise = math.Hypot(noise+.2*tr+quad*tr*tr, r.uncertaintyMs())

		if fit.k > 0 {
			tt := travel(arc(pos.dot(r.pos)), m.excess[i])
			late := (s.rtt - fit.delay - fit.k*tt) / (s.noise * s.cluster)
			s.trust = 1 / (1 + square(max(0, late)))
		}
	}

	m.syy = 0
	for i := range m.samples {
		s := &m.samples[i]
		neighbors := 0.
		for j := range m.samples {
			neighbors += float64(m.kernel[i*len(m.samples)+j]) * m.samples[j].trust
		}

		s.cluster = math.Pow(max(1, neighbors), .25)
		s.weight = s.trust / square(s.noise*s.cluster)
		m.syy += s.weight * s.rtt * s.rtt
	}
}

func (m *model) detours(net *network, p Point) {
	clear(m.excess)
	m.kMin = minInflation
	if !net.coast.land(p) {
		return
	}

	route := net.routes(p)
	origin := p.unit()
	sum, count := 0., 0
	for i, r := range m.obs {
		path, ok := route(r.Anchor.Point)
		d := arc(origin.dot(r.pos))
		if !ok {
			m.excess[i] = -1
			continue
		}

		if path.cable && d >= 400 {
			m.excess[i] = clamp(path.km-d, 0, .85*d)
			sum += m.excess[i] / d
			count++
		}
	}

	// Missing crossings get the average mapped ocean detour, capped at 18%.
	neutral := min(.18, sum/float64(max(1, count)))
	weights, detour := 0., 0.
	for i, r := range m.obs {
		d := max(400, p.Distance(r.Anchor.Point))
		if m.excess[i] < 0 {
			m.excess[i] = neutral * d
		}

		w := m.samples[i].weight
		weights += w
		detour += w * (1 + m.excess[i]/d)
	}

	m.kMin = max(1.05, minInflation/max(1, detour/weights))
}

// Solve RTT = delay + k * travel with a weak ridge on k. If delay hits
// its physical bound, solve again along that edge of the constraint box.
func (m *model) fit(v vector) (delay, k, cost float64) {
	var sw, sx, sy, sxx, sxy float64
	room := math.Inf(1)

	for i := range m.obs {
		r := &m.obs[i]
		d := arc(v.dot(r.pos))
		x := travel(d, m.excess[i])
		w, y := m.samples[i].weight, m.samples[i].rtt

		sw += w
		sx += w * x
		sy += w * y
		sxx += w * x * x
		sxy += w * x * y
		room = min(room, y-physical(d, r.Anchor))
	}
	room = max(0, room)

	xx, xy := sxx+ridge, sxy+ridge*ridgeTarget
	k = clamp((xy-sx*sy/sw)/(xx-sx*sx/sw), m.kMin, 2.2)
	free := (sy - k*sx) / sw
	delay = clamp(free, 0, room)

	if delay != free {
		k = clamp((xy-delay*sx)/xx, m.kMin, 2.2)
		delay = clamp((sy-k*sx)/sw, 0, room)
	}

	cost = m.syy - 2*k*sxy + k*k*sxx
	cost += -2*delay*sy + delay*delay*sw + 2*delay*k*sx
	cost += ridge * square(k-ridgeTarget)
	return
}

func (e *Estimator) calibrate(obs observations, cells []cell, seed Point, trace *SearchTrace) (regression, float64) {
	m := newModel(obs)
	m.reweight(regression{})

	best := regression{cost: math.Inf(1), excess: m.excess}
	consider := func(p Point, v vector, bonus float64) {
		delay, k, cost := m.fit(v)
		cost -= 2 * bonus
		if cost < best.cost {
			best.p, best.delay, best.k, best.cost = p, delay, k, cost
		}
	}

	if len(cells) == 0 {
		consider(seed, seed.unit(), 0)
	}
	for _, c := range cells {
		consider(c.Point, c.v, 0)
	}

	// Freeze the prior at the raw solution so fitting delay can't pull an
	// offshore estimate onto land merely by changing the prior strength.
	scale := 1.
	if !e.net.coast.land(best.p) {
		if _, km := nearest(best.p); km > 400 {
			scale = clamp((55-max(0, m.minRTT-best.delay))/15, 0, 1)
		}
	}

	if scale > 0 && len(cells) > 0 {
		best.cost = math.Inf(1)
		for _, c := range cells {
			consider(c.Point, c.v, scale*c.prior)
		}
	}

	var routed Point
	visit := func(p Point) {
		v := p.unit()
		if obs.feasible(v) {
			consider(p, v, scale*e.prior(p))
		}
	}

	for round := range trace.Calibration {
		best.cost = math.Inf(1)
		if round > 0 {
			m.reweight(best)
			if round == 1 || !e.net.coast.land(routed) || routed.Distance(best.p) > 200 {
				routed = best.p
				m.detours(e.net, routed)
			}
			neighborhood(best.p, 1, 6, visit)
		}

		neighborhood(best.p, .4, 5, visit)
		neighborhood(best.p, .08, 5, visit)

		trace.Calibration[round] = FitStep{Center: best.p, DelayMs: best.delay, Inflation: best.k}
	}

	m.reweight(best)
	perKm := best.k * msPerKm
	for i, s := range m.samples {
		path := max(0, (s.rtt-best.delay)/perKm-m.excess[i])
		likely, slope := path-nearExtra*nearKm, 1.
		if path < (1+nearExtra)*nearKm {
			slope = 1 + nearExtra
			likely = path / slope
		}

		obs[i].LikelyKm = min(obs[i].MaxKm, likely)
		obs[i].SigmaKm = s.noise * s.cluster / perKm / slope / math.Sqrt(s.trust)
		obs[i].invSigma = 1 / obs[i].SigmaKm
	}

	return best, scale
}
