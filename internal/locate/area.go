package locate

import "math"

func (obs observations) dispersion(p Point) float64 {
	if len(obs) < 5 {
		return 1
	}

	chi, n := 0., 0
	for _, r := range obs {
		u2 := square((p.Distance(r.Anchor.Point) - r.LikelyKm) / max(1, r.SigmaKm))
		chi += min(9, u2)
		if u2 < 9 {
			n++
		}
	}

	if n < 4 {
		return 1
	}
	return clamp(chi/float64(n-3), 1, 3.5)
}

// Measure the 68.27% likelihood contour separately from the whole
// physically possible area. Zoom in when the global grid undersamples it.
func (est *Estimate) measureArea(obs observations, mle Point, cells []cell, scores []float64, possible bool) {
	cut := est.PeakLogL + math.Log(1-.6827)*obs.dispersion(mle)
	area, hits, span := 0., 0, 0.

	if possible {
		for i, c := range cells {
			est.FeasibleAreaKm2 += c.area
			if scores[i] >= cut {
				area += c.area
				hits++
				span = max(span, math.Abs(c.Lat-mle.Lat), math.Abs(wrapLon(c.Lon-mle.Lon))*mle.lonScale())
			}
		}
	}

	if hits < 30 {
		area = est.localArea(obs, mle, span, cut, possible, true, area)
	}
	if possible && len(cells) < 30 {
		est.FeasibleAreaKm2 = est.localArea(obs, est.Center, span, cut, true, false, est.FeasibleAreaKm2)
	}

	est.RadiusKm = 2 * earth * math.Asin(math.Sqrt(clamp(area/(4*math.Pi*earth*earth), 0, 1)))
}

func (est *Estimate) localArea(obs observations, p Point, span, cut float64, possible, contour bool, fallback float64) float64 {
	scale := p.lonScale()
	for _, half := range []float64{24, 12, 6, 1, .17, .03} {
		if span == 0 && half > 6 {
			continue
		}

		// Don't clip elongated contours that already hit distant coarse cells.
		if contour && span > 0 && half < 24 && half < span+.5 {
			continue
		}

		dy := half / 20
		dx := dy / scale
		area, n := 0., 0

		for i := range 41 {
			for j := range 41 {
				q := wrap(p.Lat-half+float64(i)*dy, p.Lon-half/scale+float64(j)*dx)
				v := q.unit()
				if possible && !obs.feasible(v) {
					continue
				}

				l, viol := obs.evaluate(v)
				if !possible {
					est.PeakLogL = max(est.PeakLogL, l)
				}
				if (possible && viol > 0) || (contour && l < cut) {
					continue
				}

				area += dy * kmPerDegree * dx * kmPerDegree * max(.01, math.Cos(q.Lat*degree))
				n++
			}
		}

		if n >= 30 || half == .03 || contour && span > 0 && half <= span+1 {
			if n == 0 {
				return square(dy * kmPerDegree)
			}
			return area
		}
	}

	return fallback
}
