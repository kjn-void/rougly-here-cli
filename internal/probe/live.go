package probe

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"net/http/httptrace"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"roughly-here-cli/internal/locate"
)

type Options struct {
	All     bool
	Timeout time.Duration
	Debug   io.Writer

	// OnUpdate runs on the collector goroutine as replies arrive.
	OnUpdate func(stage string, results []locate.Ping)
}

func (o Options) log(format string, args ...any) {
	if o.Debug != nil {
		fmt.Fprintf(o.Debug, format+"\n", args...)
	}
}

type timer func(context.Context, string, time.Duration) (time.Duration, error)

func httpTimer(client *http.Client) timer {
	return func(ctx context.Context, url string, timeout time.Duration) (time.Duration, error) {
		ctx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()

		req, err := http.NewRequestWithContext(ctx, http.MethodHead, url, nil)
		if err != nil {
			return 0, err
		}

		q := req.URL.Query()
		q.Set("r", strconv.FormatUint(rand.Uint64(), 36))
		req.URL.RawQuery = q.Encode()
		req.Header.Set("Cache-Control", "no-store")

		// Start after DNS, TCP and TLS, even if a server closed the warm connection.
		// Trace hooks may run on transport goroutines.
		start := time.Now()
		var conn, elapsed atomic.Int64
		trace := &httptrace.ClientTrace{
			GotConn:              func(httptrace.GotConnInfo) { conn.Store(int64(time.Since(start))) },
			GotFirstResponseByte: func() { elapsed.Store(int64(time.Since(start)) - conn.Load()) },
		}

		resp, err := client.Do(req.WithContext(httptrace.WithClientTrace(ctx, trace)))
		if err != nil {
			return 0, err
		}
		resp.Body.Close()

		// Any HTTP status is a reply, including a 403 or 405.
		d := time.Duration(elapsed.Load())
		if d <= 0 {
			return 0, errors.New("invalid response time")
		}
		return d, nil
	}
}

func sample(ctx context.Context, clock timer, url string, timeout time.Duration, minimum *atomic.Int64) ([]float64, error) {
	// Discard the warm-up request.
	if _, err := clock(ctx, url, timeout); err != nil {
		return nil, err
	}

	fastest := time.Duration(minimum.Load())
	near, far := max(80*time.Millisecond, fastest+50*time.Millisecond), max(180*time.Millisecond, fastest+150*time.Millisecond)

	samples := make([]float64, 0, 7)
	var best time.Duration
	var lastErr error
	count := 4
	for i := 0; i < count && ctx.Err() == nil; i++ {
		d, err := clock(ctx, url, timeout)
		if err != nil {
			lastErr = err
			continue
		}

		if d <= 0 {
			continue
		}

		samples = append(samples, float64(d)/float64(time.Millisecond))
		if best == 0 || d < best {
			best = d
		}

		if i == 1 && best > far {
			break
		}
		if best < near {
			count = 7
		}
	}

	if best == 0 {
		if lastErr == nil {
			lastErr = errors.New("no valid samples")
		}
		return nil, lastErr
	}

	for old := minimum.Load(); old == 0 || int64(best) < old; old = minimum.Load() {
		if minimum.CompareAndSwap(old, int64(best)) {
			break
		}
	}

	return samples, nil
}

func measured(a locate.Anchor, samples []float64) locate.Ping {
	r := locate.Measure(a, samples...)
	r.NoiseMs = 1.2 // precise request-to-first-byte timing
	return r
}

func Run(ctx context.Context, e *locate.Estimator, opts Options, seed []locate.Ping) ([]locate.Ping, error) {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.MaxIdleConns = len(locate.Public)
	defer transport.CloseIdleConnections()

	client := &http.Client{Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	return run(ctx, e, opts, seed, locate.Public, httpTimer(client))
}

func run(ctx context.Context, e *locate.Estimator, opts Options, seed []locate.Ping, anchors []locate.Anchor, clock timer) ([]locate.Ping, error) {
	var minimum atomic.Int64
	for _, p := range seed {
		d := int64(p.RTT * float64(time.Millisecond))
		if minimum.Load() == 0 || d < minimum.Load() {
			minimum.Store(d)
		}
	}

	results := slices.Clone(seed)
	remaining := slices.Clone(anchors)
	var answered []locate.Anchor

	ask := func(stage string, batch []locate.Anchor) {
		if len(batch) == 0 || ctx.Err() != nil {
			return
		}
		opts.log("%s (%d servers)", stage, len(batch))

		// Batch can alias remaining, so enqueue before filtering.
		jobs := make(chan locate.Anchor, len(batch))
		asked := make(map[string]bool, len(batch))
		for _, a := range batch {
			jobs <- a
			asked[a.ID] = true
		}
		close(jobs)
		remaining = slices.DeleteFunc(remaining, func(a locate.Anchor) bool { return asked[a.ID] })

		type reply struct {
			ping locate.Ping
			err  error
		}
		replies := make(chan reply, len(batch))

		var wg sync.WaitGroup
		for range min(6, len(batch)) {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for a := range jobs {
					if ctx.Err() != nil {
						return
					}

					samples, err := sample(ctx, clock, a.URL, opts.Timeout, &minimum)
					replies <- reply{measured(a, samples), err}
				}
			}()
		}

		go func() {
			wg.Wait()
			close(replies)
		}()

		var fresh []locate.Ping
		for reply := range replies {
			p := reply.ping
			if reply.err != nil {
				opts.log("  %s failed (%v)", p.Anchor.ID, reply.err)
				continue
			}

			answered = append(answered, p.Anchor)
			opts.log("  %-26s %8.2f ms  %-18s  limit %7.1f km  %d samples  jitter %.2f ms",
				p.Anchor.ID, p.RTT, p.Anchor.City, p.MaxKm, len(p.SamplesMs), p.JitterMs)

			fresh = append(fresh, p)
			if opts.OnUpdate != nil && ctx.Err() == nil {
				opts.OnUpdate(stage, locate.Merge(results, fresh))
			}
		}

		results = locate.Merge(results, fresh)
	}

	// Reuse the estimate that drives selection for the end-of-round summary.
	estimate := func() locate.Estimate {
		est := e.Estimate(results)
		opts.log("  Estimate after %d servers: %.5f, %.5f  %s, %s  radius %.1f km  (%d used)",
			len(results), est.Center.Lat, est.Center.Lon, est.NearestCity.Name, est.NearestCity.Country,
			est.RadiusKm, len(est.Calibrated))
		return est
	}

	if len(seed) < 4 || opts.All {
		ask("Scouting", spread(remaining, 18))
		if opts.All && opts.Debug != nil && len(results) > 0 && len(remaining) > 0 {
			estimate()
		}
	}

	if opts.All {
		ask("Remaining endpoints", remaining)
	} else {
		for _, n := range []int{24, 14} {
			if len(results) == 0 || len(remaining) == 0 || ctx.Err() != nil {
				break
			}

			est := estimate()
			ask("Nearby", nearby(remaining, answered, est.Center, n))
		}
	}

	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if len(answered) == 0 {
		return nil, errors.New("no servers replied")
	}

	// Re-time the most useful endpoints serially to reduce self-induced queuing.
	pool := refinePool(estimate())
	opts.log("Refining (%d servers)", len(pool))
	for i, p := range pool {
		previous := p.RTT
		samples := make([]float64, 0, 4)
		timeout := min(opts.Timeout, max(1500*time.Millisecond, time.Duration(p.RTT*6*float64(time.Millisecond))))
		for range 4 {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}

			d, err := clock(ctx, p.Anchor.URL, timeout)
			if err != nil {
				opts.log("  %s recheck failed (%v)", p.Anchor.ID, err)
				break
			}

			if d > 0 {
				samples = append(samples, float64(d)/float64(time.Millisecond))
			}
		}

		// The refinement pool already includes the earlier samples.
		// Merge only the new replies, even if none improved the minimum.
		if len(samples) > 0 {
			recheck := measured(p.Anchor, samples)
			results = locate.Merge(results, []locate.Ping{recheck})
			p.RTT = min(previous, recheck.RTT)
		}

		opts.log("  %-26s %8.2f -> %7.2f ms  (%d/4 replies)", p.Anchor.ID, previous, p.RTT, len(samples))

		if opts.OnUpdate != nil && ctx.Err() == nil {
			stage := fmt.Sprintf("Refine %d/%d", i+1, len(pool))
			opts.OnUpdate(stage, results)
		}
	}

	return results, ctx.Err()
}
