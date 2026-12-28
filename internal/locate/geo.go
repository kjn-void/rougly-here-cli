package locate

import (
	"fmt"
	"math"
	"strings"
)

const (
	earth       = 6371.0
	degree      = math.Pi / 180
	kmPerDegree = earth * degree
	MaxDistance = math.Pi * earth
	FibreLimit  = 205.2 // km/ms, including the ellipsoid margin
	msPerKm     = 2.0 / 200
)

type Point struct {
	Lat float64 `json:"lat"`
	Lon float64 `json:"lon"`
}

// Coordinates formats latitude and longitude for human-readable output.
func (p Point) Coordinates() string {
	lat, lon := "N", "E"
	if p.Lat < 0 {
		lat = "S"
	}
	if p.Lon < 0 {
		lon = "W"
	}

	return fmt.Sprintf("%.4f° %s, %.4f° %s", math.Abs(p.Lat), lat, math.Abs(p.Lon), lon)
}

type City struct {
	Point
	Name    string `json:"name"`
	Country string `json:"country"`
}

func FindCity(name string) (City, bool) {
	for _, c := range Cities {
		if strings.EqualFold(c.Name, name) {
			return c, true
		}
	}

	return City{}, false
}

func nearest(p Point) (City, float64) {
	var city City
	km := math.Inf(1)

	for _, c := range Cities {
		if d := p.Distance(c.Point); d < km {
			city, km = c, d
		}
	}

	return city, km
}

func clamp(x, lo, hi float64) float64 { return min(hi, max(lo, x)) }

func square(x float64) float64 { return x * x }

func (p Point) Distance(q Point) float64 {
	s := square(math.Sin((q.Lat-p.Lat)*degree/2)) + math.Cos(p.Lat*degree)*math.Cos(q.Lat*degree)*square(math.Sin((q.Lon-p.Lon)*degree/2))
	return 2 * earth * math.Asin(math.Sqrt(clamp(s, 0, 1)))
}

type vector struct{ x, y, z float64 }

func (p Point) unit() vector {
	s, c := math.Sincos(p.Lat * degree)
	y, x := math.Sincos(p.Lon * degree)
	return vector{c * x, c * y, s}
}

func (v vector) point() Point {
	return Point{math.Asin(clamp(v.z, -1, 1)) / degree, math.Atan2(v.y, v.x) / degree}
}

func (v vector) dot(u vector) float64 { return v.x*u.x + v.y*u.y + v.z*u.z }

func arc(dot float64) float64 { return earth * math.Acos(clamp(dot, -1, 1)) }

func wrapLon(lon float64) float64 { return math.Mod(math.Mod(lon+180, 360)+360, 360) - 180 }

func wrap(lat, lon float64) Point {
	if lat > 90 {
		lat, lon = 180-lat, lon+180
	} else if lat < -90 {
		lat, lon = -180-lat, lon+180
	}

	return Point{lat, wrapLon(lon)}
}

func (p Point) lonScale() float64 { return max(.05, math.Cos(p.Lat*degree)) }
