package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"roughly-here-cli/internal/locate"
)

func TestCLI(t *testing.T) {
	for _, tc := range []struct{ sim, want string }{
		{"Tokyo", "36.2141° N, 139.7500° E, Japan, Tokyo\n"},
		{"dallas", "32.7498° N, 97.2500° W, United States, Dallas\n"},
		{"Sydney", "33.7501° S, 151.2495° E, Australia, Sydney\n"},
		{"Paris", "50.2506° N, 3.2500° E, France, Lille\n"},
	} {
		var out, stderr bytes.Buffer
		err := run(context.Background(), []string{"--sim", tc.sim}, nil, &out, &stderr)
		if err != nil || out.String() != tc.want || stderr.Len() != 0 {
			t.Errorf("%s: got %q stderr %q err %v", tc.sim, out.String(), stderr.String(), err)
		}
	}
}

func TestMaps(t *testing.T) {
	const want = "https://www.google.com/maps/search/?api=1&query=32.74976%2C-97.25004"

	var out, stderr bytes.Buffer
	args := []string{"--sim", "Dallas", "--maps"}

	if err := run(context.Background(), args, nil, &out, &stderr); err != nil {
		t.Fatal(err)
	}
	if out.String() != want+"\n" || stderr.Len() != 0 {
		t.Fatalf("got %q stderr %q", out.String(), stderr.String())
	}

	out.Reset()
	if err := run(context.Background(), append(args, "--json"), nil, &out, &stderr); err != nil {
		t.Fatal(err)
	}

	var result struct {
		MapsURL string `json:"mapsUrl"`
	}
	if err := json.Unmarshal(out.Bytes(), &result); err != nil || result.MapsURL != want {
		t.Fatalf("got %q, err %v", out.String(), err)
	}
}

func TestReplay(t *testing.T) {
	var out, stderr bytes.Buffer
	err := run(context.Background(), []string{"--sim", "Dallas", "--vpn", "Amsterdam", "--debug", "--json", "--runs", "2"}, nil, &out, &stderr)
	if err != nil {
		t.Fatal(err)
	}

	var r report
	if err = json.Unmarshal(out.Bytes(), &r); err != nil {
		t.Fatal(err)
	}
	if len(r.Run) != 40 || r.VPN == nil || !r.VPN.RuledOut || r.ErrorKm == nil {
		t.Fatal("missing measurements, claim check or reference distance")
	}

	for _, row := range r.Run {
		if len(row.Samples) != 2 || row.Jitter <= 0 || row.RTT != min(row.Samples[0], row.Samples[1]) {
			t.Fatalf("missing pooled timings: %+v", row)
		}
	}

	var again bytes.Buffer
	err = run(context.Background(), []string{"--input", "-", "--json"}, &out, &again, &stderr)
	if err != nil {
		t.Fatal(err)
	}

	var replay report
	if err = json.Unmarshal(again.Bytes(), &replay); err != nil {
		t.Fatal(err)
	}
	if replay.Longitude != r.Longitude || replay.Latitude != r.Latitude || replay.RadiusKm != r.RadiusKm {
		t.Fatal("replay changed estimate")
	}
}

func TestBrowserExport(t *testing.T) {
	const rows = `[{"id":"a","lat":0,"lon":-5,"u":15,"rtt":20},{"id":"a","lat":0,"lon":-5,"u":15,"rtt":12}]`

	for _, s := range []string{rows, `{"truth":{"lat":1,"lon":-5},"run":` + rows + `}`} {
		got, truth, err := readRun("-", strings.NewReader(s))
		if err != nil || len(got) != 1 || got[0].RTT != 12 || got[0].Anchor.Uncertainty != 15 || (truth != nil) != (s != rows) {
			t.Fatalf("got %v %v %v", got, truth, err)
		}
	}
}

func TestReplayChecksSamples(t *testing.T) {
	const prefix = `[{"id":"a","lat":0,"lon":0,"rtt":10,"jitterMs":999,"samplesMs":`
	for _, samples := range []string{"[]", "[10,0]", "[10,3600001]", "[9,10]"} {
		if _, _, err := readRun("-", strings.NewReader(prefix+samples+"}]")); err == nil {
			t.Errorf("accepted invalid samples %s", samples)
		}
	}

	got, _, err := readRun("-", strings.NewReader(prefix+"[10,12,14]}]"))
	if err != nil || len(got) != 1 || got[0].JitterMs != 2 {
		t.Fatalf("expected recomputed jitter: %v, %v", got, err)
	}
}

func TestInvalidArgs(t *testing.T) {
	for _, args := range [][]string{{"--cities", "--maps"}, {"--sim", "Atlantis"}, {"--vpn", "Atlantis"}, {"--sim", "Tokyo", "--all"}, {"--input", "-"}, {"--runs", "0"}, {"--timeout", "-1s"}, {"--seed", "4"}, {"--input", "-", "--sim", "Tokyo"}} {
		var out, stderr bytes.Buffer
		if err := run(context.Background(), args, strings.NewReader(`[{"id":"x","rtt":2}]`), &out, &stderr); err == nil || out.Len() != 0 {
			t.Errorf("accepted %v", args)
		}
	}
}

func TestLiveCLI(t *testing.T) {
	// Drive the default command through the real HTTP transport, entirely on loopback.
	var requests atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()

	saved := locate.Public
	defer func() { locate.Public = saved }()
	tokyo, _ := locate.FindCity("Tokyo")
	locate.Public = []locate.Anchor{{ID: "test", URL: srv.URL, Point: tokyo.Point, Uncertainty: 20}}

	var out, stderr bytes.Buffer
	if err := run(context.Background(), nil, nil, &out, &stderr); err != nil {
		t.Fatal(err)
	}

	if !strings.HasSuffix(out.String(), ", Japan, Tokyo\n") || !strings.Contains(stderr.String(), "too few replies") || requests.Load() != 12 {
		t.Fatalf("got %q stderr %q requests %d", out.String(), stderr.String(), requests.Load())
	}
}

func TestWatchAndDebug(t *testing.T) {
	var out, diagnostics bytes.Buffer
	args := []string{"--sim", "Tokyo", "--watch", "--debug", "--json"}
	if err := run(context.Background(), args, nil, &out, &diagnostics); err != nil {
		t.Fatal(err)
	}

	var r report
	if err := json.Unmarshal(out.Bytes(), &r); err != nil || r.City != "Tokyo" || len(r.Run) != 40 {
		t.Fatalf("invalid result on stdout: %v", err)
	}

	for _, want := range []string{"Simulation  4 servers", "Simulation  40 servers  36.2141° N, 139.7500° E",
		"Physical overlap", "Fit 3", "Pass 5", "Most precise distance estimates", "Jitter (ms)",
		"Final estimate  36.2141° N, 139.7500° E"} {
		if !strings.Contains(diagnostics.String(), want) {
			t.Errorf("missing %q in diagnostics", want)
		}
	}

	var replay bytes.Buffer
	diagnostics.Reset()
	args = []string{"--input", "-", "--watch", "--maps"}
	if err := run(context.Background(), args, &out, &replay, &diagnostics); err != nil {
		t.Fatal(err)
	}

	if replay.String() != "https://www.google.com/maps/search/?api=1&query=36.21408%2C139.75003\n" {
		t.Fatalf("unexpected stdout %q", replay.String())
	}
	if !strings.Contains(diagnostics.String(), "Replay  4 servers") || strings.ContainsAny(diagnostics.String(), "\r\033") {
		t.Fatalf("expected plain-text progress on stderr: %q", diagnostics.String())
	}
}
