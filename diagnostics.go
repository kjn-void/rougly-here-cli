package main

import (
	"fmt"
	"io"
	"os"
	"slices"
	"sort"

	"roughly-here-cli/internal/locate"
)

// Replace one line on a terminal. Keep ordinary lines in logs and when
// interleaving estimates with the detailed probe diagnostics.
func watchEstimates(out io.Writer, e *locate.Estimator, debug bool) (update func(string, []locate.Ping), finish func()) {
	prefix, suffix := "", "\n"
	if f, ok := out.(*os.File); ok && !debug && os.Getenv("TERM") != "dumb" {
		if info, err := f.Stat(); err == nil && info.Mode()&os.ModeCharDevice != 0 {
			prefix, suffix = "\r\033[2K", ""
		}
	}

	finish = func() {
		if prefix != "" {
			fmt.Fprint(out, prefix)
		}
	}

	update = func(stage string, results []locate.Ping) {
		// With fewer than four servers the model cannot fit delay and stretch.
		if len(results) < 4 {
			fmt.Fprintf(out, "%s%s  %d/4 servers for initial estimate%s", prefix, stage, len(results), suffix)
			return
		}

		est := e.Estimate(results)
		if est.FeasibleAreaKm2 == 0 {
			fmt.Fprintf(out, "%s%s  %d servers  no common location%s", prefix, stage, len(results), suffix)
			return
		}

		fmt.Fprintf(out, "%s%s  %d servers  %.5f, %.5f  %s, %s  radius %.1f km%s",
			prefix, stage, len(results), est.Center.Lat, est.Center.Lon,
			est.NearestCity.Name, est.NearestCity.Country, est.RadiusKm, suffix)
	}

	return update, finish
}

func showSearch(w io.Writer, est locate.Estimate, results []locate.Ping) {
	trace := est.Search
	fmt.Fprintln(w, "\nLocation search")

	if trace.ExclusionReason != "" {
		used := make(map[string]bool, len(est.Calibrated))
		for _, p := range est.Calibrated {
			used[p.Anchor.ID] = true
		}

		for _, p := range results {
			if !used[p.Anchor.ID] {
				fmt.Fprintf(w, "  Excluded %s (%.2f ms) — %s\n", p.Anchor.ID, p.RTT, trace.ExclusionReason)
			}
		}
	}

	fmt.Fprintf(w, "  %d of %d grid points within all retained distance limits\n", trace.FeasiblePoints, trace.GridPoints)
	switch {
	case est.FeasibleAreaKm2 == 0:
		fmt.Fprintln(w, "  No overlap found. Showing the location with the smallest total violation.")
	case trace.FeasiblePoints == 0:
		fmt.Fprintln(w, "  Found an overlap between grid points.")
	}
	fmt.Fprintf(w, "  Physical overlap %.1f km²\n", est.FeasibleAreaKm2)

	if est.Inflation > 0 {
		for i, step := range trace.Calibration {
			fmt.Fprintf(w, "  Fit %d    %10.5f, %10.5f  local delay %.2f ms  route inflation %.3f\n",
				i+1, step.Center.Lat, step.Center.Lon, step.DelayMs, step.Inflation)
		}
	} else {
		fmt.Fprintln(w, "  Calibration unavailable. Using the default distance model.")
	}

	prev := trace.Start
	fmt.Fprintf(w, "  Start    %10.5f, %10.5f\n", prev.Lat, prev.Lon)
	for i, p := range trace.Passes {
		fmt.Fprintf(w, "  Pass %d   %10.5f, %10.5f  moved %.2f km\n", i+1, p.Lat, p.Lon, prev.Distance(p))
		prev = p
	}

	showDistances(w, est)
	fmt.Fprintf(w, "\nFinal estimate  %.5f, %.5f  %s, %s\n", est.Center.Lat, est.Center.Lon, est.NearestCity.Name, est.NearestCity.Country)
}

func showDistances(w io.Writer, est locate.Estimate) {
	// Smaller radial uncertainty gives an observation more weight in the fit.
	ranked := slices.Clone(est.Calibrated)
	sort.SliceStable(ranked, func(i, j int) bool { return ranked[i].SigmaKm < ranked[j].SigmaKm })

	fmt.Fprintln(w, "\nMost precise distance estimates (km, smallest spread first)")
	fmt.Fprintf(w, "  %-26s %8s %7s %11s %9s %9s %9s %9s\n",
		"Server", "RTT (ms)", "Samples", "Jitter (ms)", "Limit", "Model", "Spread", "To pin")
	for _, p := range ranked[:min(8, len(ranked))] {
		fmt.Fprintf(w, "  %-26s %8.2f %7d %11.2f %9.1f %9.1f %9.1f %9.1f\n",
			p.Anchor.ID, p.RTT, len(p.SamplesMs), p.JitterMs, p.MaxKm, p.LikelyKm, p.SigmaKm, est.Center.Distance(p.Anchor.Point))
	}
}
