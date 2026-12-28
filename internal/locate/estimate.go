package locate

import "math"

type Estimate struct {
	Center                    Point
	NearestCity               City
	NearestCityKm, RadiusKm   float64
	FeasibleAreaKm2, PeakLogL float64
	OverheadMs, Inflation     float64 // Inflation is zero when calibration wasn't possible.
	Calibrated                []Ping
	Search                    SearchTrace
}

// SearchTrace belongs to the accepted solution. Trial fits made while
// checking suspected outliers never appear in the final trace.
type SearchTrace struct {
	GridPoints, FeasiblePoints int
	Start                      Point
	Passes                     [5]Point
	Calibration                [3]FitStep
	ExclusionReason            string
}

type FitStep struct {
	Center             Point
	DelayMs, Inflation float64
}

// An Estimator reuses the coarse prior and cached overland links across
// successive probe rounds. Use a separate instance per concurrent run.
type Estimator struct {
	net    *network
	lights lights
	grid   []cell
}

type cell struct {
	Point
	v           vector
	prior, area float64
}

func New() *Estimator {
	e := &Estimator{net: loadNetwork(), lights: loadLights(), grid: make([]cell, 0, 90*180)}

	for lat := -89.; lat < 90; lat += 2 {
		for lon := -179.; lon < 180; lon += 2 {
			p := Point{lat, lon}

			// Give a coarse cell credit for a town anywhere inside it.
			best := 0.
			for a := -.75; a <= .75; a += .5 {
				for b := -.75; b <= .75; b += .5 {
					best = max(best, e.prior(Point{lat + a, lon + b}))
				}
			}

			e.grid = append(e.grid, cell{p, p.unit(), float64(float32(best)), square(2*kmPerDegree) * math.Cos(lat*degree)})
		}
	}

	return e
}

func (e *Estimator) prior(p Point) float64 {
	v := 1.5 * e.lights.brightness(p)
	if e.net.coast.land(p) {
		v++
	}
	return v
}

type observation struct {
	Ping
	pos              vector
	cosMax, invSigma float64
}

type observations []observation

func prepare(results []Ping) observations {
	obs := make(observations, len(results))
	for i, r := range results {
		limit := math.Cos(r.MaxKm / earth)
		if r.MaxKm >= MaxDistance-1e-6 {
			limit = math.Inf(-1)
		}
		obs[i] = observation{r, r.Anchor.unit(), limit, 1 / r.SigmaKm}
	}

	return obs
}

func (obs observations) feasible(v vector) bool {
	for i := range obs {
		if v.dot(obs[i].pos) < obs[i].cosMax {
			return false
		}
	}

	return true
}

func (obs observations) evaluate(v vector) (logL, violation float64) {
	sum := 0.
	for i := range obs {
		r := &obs[i]
		d := arc(v.dot(r.pos))
		violation += max(0, d-r.MaxKm)
		sum += square((d - r.LikelyKm) * r.invSigma)
	}

	return -.5 * sum, violation
}

func neighborhood(center Point, step float64, n int, visit func(Point)) {
	scale := 1 / center.lonScale()
	for a := -n; a <= n; a++ {
		for b := -n; b <= n; b++ {
			visit(wrap(center.Lat+float64(a)*step, center.Lon+float64(b)*step*scale))
		}
	}
}

func refine(start Point, passes, n int, trace []Point, score func(Point) float64) (Point, float64) {
	p, best, step := start, score(start), 2.

	for i := range passes {
		step /= 5
		neighborhood(p, step, n, func(q Point) {
			if s := score(q); s > best {
				p, best = q, s
			}
		})

		if trace != nil {
			trace[i] = p
		}
	}

	p.Lon = wrapLon(p.Lon)
	return p, best
}

// Small intersections can fall entirely between the 2-degree grid points.
func (e *Estimator) seed(obs observations) (Point, bool) {
	start, best := Point{}, math.Inf(1)
	for _, c := range e.grid {
		if _, v := obs.evaluate(c.v); v < best {
			start, best = c.Point, v
		}
	}

	p, score := refine(start, 5, 6, nil, func(q Point) float64 { _, v := obs.evaluate(q.unit()); return -v })
	if score == 0 {
		return p, true
	}
	return start, false
}

func (e *Estimator) Estimate(results []Ping) Estimate { return e.solve(results, true) }

func (e *Estimator) solve(results []Ping, prune bool) Estimate {
	if len(results) == 0 {
		city, d := nearest(Point{})
		return Estimate{NearestCity: city, NearestCityKm: d, RadiusKm: MaxDistance, FeasibleAreaKm2: 4 * math.Pi * earth * earth}
	}

	obs := prepare(results)
	var cells []cell
	for i := range e.grid {
		c := &e.grid[i]
		if obs.feasible(c.v) {
			cells = append(cells, *c)
		}
	}

	var start Point
	possible := len(cells) > 0
	if !possible {
		start, possible = e.seed(obs)
		if !possible && prune && len(obs) >= 6 {
			if clean := e.consensus(obs); clean != nil {
				est := e.solve(clean, false)
				est.Search.ExclusionReason = "conflicting physical limits"
				return est
			}
		}
	}

	trace := SearchTrace{GridPoints: len(e.grid), FeasiblePoints: len(cells)}
	var fit regression
	scale := 1.
	if possible && len(obs) >= 4 {
		fit, scale = e.calibrate(obs, cells, start, &trace)
	}

	// Find both the posterior mode (reported location) and the raw maximum
	// likelihood (used to size the confidence region without the prior).
	scores := make([]float64, len(cells))
	ranked, peak := math.Inf(-1), math.Inf(-1)
	var raw Point

	for i, c := range cells {
		l, _ := obs.evaluate(c.v)
		scores[i] = l

		if l > peak {
			raw, peak = c.Point, l
		}
		if s := l + scale*c.prior; s > ranked {
			start, ranked = c.Point, s
		}
	}

	trace.Start = start
	center, _ := refine(start, len(trace.Passes), 6, trace.Passes[:], func(q Point) float64 {
		l, v := obs.evaluate(q.unit())
		if v > 0 {
			return -1e12 - v
		}
		return l + scale*e.prior(q)
	})

	peak, violation := obs.evaluate(center.unit())
	possible = violation == 0
	if prune && possible && len(obs) >= 8 && fit.k > 0 {
		if clean := e.rejectEarly(results, center, fit); clean != nil {
			clean.Search.ExclusionReason = "unexpectedly fast reply confirmed by refitting"
			return *clean
		}
	}

	mle := center
	if possible {
		if len(cells) == 0 {
			raw = center
		}

		p, l := refine(raw, 3, 3, nil, func(q Point) float64 {
			l, v := obs.evaluate(q.unit())
			if v > 0 {
				return math.Inf(-1)
			}
			return l
		})

		if l >= peak {
			mle, peak = p, l
		}
	}

	city, d := nearest(center)
	est := Estimate{
		Center:        center,
		Search:        trace,
		NearestCity:   city,
		NearestCityKm: d,
		PeakLogL:      peak,
		OverheadMs:    fit.delay,
		Inflation:     fit.k,
		Calibrated:    make([]Ping, len(obs)),
	}

	for i, r := range obs {
		est.Calibrated[i] = r.Ping
	}

	est.measureArea(obs, mle, cells, scores, possible)
	return est
}
