package locate

import (
	"math"
	"slices"
	"testing"
)

func TestJitterAffectsOnlySoftDistances(t *testing.T) {
	a := Anchor{ID: "test", Uncertainty: 20}
	stable := Measure(a, 5.1, 5.2, 5.1, 5.3, 5.2)
	noisy := Measure(a, 5.1, 9.8, 7.3, 15.2, 8.4)

	if stable.RTT != noisy.RTT || stable.MaxKm != noisy.MaxKm || stable.LikelyKm != noisy.LikelyKm {
		t.Fatal("jitter changed the minimum or distance bounds")
	}
	if math.Abs(stable.JitterMs-math.Sqrt(.007)) > 1e-10 || noisy.SigmaKm <= stable.SigmaKm {
		t.Fatalf("unexpected jitter or spread: %+v %+v", stable, noisy)
	}

	m := newModel(prepare([]Ping{stable, noisy}))
	m.reweight(regression{})
	if m.samples[1].weight >= m.samples[0].weight {
		t.Fatalf("noisy endpoint had too much weight: %+v", m.samples)
	}

	_, stableSpread := early(stable, 500, 0, 0, 1.5)
	_, noisySpread := early(noisy, 500, 0, 0, 1.5)
	if noisySpread <= stableSpread {
		t.Fatal("outlier screening ignored jitter")
	}
}

func TestJitterPerTrip(t *testing.T) {
	a := Anchor{RoundTrips: 2}
	single := Measure(a, 20)
	steady := Measure(a, 20, 20, 20)
	variable := Measure(a, 20, 24, 28)

	if single.JitterMs != 0 || steady.JitterMs != 0 || steady.SigmaKm != single.SigmaKm {
		t.Fatal("single or constant timings changed the baseline")
	}
	if variable.JitterMs != 4 || variable.uncertaintyMs() != 2 {
		t.Fatalf("expected 2 ms jitter per trip: %+v", variable)
	}
}

func TestMergePoolsSamples(t *testing.T) {
	a := Anchor{ID: "one"}
	samples := []float64{12, 10, 0, math.NaN()}
	first := Measure(a, samples...)
	first.NoiseMs = 1.2
	samples[0] = 100

	got := Merge([]Ping{first}, []Ping{Measure(a, 14), Measure(a, 12, 10)})
	want := Measure(a, 12, 10, 14, 12, 10)
	if len(got) != 1 || !slices.Equal(got[0].SamplesMs, want.SamplesMs) || got[0].JitterMs != want.JitterMs ||
		got[0].NoiseMs != 1.2 || got[0].RTT != 10 {
		t.Fatalf("unexpected pooled timing: %+v", got)
	}

	got[0].SamplesMs[0] = 0
	if !slices.Equal(first.SamplesMs, []float64{12, 10}) {
		t.Fatal("merged samples alias an earlier snapshot")
	}
}

func TestJitterWidensDistanceContour(t *testing.T) {
	e := New()
	a := Anchor{ID: "test", Point: Point{Lat: 35, Lon: 139}}
	stable := e.Estimate([]Ping{Measure(a, 20, 20, 20)})
	noisy := e.Estimate([]Ping{Measure(a, 20, 30, 40)})

	if noisy.RadiusKm <= stable.RadiusKm || noisy.FeasibleAreaKm2 != stable.FeasibleAreaKm2 {
		t.Fatalf("radii %.2f -> %.2f, physical areas %.2f -> %.2f",
			stable.RadiusKm, noisy.RadiusKm, stable.FeasibleAreaKm2, noisy.FeasibleAreaKm2)
	}
}
