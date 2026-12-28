package locate

import (
	"embed"
	"encoding/json"
	"math"
)

//go:embed data/*.json
var assets embed.FS

func readData[T any](name string) T {
	var data T
	b, err := assets.ReadFile("data/" + name + ".json")
	if err != nil {
		panic(err)
	}

	if err = json.Unmarshal(b, &data); err != nil {
		panic(err)
	}

	return data
}

var (
	Cities     = readData[[]City]("cities")
	Public     = readData[[]Anchor]("public")
	simAnchors = readData[[]Anchor]("sim")
)

type lights struct {
	W, H     int
	Encoding string
	Data     []byte
}

func loadLights() lights {
	grid := readData[lights]("people")

	if grid.Encoding == "rle0" {
		pixels := make([]byte, 0, grid.W*grid.H)
		for i := 0; i < len(grid.Data); i++ {
			if grid.Data[i] == 0 {
				i++
				pixels = append(pixels, make([]byte, int(grid.Data[i]))...)
			} else {
				pixels = append(pixels, grid.Data[i])
			}
		}
		grid.Data = pixels
	}

	if len(grid.Data) != grid.W*grid.H {
		panic("invalid people grid")
	}
	return grid
}

// Interpolate between pixel centers, including across the antimeridian.
func (g lights) brightness(p Point) float64 {
	x := (wrapLon(p.Lon)+180)/360*float64(g.W) - .5
	y := clamp((90-p.Lat)/180*float64(g.H)-.5, 0, float64(g.H-1))
	x0, y0 := int(math.Floor(x)), int(y)
	tx, ty := x-float64(x0), y-float64(y0)

	row := func(i int) float64 {
		a, b := (x0+g.W)%g.W, (x0+1+g.W)%g.W
		return float64(g.Data[i*g.W+a])*(1-tx) + float64(g.Data[i*g.W+b])*tx
	}

	return (row(y0)*(1-ty) + row(min(g.H-1, y0+1))*ty) / 255
}
