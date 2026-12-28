package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/url"
	"os"

	"roughly-here-cli/internal/locate"
)

// The browser's "Copy measurements" format, plus optional timing information
// so a CLI export can reproduce the live calibration offline.
type row struct {
	ID      string    `json:"id"`
	Lat     *float64  `json:"lat"`
	Lon     *float64  `json:"lon"`
	U       float64   `json:"u"`
	RTT     float64   `json:"rtt"`
	Samples []float64 `json:"samplesMs,omitempty"`
	Jitter  float64   `json:"jitterMs"`
	Noise   float64   `json:"noiseMs,omitempty"`
	Trips   float64   `json:"roundTrips,omitempty"`
}

type report struct {
	Latitude      float64         `json:"latitude"`
	Longitude     float64         `json:"longitude"`
	Country       string          `json:"country"`
	City          string          `json:"city"`
	MapsURL       string          `json:"mapsUrl,omitempty"`
	RadiusKm      float64         `json:"radiusKm"`
	NearestCityKm float64         `json:"nearestCityKm"`
	ReachKm       float64         `json:"reachKm"`
	Servers       int             `json:"servers"`
	Used          int             `json:"used"`
	OverheadMs    *float64        `json:"overheadMs,omitempty"`
	Inflation     float64         `json:"inflation,omitempty"`
	ErrorKm       *float64        `json:"errorKm,omitempty"`
	VPN           *locate.Verdict `json:"vpn,omitempty"`
	Warning       string          `json:"warning,omitempty"`
	Run           []row           `json:"run,omitempty"`
}

func newReport(est locate.Estimate, results []locate.Ping, truth *locate.Point, claim locate.City, debug bool) report {
	r := report{
		Latitude: est.Center.Lat, Longitude: est.Center.Lon, Country: est.NearestCity.Country, City: est.NearestCity.Name,
		RadiusKm: est.RadiusKm, NearestCityKm: est.NearestCityKm, ReachKm: min(locate.MaxDistance, est.RadiusKm+est.NearestCityKm),
		Servers: len(results), Used: len(est.Calibrated), Inflation: est.Inflation,
	}

	if est.Inflation > 0 {
		r.OverheadMs = &est.OverheadMs
	}

	switch {
	case est.FeasibleAreaKm2 == 0:
		r.Warning = "measurements have no common physical location"
	case r.Used < 4:
		r.Warning = "too few replies to calibrate the estimate"
	case est.OverheadMs >= 30:
		r.Warning = "high local delay, the estimate may locate a distant network exit"
	}

	if truth != nil {
		d := truth.Distance(est.Center)
		r.ErrorKm = &d
	}

	if claim.Name != "" {
		v := locate.CheckClaim(claim, est.Calibrated)
		r.VPN = &v
	}

	if debug {
		for _, p := range results {
			a := p.Anchor
			r.Run = append(r.Run, row{
				ID: a.ID, Lat: &a.Lat, Lon: &a.Lon, U: a.Uncertainty, Trips: a.RoundTrips,
				RTT: p.RTT, Samples: p.SamplesMs, Jitter: p.JitterMs, Noise: p.NoiseMs,
			})
		}
	}

	return r
}

func (r report) googleMapsURL() string {
	coords := fmt.Sprintf("%.5f,%.5f", r.Latitude, r.Longitude)
	return "https://www.google.com/maps/search/?api=1&query=" + url.QueryEscape(coords)
}

func (r report) write(out, stderr io.Writer, asJSON, debug bool) error {
	if debug {
		fmt.Fprintf(stderr, "%d of %d servers used, radius %.1f km, nearest city %.1f km away\n", r.Used, r.Servers, r.RadiusKm, r.NearestCityKm)
		if r.OverheadMs != nil {
			fmt.Fprintf(stderr, "Local delay %.2f ms, route inflation %.3f\n", *r.OverheadMs, r.Inflation)
		}
		if r.ErrorKm != nil {
			fmt.Fprintf(stderr, "Distance from reference %.1f km\n", *r.ErrorKm)
		}
	}

	if asJSON {
		encoder := json.NewEncoder(out)
		encoder.SetEscapeHTML(false) // Keep the Maps URL directly copyable.
		return encoder.Encode(r)
	}

	if r.Warning != "" {
		fmt.Fprintln(stderr, "warning:", r.Warning)
	}

	if v := r.VPN; v != nil {
		if v.RuledOut {
			fmt.Fprintf(stderr, "%s ruled out by %.1f km\n", v.Claim.Name, v.ExcessKm)
		} else {
			fmt.Fprintf(stderr, "%s is consistent with the physical limits\n", v.Claim.Name)
		}
	}

	if r.MapsURL != "" {
		_, err := fmt.Fprintln(out, r.MapsURL)
		return err
	}

	point := locate.Point{Lat: r.Latitude, Lon: r.Longitude}
	_, err := fmt.Fprintf(out, "%s, %s, %s\n", point.Coordinates(), r.Country, r.City)
	return err
}

func readRun(path string, in io.Reader) ([]locate.Ping, *locate.Point, error) {
	if path != "-" {
		f, err := os.Open(path)
		if err != nil {
			return nil, nil, err
		}
		defer f.Close()
		in = f
	}

	const maxBytes = 4 << 20
	data, err := io.ReadAll(io.LimitReader(in, maxBytes+1))
	if err != nil {
		return nil, nil, err
	}
	if len(data) > maxBytes {
		return nil, nil, errors.New("measurement file exceeds 4 MiB")
	}

	var obj struct {
		Run   []row         `json:"run"`
		Truth *locate.Point `json:"truth"`
	}

	if bytes.HasPrefix(bytes.TrimSpace(data), []byte("[")) {
		err = json.Unmarshal(data, &obj.Run)
	} else {
		err = json.Unmarshal(data, &obj)
	}
	if err != nil {
		return nil, nil, fmt.Errorf("reading measurements: %w", err)
	}

	if len(obj.Run) == 0 {
		return nil, nil, errors.New("no measurements (use a browser export or --json --debug output)")
	}
	if len(obj.Run) > 2048 {
		return nil, nil, errors.New("too many measurements (maximum 2048)")
	}
	if t := obj.Truth; t != nil && (math.Abs(t.Lat) > 90 || math.Abs(t.Lon) > 180) {
		return nil, nil, errors.New("invalid truth coordinates")
	}

	results := make([]locate.Ping, len(obj.Run))
	for i, x := range obj.Run {
		if x.ID == "" || x.Lat == nil || x.Lon == nil || math.Abs(*x.Lat) > 90 || math.Abs(*x.Lon) > 180 ||
			x.RTT <= 0 || x.RTT > 3600000 || x.U < 0 || x.U > locate.MaxDistance || x.Noise < 0 || x.Noise > 3600000 || x.Trips < 0 {
			return nil, nil, fmt.Errorf("invalid measurement at row %d", i+1)
		}

		a := locate.Anchor{ID: x.ID, Point: locate.Point{Lat: *x.Lat, Lon: *x.Lon}, Uncertainty: x.U, RoundTrips: x.Trips}
		if x.Samples == nil {
			// Older exports contain only the fastest reply.
			x.Samples = []float64{x.RTT}
		}
		for _, ms := range x.Samples {
			if ms <= 0 || ms > 3600000 {
				return nil, nil, fmt.Errorf("invalid timing sample at row %d", i+1)
			}
		}

		// Derive jitter from the samples even when the export includes it.
		results[i] = locate.Measure(a, x.Samples...)
		if results[i].RTT != x.RTT {
			return nil, nil, fmt.Errorf("rtt must equal the fastest sample at row %d", i+1)
		}
		results[i].NoiseMs = x.Noise
	}

	return locate.Merge(nil, results), obj.Truth, nil
}
