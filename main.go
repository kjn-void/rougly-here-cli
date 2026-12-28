package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"time"

	"roughly-here-cli/internal/locate"
	"roughly-here-cli/internal/probe"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	if err := run(ctx, os.Args[1:], os.Stdin, os.Stdout, os.Stderr); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return
		}
		if errors.Is(err, context.Canceled) {
			os.Exit(130)
		}

		fmt.Fprintln(os.Stderr, "roughly-here:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, in io.Reader, out, stderr io.Writer) error {
	flags := flag.NewFlagSet("roughly-here", flag.ContinueOnError)
	flags.SetOutput(stderr)

	sim := flags.String("sim", "", "simulate measurements offline from a named city")
	seed := flags.Uint("seed", 1, "simulation seed (32-bit)")
	vpn := flags.String("vpn", "", "check a claimed city against the measured distance limits")
	input := flags.String("input", "", "replay measurement JSON from a file or - for stdin")

	runs := flags.Int("runs", 1, "accumulate the fastest measurement per server across runs")
	all := flags.Bool("all", false, "measure all public endpoints instead of using the staged plan")
	timeout := flags.Duration("timeout", 6*time.Second, "timeout per live HTTP request")

	watch := flags.Bool("watch", false, "show the evolving location estimate on stderr")
	debug := flags.Bool("debug", false, "trace probes and location search on stderr and include measurements in JSON")
	asJSON := flags.Bool("json", false, "write a JSON result")
	maps := flags.Bool("maps", false, "print the Google Maps URL or include it in JSON")
	cities := flags.Bool("cities", false, "list supported cities and exit")

	flags.Usage = func() {
		fmt.Fprintln(stderr, "Usage: roughly-here [flags]")
		fmt.Fprintln(stderr, "Estimate network location using HTTPS timings. Output is latitude, longitude, country, closest city.")
		flags.PrintDefaults()
	}

	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return fmt.Errorf("unexpected argument %q (see --help)", flags.Arg(0))
	}

	if *cities && *watch {
		return errors.New("--watch requires a location estimate and cannot be used with --cities")
	}
	if *cities && *maps {
		return errors.New("--maps requires a location estimate and cannot be used with --cities")
	}
	if *cities {
		if *asJSON {
			return json.NewEncoder(out).Encode(locate.Cities)
		}

		for _, c := range locate.Cities {
			if _, err := fmt.Fprintf(out, "%s, %s\n", c.Name, c.Country); err != nil {
				return err
			}
		}
		return nil
	}

	set := map[string]bool{}
	flags.Visit(func(f *flag.Flag) { set[f.Name] = true })

	if set["sim"] && *sim == "" {
		*sim = "Dallas"
	}

	if set["input"] && *input == "" {
		return errors.New("missing --input filename")
	}
	if *input != "" && (*sim != "" || *runs != 1) {
		return errors.New("--input cannot be combined with --sim or multiple runs")
	}
	if (*input != "" || *sim != "") && (*all || set["timeout"]) {
		return errors.New("--all and --timeout require live mode")
	}

	if *runs < 1 || *timeout <= 0 {
		return errors.New("--runs and --timeout must be positive")
	}
	if set["seed"] && *sim == "" || uint64(*seed) > 1<<32-1 {
		return errors.New("--seed requires --sim and a 32-bit unsigned integer")
	}

	var origin, claim locate.City
	var ok bool
	if *sim != "" {
		if origin, ok = locate.FindCity(*sim); !ok {
			return fmt.Errorf("unknown simulation city %q (see --cities)", *sim)
		}
	}

	if set["vpn"] {
		if claim, ok = locate.FindCity(*vpn); !ok {
			return fmt.Errorf("unknown VPN city %q (see --cities)", *vpn)
		}
	}

	e := locate.New()
	opts := probe.Options{All: *all, Timeout: *timeout}
	if *debug {
		opts.Debug = stderr
	}

	var finishWatch func()
	if *watch {
		opts.OnUpdate, finishWatch = watchEstimates(stderr, e, *debug)
	}

	results, truth, err := collect(ctx, e, opts, in, *input, origin, *runs, uint32(*seed))
	if finishWatch != nil {
		finishWatch()
	}
	if err != nil {
		return err
	}

	est := e.Estimate(results)
	if *debug {
		showSearch(stderr, est, results)
	}

	report := newReport(est, results, truth, claim, *debug)
	if *maps {
		report.MapsURL = report.googleMapsURL()
	}

	return report.write(out, stderr, *asJSON, *debug)
}

func collect(ctx context.Context, e *locate.Estimator, opts probe.Options, in io.Reader, input string, origin locate.City, runs int, seed uint32) ([]locate.Ping, *locate.Point, error) {
	if input != "" {
		results, truth, err := readRun(input, in)
		if err != nil {
			return nil, nil, err
		}

		if err := watchBatch(ctx, opts, "Replay", nil, results); err != nil {
			return nil, nil, err
		}
		return results, truth, nil
	}

	var results []locate.Ping
	var lastStart time.Time

	for i := range runs {
		if ctx.Err() != nil {
			return nil, nil, ctx.Err()
		}

		if origin.Name != "" {
			batch := locate.Simulate(origin.Point, seed+uint32(i))
			if err := watchBatch(ctx, opts, "Simulation", results, batch); err != nil {
				return nil, nil, err
			}

			results = locate.Merge(results, batch)
			continue
		}

		// Match the browser's minimum interval between live run starts.
		if i > 0 {
			select {
			case <-ctx.Done():
				return nil, nil, ctx.Err()
			case <-time.After(time.Until(lastStart.Add(15 * time.Second))):
			}
		}

		lastStart = time.Now()
		var err error
		results, err = probe.Run(ctx, e, opts, results)
		if err != nil {
			return nil, nil, err
		}
	}

	if origin.Name != "" {
		return results, &origin.Point, nil
	}
	return results, nil, nil
}

// Offline measurements arrive together. Replay prefixes in their original
// order and cap the number of intermediate solves for large imports.
func watchBatch(ctx context.Context, opts probe.Options, stage string, seed, batch []locate.Ping) error {
	if opts.OnUpdate == nil || len(batch) == 0 {
		return nil
	}

	const maxUpdates = 64
	stride := (len(batch) + maxUpdates - 1) / maxUpdates
	for n := min(4, len(batch)); ; n = min(n+stride, len(batch)) {
		if ctx.Err() != nil {
			return ctx.Err()
		}

		opts.OnUpdate(stage, locate.Merge(seed, batch[:n]))
		if n == len(batch) {
			return nil
		}
	}
}
