package locate

import "math"

type raster struct {
	Step       float64
	Cols, Rows int
	Bits       []byte
}

func bit(bits []byte, i int) bool { return bits[i/8]&(1<<(i%8)) != 0 }

func (g raster) land(p Point) bool {
	r := min(g.Rows-1, max(0, int(math.Floor((p.Lat+90)/g.Step))))
	c := (int(math.Floor((p.Lon+180)/g.Step))%g.Cols + g.Cols) % g.Cols
	return bit(g.Bits, r*g.Cols+c)
}

// Sample the great-circle arc every 25 km. Short water gaps allow for
// coastline rasterization. Cable landings may sit one pixel offshore.
func (g raster) overland(a, b vector, checkEnds bool) bool {
	angle := math.Acos(clamp(a.dot(b), -1, 1))
	km := earth * angle
	if km > 7500 || (checkEnds && (!g.land(a.point()) || !g.land(b.point()))) {
		return false
	}
	if km == 0 {
		return true
	}

	n := max(2, int(math.Ceil(km/25)))
	sin := math.Sin(angle)
	run, water := 0, 0

	for i := 1; i < n; i++ {
		t := float64(i) / float64(n)
		v := a
		if sin >= 1e-9 {
			u, w := math.Sin((1-t)*angle)/sin, math.Sin(t*angle)/sin
			v = vector{a.x*u + b.x*w, a.y*u + b.y*w, a.z*u + b.z*w}
		}

		p := v.point()
		if p.Lat > 58 && p.Lat < 72 && (p.Lon < -164 || p.Lon > 176) {
			return false
		}
		if g.land(p) {
			run = 0
			continue
		}

		run++
		water++
		if float64(run)*km/float64(n) > 55 || water*10 > n-1 {
			return false
		}
	}

	return true
}

type networkFile struct {
	Grid, LandGrid          raster
	NodeLat, NodeLon        []float64
	NodeHub, HubNode, Edges []int
	HubAdj                  []byte
}

type edge struct {
	to    int
	km    float64
	cable bool
}

type network struct {
	coast, land raster
	nodes       []vector
	hubs        []int
	nodeHub     []int
	ashore      []int
	adj         [][]edge
	reachable   map[Point][]edge
}

func loadNetwork() *network {
	f := readData[networkFile]("network")
	n := &network{coast: f.Grid, land: f.LandGrid, hubs: f.HubNode, nodeHub: f.NodeHub,
		adj: make([][]edge, len(f.NodeLat)), reachable: make(map[Point][]edge)}

	for i, lat := range f.NodeLat {
		n.nodes = append(n.nodes, Point{lat, f.NodeLon[i]}.unit())
		if f.NodeHub[i] >= 0 {
			n.ashore = append(n.ashore, i)
		}
	}

	link := func(i, j int, km float64, cable bool) {
		n.adj[i] = append(n.adj[i], edge{j, km, cable})
		n.adj[j] = append(n.adj[j], edge{i, km, cable})
	}

	for e := f.Edges; len(e) > 0; e = e[5:] {
		link(e[0], e[1], float64(e[2]), true)
	}

	for idx, i := range n.ashore {
		for _, j := range n.ashore[idx+1:] {
			a, b := min(f.NodeHub[i], f.NodeHub[j]), max(f.NodeHub[i], f.NodeHub[j])
			// Hub adjacency is stored as the upper triangle, without its diagonal.
			if a == b || bit(f.HubAdj, a*len(n.hubs)-a*(a+1)/2+b-a-1) {
				link(i, j, arc(n.nodes[i].dot(n.nodes[j])), false)
			}
		}
	}

	return n
}

func (n *network) connections(p Point) []edge {
	if links, ok := n.reachable[p]; ok {
		return links
	}

	var links []edge
	if n.land.land(p) {
		v := p.unit()
		reach := make([]bool, len(n.hubs))
		for h, i := range n.hubs {
			reach[h] = n.land.overland(v, n.nodes[i], false)
		}

		for _, i := range n.ashore {
			if reach[n.nodeHub[i]] {
				links = append(links, edge{i, arc(v.dot(n.nodes[i])), false})
			}
		}
	}

	n.reachable[p] = links
	return links
}

type path struct {
	cost, km float64
	cable    bool
}

const landCost = 1.22

// Dijkstra minimizes travel cost, but calibration needs the unweighted
// path length and whether any leg ran over a submarine cable.
func (n *network) routes(origin Point) func(Point) (path, bool) {
	paths := make([]path, len(n.nodes))
	for i := range paths {
		paths[i].cost = math.Inf(1)
	}

	for _, e := range n.connections(origin) {
		paths[e.to] = path{e.km * landCost, e.km, false}
	}

	done := make([]bool, len(paths))
	for {
		u, best := -1, math.Inf(1)
		for i, p := range paths {
			if !done[i] && p.cost < best {
				u, best = i, p.cost
			}
		}
		if u < 0 {
			break
		}

		done[u] = true
		for _, e := range n.adj[u] {
			cost := e.km
			if !e.cable {
				cost *= landCost
			}

			if best+cost < paths[e.to].cost {
				paths[e.to] = path{best + cost, paths[u].km + e.km, paths[u].cable || e.cable}
			}
		}
	}

	o := origin.unit()
	return func(target Point) (path, bool) {
		t := target.unit()
		direct := arc(o.dot(t))
		best := path{cost: math.Inf(1)}
		if n.land.overland(o, t, true) {
			best = path{direct * landCost, direct, false}
		}

		for _, e := range n.connections(target) {
			p := paths[e.to]
			if cost := p.cost + e.km*landCost; cost < best.cost {
				best = path{cost, p.km + e.km, p.cable}
			}
		}

		if math.IsInf(best.cost, 1) || best.km > 1.95*direct {
			return path{}, false
		}

		best.km = max(direct, best.km)
		return best, true
	}
}
