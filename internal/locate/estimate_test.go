package locate

import (
	"math"
	"testing"
)

// Recorded with the original TypeScript simulator (seed 1), cable graph and lights enabled.
func TestReference(t *testing.T) {
	e := New()

	for _, tc := range []struct {
		name, city                         string
		lon, lat, radius, delay, inflation float64
	}{
		{"Tokyo", "Tokyo", 139.7500335548782, 36.21408, 250.17065471590672, 8.685503702055868, 1.2062852029760143},
		{"Dallas", "Dallas", -97.25004424992977, 32.74976, 225.71235372733068, 10.953074155974711, 1.2916391553648987},
		{"Nairobi", "Nairobi", 36.75032602907743, -1.25024, 664.8861486036036, 10.838758943020613, 1.2718921341614031},
		{"Sydney", "Sydney", 151.2494819244473, -33.75008, 219.40888123204087, 9.679550281899155, 1.1974528953640629},
		{"Amsterdam", "Amsterdam", 4.749542093186392, 52.249919999999996, 216.49116032251266, 9.768057212543289, 1.3110194385714726},
		{"Chicago", "Chicago", -88.24915144209734, 42.062400000000004, 201.03831433510695, 9.345191791593514, 1.3427619394451937},
		{"Sao Paulo", "Rio de Janeiro", -43.25013039647115, -22.749760000000002, 657.5405968261666, 4.714021941863542, 1.226888658882584},
		{"London", "London", -0.2495747943914921, 51.6592, 170.526063504722, 9.266033374984216, 1.3081806858434422},
		{"Honolulu", "Honolulu", -154.00046662226464, 20.499519999999993, 764.6512819316126, 9.659561629244347, 1.4510081359430844},
		{"Auckland", "Auckland", 174.74981533534333, -36.7504, 228.955333206509, 11.309808292730995, 1.1932318499669374},
		{"Paris", "Lille", 3.249957155982429, 50.25056000000001, 220.34688786554077, 9.207682418615143, 1.3604768951914568},
		{"Seoul", "Daejeon", 126.75012965351982, 36.7504, 304.30957455487595, 8.074358416316006, 1.1750646009325156},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, _ := FindCity(tc.name)
			got := e.Estimate(Simulate(c.Point, 1))

			if got.NearestCity.Name != tc.city ||
				got.Center.Distance(Point{tc.lat, tc.lon}) > .01 ||
				math.Abs(got.RadiusKm-tc.radius) > .01 ||
				math.Abs(got.OverheadMs-tc.delay) > 1e-4 ||
				math.Abs(got.Inflation-tc.inflation) > 1e-4 {
				t.Errorf("got %s %+v radius %f delay %f stretch %f, want %+v", got.NearestCity.Name, got.Center, got.RadiusKm, got.OverheadMs, got.Inflation, tc)
			}
		})
	}
}

func TestPhysicalBounds(t *testing.T) {
	for _, c := range Cities {
		if CheckClaim(c, Simulate(c.Point, 5)).RuledOut {
			t.Errorf("simulation ruled out %s", c.Name)
		}
	}

	for _, ms := range []float64{-1, math.Inf(1), math.NaN()} {
		if p := Measure(Anchor{}, ms); p.RTT != 0 || p.MaxKm != 0 {
			t.Errorf("bad timing accepted: %+v", p)
		}
	}

	a := Anchor{Uncertainty: 20, RoundTrips: 3}
	p := Measure(a, 30)
	if math.Abs(p.MaxKm-3098) > .001 || p.LikelyKm >= Measure(Anchor{}, 30).LikelyKm {
		t.Errorf("unexpected multi-trip bounds: %+v", p)
	}
}

func TestSmallIntersection(t *testing.T) {
	c, _ := FindCity("Tokyo")
	pings := Simulate(c.Point, 3)
	for i, p := range pings {
		if p.Anchor.ID == "nrt" {
			pings[i] = Measure(p.Anchor, .5)
		}
	}

	est := New().Estimate(pings)
	if est.Center.Distance(c.Point) > 52 || est.Inflation == 0 || est.FeasibleAreaKm2 == 0 {
		t.Errorf("missed small feasible region: %+v", est.Center)
	}
}

func TestContradictory(t *testing.T) {
	e := New()
	a, b := Measure(Anchor{Point: Point{0, 0}}, 2), Measure(Anchor{Point: Point{0, 90}}, 2)
	if est := e.Estimate([]Ping{a, b}); est.FeasibleAreaKm2 != 0 || math.IsNaN(est.RadiusKm) {
		t.Fatal("contradictory measurements should be infeasible")
	}

	c, _ := FindCity("Dallas")
	pings := Simulate(c.Point, 7)
	bad := Measure(Anchor{ID: "bad", Point: Point{26.85, 80.94}, Uncertainty: 30}, 4)

	est := e.Estimate(append(pings, bad))
	if len(est.Calibrated) != len(pings) || est.Center.Distance(c.Point) > 300 {
		t.Fatalf("outlier moved estimate to %+v", est.Center)
	}
}

func TestEarlyOutlier(t *testing.T) {
	// Reproduce the Chicago case from the TypeScript realistic test fixtures.
	c, _ := FindCity("Chicago")
	rng := mulberry32(101)
	var pings []Ping

	for _, a := range Public {
		d := a.Distance(c.Point)
		k := 1.2 + rng()*.35
		roll, extra := rng(), rng()
		ms := 12 + travel(d, 0)*k + min(rng(), rng(), rng(), rng())*4

		if d > 800 && roll < .08 {
			ms += 40 + extra*200
		}
		if a.ID == "aws-eu-west-2" {
			ms = 65
		}

		pings = append(pings, Measure(a, math.Round(ms*10)/10))
	}

	est := New().Estimate(pings)
	if est.Center.Distance(c.Point) > 100 || len(est.Calibrated) != len(pings)-1 {
		t.Fatalf("unexpected fit %+v with %d anchors", est.Center, len(est.Calibrated))
	}

	for _, p := range est.Calibrated {
		if p.Anchor.ID == "aws-eu-west-2" {
			t.Fatal("implausibly fast London endpoint was retained")
		}
	}
}

func TestRouting(t *testing.T) {
	n := loadNetwork()
	chicago := Point{41.88, -87.63}
	route := n.routes(chicago)

	for _, tc := range []struct {
		p     Point
		cable bool
	}{
		{Point{40.7, -74}, false}, {Point{51.5, -.1}, true}, {Point{35.7, 139.7}, true}, {Point{21.3, -157.9}, true},
	} {
		r, ok := route(tc.p)
		if !ok || r.cable != tc.cable || r.km+.01 < chicago.Distance(tc.p) {
			t.Errorf("route to %+v: %+v, found %t", tc.p, r, ok)
		}
	}

	if _, ok := n.routes(Point{35, -40})(chicago); ok {
		t.Error("route from open sea")
	}
}
