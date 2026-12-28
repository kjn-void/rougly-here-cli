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

func sample(ctx context.Context, clock timer, url string, timeout time.Duration, minimum *atomic.Int64) (time.Duration, error) {
	// Discard the warm-up request.
	if _, err := clock(ctx, url, timeout); err != nil {
		return 0, err
	}

	fastest := time.Duration(minimum.Load())
	near, far := max(80*time.Millisecond, fastest+50*time.Millisecond), max(180*time.Millisecond, fastest+150*time.Millisecond)

	var best time.Duration
	var lastErr error
	count := 4
	for i := 0; i < count && ctx.Err() == nil; i++ {
		d, err := clock(ctx, url, timeout)
		if err != nil {
			lastErr = err
			continue
		}

		if d > 0 && (best == 0 || d < best) {
			best = d
		}

		if i == 1 && best > far {
			break
		}
		if best > 0 && best < near {
			count = 7
		}
	}

	if best == 0 {
		if lastErr == nil {
			lastErr = errors.New("no valid samples")
		}
		return 0, lastErr
	}

	for old := minimum.Load(); old == 0 || int64(best) < old; old = minimum.Load() {
		if minimum.CompareAndSwap(old, int64(best)) {
			break
		}
	}

	return best, nil
}

func measured(a locate.Anchor, d time.Duration) locate.Ping {
	r := locate.Measure(a, float64(d)/float64(time.Millisecond))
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
		replies := make(chan reply)

		var wg sync.WaitGroup
		for range min(6, len(batch)) {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for a := range jobs {
					if ctx.Err() != nil {
						return
					}

					d, err := sample(ctx, clock, a.URL, opts.Timeout, &minimum)
					replies <- reply{measured(a, d), err}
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
			fresh = append(fresh, p)
			opts.log("  %s %.2f ms", p.Anchor.ID, p.RTT)
		}
		results = locate.Merge(results, fresh)
	}

	if len(seed) < 4 || opts.All {
		ask("Scouting", spread(remaining, 18))
	}

	if opts.All {
		ask("Remaining endpoints", remaining)
	} else {
		for _, n := range []int{24, 14} {
			if len(results) == 0 || len(remaining) == 0 || ctx.Err() != nil {
				break
			}

			est := e.Estimate(results)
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
	pool := refinePool(e.Estimate(results))
	opts.log("Refining (%d servers)", len(pool))
	for _, p := range pool {
		timeout := min(opts.Timeout, max(1500*time.Millisecond, time.Duration(p.RTT*6*float64(time.Millisecond))))
		for range 4 {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}

			d, err := clock(ctx, p.Anchor.URL, timeout)
			if err != nil {
				break
			}
			if r := measured(p.Anchor, d); r.RTT > 0 && r.RTT < p.RTT {
				p = r
			}
		}
	}

	return locate.Merge(results, pool), ctx.Err()
}
