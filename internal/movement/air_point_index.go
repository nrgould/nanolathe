package movement

import "github.com/nanolathe-gg/nanolathe/internal/units"

const (
	airPointCellShift  = 8 // 256 world units; a lookup choice, not a policy radius
	airPointMaxCells   = 64
	airPointMinThreats = 32
	airPointGridCells  = 1 << 14 // most cells a lookup grid may hold
	// With both points in this domain, the sum of squared deltas is at most
	// 2^59. Outside it we retain the original predicate's int64 arithmetic.
	airPointSafe = int64(1 << 28)
)

type airPointCell struct{ x, z int64 }
type airPointBucket struct{ start, end int }

// airPointIndex is derived from one owner's remembered threat picture. It
// conservatively indexes circle bounds, never live unit positions. Maps are
// queried, not iterated; each bucket and the overflow list retain picture order.
// A single entry arena bounds retained storage by the largest indexed picture,
// rather than retaining a separate high-water capacity for every bucket.
type airPointIndex struct {
	cells   map[airPointCell]int
	buckets []airPointBucket
	entries []int
	global  []int
	ready   bool
	// grid is cells laid out over their bounding rectangle, bucket number
	// plus one, zero where no circle reaches; nil when that rectangle holds
	// more than airPointGridCells. keys lists the cells in bucket order.
	grid, gridStore []int32
	gridX0, gridZ0  int64
	gridW, gridH    int64
	keys            []airPointCell
	// nonNegative reports that no threat's rate is below zero, so a point's
	// summed rate is zero exactly when no covering circle has a rate.
	nonNegative bool
}

func airPointSafeCoord(v int64) bool { return v >= -airPointSafe && v <= airPointSafe }

// bounds rejects exceptional arithmetic and circles whose indexing cost would
// exceed the per-threat bound. Rejected threats are always tested globally.
func airPointBounds(t *airThreat) (x0, x1, z0, z1 int64, ok bool) {
	if !airPointSafeCoord(t.x) || !airPointSafeCoord(t.z) || t.r < 0 || t.r > airPointSafe {
		return
	}
	x0, x1 = (t.x-t.r)>>airPointCellShift, (t.x+t.r)>>airPointCellShift
	z0, z1 = (t.z-t.r)>>airPointCellShift, (t.z+t.r)>>airPointCellShift
	ok = (x1-x0+1)*(z1-z0+1) <= airPointMaxCells
	return
}

func (p *airPointIndex) rebuild(ts []airThreat) {
	clear(p.cells)
	p.buckets = p.buckets[:0]
	p.global = p.global[:0]
	p.entries = p.entries[:0]
	p.keys = p.keys[:0]
	p.grid = nil
	p.ready = false
	// A short linear scan avoids hash lookup and construction overhead for
	// sparse pictures. This changes no query result or planner cadence.
	if len(ts) < airPointMinThreats {
		return
	}
	if p.cells == nil {
		p.cells = make(map[airPointCell]int)
	}
	for i := range ts {
		x0, x1, z0, z1, ok := airPointBounds(&ts[i])
		if !ok {
			p.global = append(p.global, i)
			continue
		}
		for z := z0; z <= z1; z++ {
			for x := x0; x <= x1; x++ {
				key := airPointCell{x, z}
				b, exists := p.cells[key]
				if !exists {
					b = len(p.buckets)
					p.cells[key] = b
					p.buckets = append(p.buckets, airPointBucket{})
					p.keys = append(p.keys, key)
				}
				p.buckets[b].end++
			}
		}
	}
	if len(p.global) == len(ts) {
		return
	}
	total := 0
	for i := range p.buckets {
		n := p.buckets[i].end
		p.buckets[i] = airPointBucket{start: total, end: total}
		total += n
	}
	if cap(p.entries) < total {
		p.entries = make([]int, total)
	} else {
		p.entries = p.entries[:total]
	}
	// Fill buckets in source order, independently of map hashing and capacity.
	for i := range ts {
		x0, x1, z0, z1, ok := airPointBounds(&ts[i])
		if !ok {
			continue
		}
		for z := z0; z <= z1; z++ {
			for x := x0; x <= x1; x++ {
				b := &p.buckets[p.cells[airPointCell{x, z}]]
				p.entries[b.end] = i
				b.end++
			}
		}
	}
	p.nonNegative = true
	for i := range ts {
		if ts[i].w < 0 {
			p.nonNegative = false
			break
		}
	}
	p.layGrid()
	p.ready = true
}

// layGrid lays the occupied cells out over their bounding rectangle, so a
// lookup indexes a slice instead of hashing a cell.
func (p *airPointIndex) layGrid() {
	if len(p.keys) == 0 {
		return
	}
	x0, x1, z0, z1 := p.keys[0].x, p.keys[0].x, p.keys[0].z, p.keys[0].z
	for _, k := range p.keys[1:] {
		x0, x1, z0, z1 = min(x0, k.x), max(x1, k.x), min(z0, k.z), max(z1, k.z)
	}
	w, h := x1-x0+1, z1-z0+1
	if w > airPointGridCells || h > airPointGridCells || w*h > airPointGridCells {
		return
	}
	if int64(cap(p.gridStore)) < w*h {
		p.gridStore = make([]int32, w*h)
	}
	p.grid = p.gridStore[:w*h]
	clear(p.grid)
	p.gridX0, p.gridZ0, p.gridW, p.gridH = x0, z0, w, h
	for b, k := range p.keys {
		p.grid[(k.z-z0)*w+(k.x-x0)] = int32(b + 1)
	}
}

// local is the bucket of the cell holding (x, z), in picture order.
func (p *airPointIndex) local(x, z int64) []int {
	cx, cz := x>>airPointCellShift, z>>airPointCellShift
	b := -1
	if p.grid != nil {
		gx, gz := cx-p.gridX0, cz-p.gridZ0
		if gx >= 0 && gz >= 0 && gx < p.gridW && gz < p.gridH {
			b = int(p.grid[gz*p.gridW+gx]) - 1
		}
	} else if v, ok := p.cells[airPointCell{cx, cz}]; ok {
		b = v
	}
	if b < 0 {
		return nil
	}
	v := p.buckets[b]
	return p.entries[v.start:v.end]
}

// covered reports whether rate(x, z, ts) is not zero. With no rate below
// zero that is whether any covering circle has a rate, so the scan stops at
// the first one.
func (p *airPointIndex) covered(x, z int64, ts []airThreat) bool {
	if p == nil || !p.ready || !p.nonNegative || !airPointSafeCoord(x) || !airPointSafeCoord(z) {
		return p.rate(x, z, ts) != 0
	}
	for _, i := range p.local(x, z) {
		t := &ts[i]
		if dx, dz := t.x-x, t.z-z; t.w != 0 && dx*dx+dz*dz <= t.r*t.r {
			return true
		}
	}
	for _, i := range p.global {
		t := &ts[i]
		if dx, dz := t.x-x, t.z-z; t.w != 0 && dx*dx+dz*dz <= t.r*t.r {
			return true
		}
	}
	return false
}

func (p *airPointIndex) rate(x, z int64, ts []airThreat) int64 {
	if p == nil || !p.ready || !airPointSafeCoord(x) || !airPointSafeCoord(z) {
		return airPointRate(x, z, ts)
	}
	local := p.local(x, z)
	if len(local)+len(p.global) == len(ts) {
		return airPointRate(x, z, ts)
	}
	var sum int64
	for a, b := 0, 0; a < len(local) || b < len(p.global); {
		var i int
		if b == len(p.global) || (a < len(local) && local[a] < p.global[b]) {
			i = local[a]
			a++
		} else {
			i = p.global[b]
			b++
		}
		t := &ts[i]
		dx, dz := t.x-x, t.z-z
		if dx*dx+dz*dz <= t.r*t.r {
			sum += t.w
		}
	}
	return sum
}

func (s *System) airIndexFor(u *units.Unit, ts []airThreat) *airPointIndex {
	if u == nil || int(u.Owner) >= len(s.airThreats) {
		return nil
	}
	p := &s.airThreats[u.Owner]
	if !p.pointIndex.ready || len(ts) != len(p.list) || (len(ts) > 0 && &ts[0] != &p.list[0]) {
		return nil
	}
	return &p.pointIndex
}

func airCoverExitIndexed(tx, tz int64, b uint16, ts []airThreat, limit int64, p *airPointIndex) int64 {
	if p == nil || !p.ready {
		return airCoverExit(tx, tz, b, ts, limit)
	}
	for d := int64(0); d <= limit; d += 32 {
		x, z := airAlong(tx, tz, b, d)
		if !p.covered(x, z, ts) {
			return d
		}
	}
	return limit
}

// airRateAt is airPointRate through u's owner's index when threats is that
// owner's current picture.
func (s *System) airRateAt(u *units.Unit, x, z int64, threats []airThreat) int64 {
	return s.airIndexFor(u, threats).rate(x, z, threats)
}
