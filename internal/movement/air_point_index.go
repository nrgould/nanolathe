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
	// The centre grid holds each circle once, in the cell holding its centre,
	// for queries that sweep a region rather than read a point: cenStart[c]
	// to cenStart[c+1] in cen are cell c's circles in picture order, over
	// the centres' bounding rectangle. cenR is the largest radius in it;
	// cenOut lists the circles left out of it, which every query tests.
	cen, cenStart, cenFill []int32
	cenX0, cenZ0           int64
	cenW, cenH             int64
	cenR                   int64
	cenOut                 []int
	cenOK                  bool
	cand                   []int32 // sweep's result, reused
}

// airCentreSafe bounds the centre grid's domain: with centres, the query
// point and the swept length all within it, every product a sweep forms is
// far inside int64.
const airCentreSafe = int64(1 << 20)

func airCentreIn(v int64) bool { return v >= -airCentreSafe && v <= airCentreSafe }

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
	p.layCentres(ts)
	p.ready = true
}

// layCentres files every circle whose centre and radius lie in the centre
// domain under the cell holding its centre, in picture order; the rest go to
// cenOut. A rectangle too large for a grid leaves the grid off.
func (p *airPointIndex) layCentres(ts []airThreat) {
	p.cenOK, p.cenR = false, 0
	p.cenOut = p.cenOut[:0]
	in := func(t *airThreat) bool {
		return airCentreIn(t.x) && airCentreIn(t.z) && t.r >= 0 && t.r <= airCentreSafe
	}
	first := true
	var x0, x1, z0, z1 int64
	for i := range ts {
		t := &ts[i]
		if !in(t) {
			p.cenOut = append(p.cenOut, i)
			continue
		}
		cx, cz := t.x>>airPointCellShift, t.z>>airPointCellShift
		if first {
			x0, x1, z0, z1, first = cx, cx, cz, cz, false
		}
		x0, x1, z0, z1 = min(x0, cx), max(x1, cx), min(z0, cz), max(z1, cz)
		p.cenR = max(p.cenR, t.r)
	}
	if first {
		return
	}
	w, h := x1-x0+1, z1-z0+1
	if w*h > airPointGridCells {
		p.cenOut = p.cenOut[:0]
		return
	}
	cells := int(w * h)
	if cap(p.cenStart) < cells+1 {
		p.cenStart = make([]int32, cells+1)
		p.cenFill = make([]int32, cells)
	}
	p.cenStart, p.cenFill = p.cenStart[:cells+1], p.cenFill[:cells]
	clear(p.cenStart)
	p.cen = p.cen[:0]
	for i := range ts {
		if t := &ts[i]; in(t) {
			p.cenStart[((t.z>>airPointCellShift)-z0)*w+(t.x>>airPointCellShift)-x0+1]++
			p.cen = append(p.cen, 0)
		}
	}
	for c := 0; c < cells; c++ {
		p.cenStart[c+1] += p.cenStart[c]
	}
	copy(p.cenFill, p.cenStart[:cells])
	for i := range ts {
		if t := &ts[i]; in(t) {
			c := ((t.z>>airPointCellShift)-z0)*w + (t.x >> airPointCellShift) - x0
			p.cen[p.cenFill[c]] = int32(i)
			p.cenFill[c]++
		}
	}
	p.cenX0, p.cenZ0, p.cenW, p.cenH = x0, z0, w, h
	p.cenOK = true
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
	c, _ := p.coveredBy(x, z, ts)
	return c
}

// coveredBy is covered, and on the no-negative-rate path the circle that
// covers (x, z); -1 when there is none or the answer came from summing.
func (p *airPointIndex) coveredBy(x, z int64, ts []airThreat) (bool, int) {
	if p == nil || !p.ready || !p.nonNegative || !airPointSafeCoord(x) || !airPointSafeCoord(z) {
		return p.rate(x, z, ts) != 0, -1
	}
	for _, i := range p.local(x, z) {
		t := &ts[i]
		if dx, dz := t.x-x, t.z-z; t.w != 0 && dx*dx+dz*dz <= t.r*t.r {
			return true, i
		}
	}
	for _, i := range p.global {
		t := &ts[i]
		if dx, dz := t.x-x, t.z-z; t.w != 0 && dx*dx+dz*dz <= t.r*t.r {
			return true, i
		}
	}
	return false, -1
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
	// Successive steps mostly lie in the circle that covered the last one.
	// On the no-negative-rate path a point inside any circle with a rate is
	// covered, so that circle is asked first; the bucket is read only when it
	// no longer holds the point.
	last := -1
	for d := int64(0); d <= limit; d += 32 {
		x, z := airAlong(tx, tz, b, d)
		if last >= 0 && airPointSafeCoord(x) && airPointSafeCoord(z) {
			if t := &ts[last]; t.w != 0 && (t.x-x)*(t.x-x)+(t.z-z)*(t.z-z) <= t.r*t.r {
				continue
			}
		}
		c, i := p.coveredBy(x, z, ts)
		if !c {
			return d
		}
		last = i
	}
	return limit
}

// airRateAt is airPointRate through u's owner's index when threats is that
// owner's current picture.
func (s *System) airRateAt(u *units.Unit, x, z int64, threats []airThreat) int64 {
	return s.airIndexFor(u, threats).rate(x, z, threats)
}

// sweep lists the circles that may have their centre where, relative to
// (px, pz) and with A = c·v and B = c×v for a centre c, aLo < A < aHi and
// |B| < bm, within the rectangle x0..x1, z0..z1: every circle of a centre
// grid cell some point of which meets all of those, then cenOut. A and B are
// linear, so a cell's range of each is at its corners. The list is in cell
// order, not picture order, and is overwritten by the next sweep. Callers
// keep every product inside int64 by staying in the centre domain.
func (p *airPointIndex) sweep(px, pz, vx, vz, aLo, aHi, bm, x0, x1, z0, z1 int64) []int32 {
	out := p.cand[:0]
	cx0, cx1 := max(x0>>airPointCellShift, p.cenX0)-p.cenX0, min(x1>>airPointCellShift, p.cenX0+p.cenW-1)-p.cenX0
	cz0, cz1 := max(z0>>airPointCellShift, p.cenZ0)-p.cenZ0, min(z1>>airPointCellShift, p.cenZ0+p.cenH-1)-p.cenZ0
	const span = 1<<airPointCellShift - 1
	for cz := cz0; cz <= cz1; cz++ {
		za := (cz+p.cenZ0)<<airPointCellShift - pz
		zb := za + span
		zaA, zbA := za*vz, zb*vz
		zaB, zbB := -za*vx, -zb*vx
		zA0, zA1 := min(zaA, zbA), max(zaA, zbA)
		zB0, zB1 := min(zaB, zbB), max(zaB, zbB)
		row := cz * p.cenW
		for cx := cx0; cx <= cx1; cx++ {
			xa := (cx+p.cenX0)<<airPointCellShift - px
			xb := xa + span
			xaA, xbA := xa*vx, xb*vx
			if max(xaA, xbA)+zA1 <= aLo || min(xaA, xbA)+zA0 >= aHi {
				continue
			}
			xaB, xbB := xa*vz, xb*vz
			if max(xaB, xbB)+zB1 <= -bm || min(xaB, xbB)+zB0 >= bm {
				continue
			}
			c := row + cx
			out = append(out, p.cen[p.cenStart[c]:p.cenStart[c+1]]...)
		}
	}
	for _, i := range p.cenOut {
		out = append(out, int32(i))
	}
	p.cand = out
	return out
}

// airAvoidBounds bounds A and B for a circle of radius r that avoidScan's
// heading tests pass on a swept length dist: 0 < A < am and |B| < bm,
// because the tests read both divided by 8192 and truncated toward zero.
// Both grow with r.
func airAvoidBounds(dist, r int64) (am, bm int64) {
	return (dist + r + 1) * 8192, r * 8192
}

// avoidScan is the circle airAvoid goes round on heading (vx, vz) from
// (px, pz): of the circles ahead within dist plus their radius whose line the
// heading crosses and that hold neither the aircraft nor the destination
// (dx, dz), the one whose centre lies nearest ahead, the first in picture
// order among equals; -1 when there is none. With the centre grid it reads
// only the circles sweep cannot rule out with airAvoidBounds at the largest
// radius, cenR, visited out of picture order, so equal distances ahead go to
// the lower index as the picture-order scan's strict comparison does.
func (p *airPointIndex) avoidScan(px, pz, vx, vz, dist, dx, dz int64, ts []airThreat) int {
	n := len(ts)
	var cand []int32
	swept := p != nil && p.ready && p.cenOK && airCentreIn(px) && airCentreIn(pz) && dist >= 0 && dist <= airCentreSafe &&
		abs64(vx) <= 1<<14 && abs64(vz) <= 1<<14 && (vx != 0 || vz != 0)
	if swept {
		am, bm := airAvoidBounds(dist, p.cenR)
		// The centres meeting both bounds lie in this rectangle: c·|v|² is
		// A·v + B·(vz, -vx). One unit either side covers the truncated
		// division.
		nv := vx*vx + vz*vz
		x0 := px + (min(0, am*vx)-bm*abs64(vz))/nv - 1
		x1 := px + (max(0, am*vx)+bm*abs64(vz))/nv + 1
		z0 := pz + (min(0, am*vz)-bm*abs64(vx))/nv - 1
		z1 := pz + (max(0, am*vz)+bm*abs64(vx))/nv + 1
		cand = p.sweep(px, pz, vx, vz, 0, am, bm, x0, x1, z0, z1)
		n = len(cand)
	}
	hit, nearest := -1, int64(1)<<62
	for k := 0; k < n; k++ {
		i := k
		if swept {
			i = int(cand[k])
		}
		t := &ts[i]
		cx, cz := t.x-px, t.z-pz
		// The heading tests reject nearly every circle, so they run before
		// the two containment tests; all four only skip.
		proj := (cx*vx + cz*vz) / 8192
		if proj <= 0 || proj > dist+t.r {
			continue
		}
		if abs64((cx*vz-cz*vx)/8192) >= t.r {
			continue
		}
		if cx*cx+cz*cz <= t.r*t.r {
			continue
		}
		ex, ez := t.x-dx, t.z-dz
		if ex*ex+ez*ez <= t.r*t.r {
			continue
		}
		if proj < nearest || (proj == nearest && i < hit) {
			hit, nearest = i, proj
		}
	}
	return hit
}
