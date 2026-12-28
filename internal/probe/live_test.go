package probe

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"roughly-here-cli/internal/locate"
)

func TestHTTP(t *testing.T) {
	requests := make(chan *http.Request, 2)
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/slow" {
			<-r.Context().Done()
			return
		}

		requests <- r
		w.WriteHeader(http.StatusMethodNotAllowed)
	}))
	defer srv.Close()

	clock := httpTimer(srv.Client())
	ctx := context.Background()
	for range 2 {
		d, err := clock(ctx, srv.URL+"/ping?test=yes", time.Second)
		if err != nil || d <= 0 {
			t.Fatalf("HEAD: %s %v", d, err)
		}
	}

	a, b := <-requests, <-requests
	if a.Method != "HEAD" || a.Header.Get("Cache-Control") != "no-store" || a.URL.Query().Get("test") != "yes" || a.URL.Query().Get("r") == b.URL.Query().Get("r") {
		t.Fatal("expected uncached HEAD with fresh query parameter")
	}
	if a.RemoteAddr != b.RemoteAddr {
		t.Fatal("warm connection was not reused")
	}

	if _, err := clock(ctx, srv.URL+"/slow", 30*time.Millisecond); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("timeout: %v", err)
	}
}

func TestAdaptiveSampling(t *testing.T) {
	for _, tc := range []struct{ initial, ms, calls int }{{0, 200, 3}, {0, 120, 5}, {0, 30, 8}, {100, 120, 8}, {100, 200, 5}} {
		var minimum atomic.Int64
		minimum.Store(int64(tc.initial) * int64(time.Millisecond))

		calls := 0
		clock := func(context.Context, string, time.Duration) (time.Duration, error) {
			calls++
			if calls == 1 {
				return time.Microsecond, nil
			}
			return time.Duration(tc.ms) * time.Millisecond, nil
		}

		samples, err := sample(context.Background(), clock, "", time.Second, &minimum)
		if err != nil || len(samples) != tc.calls-1 || slices.Min(samples) != float64(tc.ms) || calls != tc.calls {
			t.Errorf("%+v: %v after %d calls, %v", tc, samples, calls, err)
		}
	}
}

func TestSampleSkipsFailedRequests(t *testing.T) {
	times := []time.Duration{1, 130, 0, 120, 123}
	clock := func(context.Context, string, time.Duration) (time.Duration, error) {
		ms := times[0]
		times = times[1:]
		if ms == 0 {
			return 0, context.DeadlineExceeded
		}
		return ms * time.Millisecond, nil
	}

	var minimum atomic.Int64
	got, err := sample(context.Background(), clock, "", time.Second, &minimum)
	if err != nil || !slices.Equal(got, []float64{130, 120, 123}) || minimum.Load() != int64(120*time.Millisecond) {
		t.Fatalf("got %v, minimum %d, err %v", got, minimum.Load(), err)
	}
}

func TestStagedRun(t *testing.T) {
	e := locate.New()
	origin, _ := locate.FindCity("Tokyo")
	delays := map[string]time.Duration{}
	for _, a := range locate.Public {
		delays[a.URL] = time.Duration((10 + .016*a.Distance(origin.Point)) * float64(time.Millisecond))
	}
	clock := func(_ context.Context, url string, _ time.Duration) (time.Duration, error) { return delays[url], nil }

	var log bytes.Buffer
	opts := Options{Timeout: time.Second, Debug: &log}
	results, err := run(context.Background(), e, opts, nil, locate.Public, clock)
	if err != nil || len(results) != 56 {
		t.Fatalf("got %d replies, %v\n%s", len(results), err, &log)
	}

	for _, stage := range []string{"Scouting (18", "Nearby (24", "Nearby (14", "Refining (8",
		"Estimate after 18 servers", "Estimate after 42 servers", "Estimate after 56 servers"} {
		if !strings.Contains(log.String(), stage) {
			t.Fatalf("missing stage %q", stage)
		}
	}

	log.Reset()
	merged, err := run(context.Background(), e, opts, results, locate.Public, clock)
	if err != nil || len(merged) < len(results) || strings.Contains(log.String(), "Scouting") {
		t.Fatalf("seeded run failed: %v\n%s", err, &log)
	}

	opts.All = true
	all, err := run(context.Background(), e, opts, nil, locate.Public, clock)
	if err != nil || len(all) != 238 {
		t.Fatalf("all got %d replies: %v", len(all), err)
	}
	if est := e.Estimate(all); est.NearestCity.Name != "Tokyo" {
		t.Fatalf("got %s", est.NearestCity.Name)
	}
}

func TestFailuresAndCancellation(t *testing.T) {
	e := locate.New()
	fail := func(context.Context, string, time.Duration) (time.Duration, error) { return 0, errors.New("offline") }
	if _, err := run(context.Background(), e, Options{}, nil, locate.Public, fail); err == nil {
		t.Fatal("accepted all failed samples")
	}

	ctx, cancel := context.WithCancel(context.Background())
	clock := func(context.Context, string, time.Duration) (time.Duration, error) { cancel(); return 0, ctx.Err() }
	if _, err := run(ctx, e, Options{}, nil, locate.Public, clock); !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v", err)
	}
}

func TestNearbyPrefersDifferentProviders(t *testing.T) {
	origin := locate.Point{}
	pool := []locate.Anchor{{ID: "a", Provider: "x"}, {ID: "b", Provider: "x"}, {ID: "c", Provider: "y"}}

	got := nearby(pool, nil, origin, 3)
	if len(got) != 2 || got[0].ID != "a" || got[1].ID != "c" {
		t.Fatalf("unexpected picks %v", got)
	}

	if len(nearby(pool, got, origin, 2)) != 0 {
		t.Fatal("metro quota ignored")
	}
}

func TestRefinementKeepsFasterReply(t *testing.T) {
	// One warm-up, seven nearby samples, then four serial rechecks.
	anchor := locate.Anchor{ID: "test", Point: locate.Point{Lat: 35, Lon: 139}}
	calls := 0
	clock := func(context.Context, string, time.Duration) (time.Duration, error) {
		calls++
		if calls == 10 {
			return 5 * time.Millisecond, nil
		}
		return 10 * time.Millisecond, nil
	}

	var log bytes.Buffer
	var updates []string
	opts := Options{Timeout: time.Second, Debug: &log}
	opts.OnUpdate = func(stage string, results []locate.Ping) {
		updates = append(updates, stage)
		if stage == "Refine 1/1" && results[0].RTT != 5 {
			t.Errorf("watch missed the improved RTT: %v", results[0].RTT)
		}
	}

	got, err := run(context.Background(), locate.New(), opts, nil, []locate.Anchor{anchor}, clock)
	if err != nil || len(got) != 1 || got[0].RTT != 5 || calls != 12 {
		t.Fatalf("got %v after %d requests, err %v", got, calls, err)
	}

	want := []float64{10, 10, 10, 10, 10, 10, 10, 10, 5, 10, 10}
	if !slices.Equal(got[0].SamplesMs, want) || got[0].JitterMs <= 0 {
		t.Fatalf("unexpected refinement samples: %+v", got[0])
	}

	if strings.Join(updates, ",") != "Scouting,Refine 1/1" || !strings.Contains(log.String(), "5.00 ms  (4/4 replies)") {
		t.Fatalf("updates %v, log %s", updates, &log)
	}
}
