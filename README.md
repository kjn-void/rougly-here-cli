# Roughly Here CLI

Roughly Here CLI is a Go port of [Roughly Here](https://github.com/GBerghoff/roughly-here) by [GBerghoff](https://github.com/GBerghoff). It estimates your network location from HTTPS response times using the original project's algorithm and geographic data.

Go 1.22 or later builds a single executable with all data embedded. The CLI uses only the Go standard library.

```sh
go build -o roughly-here .
./roughly-here
```

Standard output contains **latitude, longitude, country, closest city** in that order. Text output shows four decimal places and compass directions. JSON and Google Maps links use signed decimal degrees. Try a reproducible offline run with Tokyo.

```console
$ ./roughly-here --sim Tokyo
36.2141° N, 139.7500° E, Japan, Tokyo
$ ./roughly-here --sim Tokyo --maps
https://www.google.com/maps/search/?api=1&query=36.21408%2C139.75003
```

[![Google Maps screenshot showing the simulated estimate north of Tokyo, Japan](images/google-maps-tokyo.png)](https://www.google.com/maps/search/?api=1&query=36.21408%2C139.75003)

*The red pin marks the estimate from `--sim Tokyo`, about 60 km north of Tokyo. Click the screenshot to open the pin in Google Maps.*

The coordinates describe the estimated network exit. The country belongs to the nearest of 795 catalogued cities and can differ from the actual country near borders. The number of decimal places is for formatting. Use `--json` to see the estimated uncertainty radius in kilometres.

## Usage

| Command | Effect |
| --- | --- |
| `./roughly-here --maps` | Print only a Google Maps URL for the estimate. Combine with `--json` to include `mapsUrl` in the result. |
| `./roughly-here --watch` | Update the location and uncertainty radius on stderr while measurements arrive. |
| `./roughly-here --debug` | Trace each probe round, timing recheck and search step on stderr. |
| `./roughly-here --json` | Return a JSON object with coordinates, city, country, uncertainty and server counts. |
| `./roughly-here --runs 2` | Pool each server's samples across runs. Live starts are at least 15 seconds apart. |
| `./roughly-here --timeout 3s` | Override the six-second timeout per request. |
| `./roughly-here --all` | Probe all 238 endpoints for diagnostics. |
| `./roughly-here --cities` | List supported city names. |
| `./roughly-here --sim "New York" --seed 7` | Simulate 40 servers offline. The default seed is 1. |
| `./roughly-here --sim Dallas --vpn Amsterdam` | Test whether the timings rule out Amsterdam. This does not detect a VPN. |

Warnings and claim checks go to stderr in text mode and into the result in JSON mode. No replies, invalid arguments and malformed inputs produce a nonzero exit status.

### Watch the estimate change

```sh
./roughly-here --watch
./roughly-here --watch --json > result.json
./roughly-here --sim Tokyo --debug
```

`--watch` starts estimating after four replies. It refreshes one line in a terminal and writes separate lines when redirected or combined with `--debug`. Only the final result goes to stdout. Early estimates can move considerably as nearby servers reply.

`--debug` shows the distance limit from each server, the estimate after each round, and the best timings before and after serial rechecks. The final trace shows excluded servers, the area that satisfies the retained limits, three calibration rounds when available, and five passes that refine the coordinates.

The distance table lists up to eight servers with the smallest modeled uncertainty. **RTT** is the fastest reply, **Samples** counts successful timings, and **Jitter** shows their sample standard deviation in milliseconds. **Limit** is the physical upper bound including server location uncertainty. **Model** is the estimated range from timing, **Spread** its standard deviation, and **To pin** the distance from the server to the final coordinates. All distances are in kilometres.

### Replay measurements offline

```sh
./roughly-here --json --debug > run.json
./roughly-here --input run.json
./roughly-here --input - --json < run.json
```

Replay also accepts the browser's **Copy measurements** export, either an array of rows or an object containing `run` and optional `truth` coordinates. Each row has `id`, `lat`, `lon`, `rtt` in milliseconds and optional `u` in kilometres. The reference location only affects the reported error.

CLI exports include each server's `samplesMs` in collection order and its `jitterMs`. Replay checks that `rtt` matches the fastest sample and recomputes jitter from the samples. For older exports, each row contributes its single `rtt`. Rows with the same server ID are pooled.

## How it works

A live run sends uncached HTTPS `HEAD` requests to 18 widely distributed endpoints and up to 38 more near the provisional estimate. It rechecks up to eight servers serially. Timing starts after connection setup and ends at the first response byte. Servers see the network source address. The CLI performs no IP lookup, reads no GPS data and saves no history.

The estimator intersects physical distance limits, fits local delay and route inflation, and rejects inconsistent endpoints. It accounts for submarine cable routes, overland links and night lights. A VPN, mobile carrier, satellite gateway or HTTPS proxy can move the network exit far from the device.

### Timing and uncertainty

The CLI discards the warm-up request and failed requests. It keeps every successful timing, including slower serial rechecks. The fastest round-trip time still sets the physical distance limit.

For each server, the estimator divides measured jitter by the number of round trips and adds it to the existing timing and server-location errors in quadrature. This gives a noisier server less influence when other factors are equal. A single sample contributes no measured jitter. The baseline noise still applies.

The reported radius describes a circle with the same area as the model's 68.27% likelihood contour. The contour can be elongated or offset from the displayed pin. Jitter measures variation in reply times. Even a very stable route can give a misleading distance, so the radius is only a rough guide.

## Tests and attribution

```sh
go test -race ./...
go vet ./...
```

Tests use loopback HTTP and TLS servers, synthetic timings and reference results from [Roughly Here](https://github.com/GBerghoff/roughly-here/tree/4d9569955a890a995d1049bbf704fd1d4c6cbc28). They make no public network requests.

Code is licensed under the [MIT License](LICENSE). The embedded cable graph includes © OpenStreetMap contributors under ODbL 1.0. See [data notices](NOTICE.txt) for attribution and other sources.
