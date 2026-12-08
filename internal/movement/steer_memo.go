package movement

// steerMemo keeps, for one steering decision (System.steerRound), what each
// cell near the unit answered to the commit validator's two cell tests
// [04 R-COLL-01 §2]: whether the ground holds the footprint there, and who
// occupies it. One decision probes the wanted heading, up to a quarter turn
// either side of it and the present heading, all from the same position, and
// their footprints cover many of the same cells; each is read once.
//
// It is exact because nothing a decision calls writes terrain, features or
// occupancy: between its first probe and its last, steerRound writes only
// the unit's own traffic row and the laboratory counters, and reads
// collision rows, routes, units and the alliance query (friendlyMover,
// sameWayMover, makingWay, sideAwayFrom, routeEndClear). The unit, and so
// the identity the occupant test ignores and the footprint, is the same for
// every probe. The memo lives on the decision's stack and is gone when it
// returns, so it is never carried from one decision to the next and is never
// saved. It is this build's storage, not a retail claim;
// TestSteerMemoMatchesUnmemoizedRound locks it.
type steerMemo struct {
	// x0, z0 is the window's first cell and w, h its size; w is 0 when the
	// footprint is too large for the window, and every cell is then read
	// each time it is asked.
	x0, z0, w, h int32
	cell         [steerMemoCells]uint8
}

const (
	// steerMemoReach is how far past the footprint at the unit's own anchor
	// the window reaches: a probe moves the footprint at most steerLook
	// cells, and the quantized anchor one more. A footprint reaching outside
	// is still answered, only read each time it is asked.
	steerMemoReach = steerLook + 1
	steerMemoCells = 256
)

// What a cell answered. memoUnread is the zero value, so a
// fresh memo has read nothing.
const (
	memoUnread uint8 = iota
	memoStatic
	memoClear
	memoOccupied
)

// open centres the window on the footprint at the unit's position.
func (m *steerMemo) open(coll *CollisionState) {
	bx, bz := coll.HalfBias()
	a := QuantizedAnchor(coll.X, coll.Z, bx, bz)
	fw, fh := int32(max(coll.FootPrintX, 1)), int32(max(coll.FootPrintZ, 1))
	w, h := fw+2*steerMemoReach, fh+2*steerMemoReach
	if w*h > steerMemoCells {
		m.w = 0
		return
	}
	m.x0, m.z0, m.w, m.h = a.X-steerMemoReach, a.Z-steerMemoReach, w, h
}

// footprintHeldMemo is footprintHeldPast's scan with each cell read through
// m: the same row-major order, the same cells skipped, static test before
// occupant test. A cell held by an occupant is asked the grid again for the
// occupant's identity; a probe stops there, so that is once a probe at most.
func (s *System) footprintHeldMemo(m *steerMemo, self int, profile Profile, anchor Cell, fx, fz int16, stood Cell, haveStood bool) (occ int, static, held bool) {
	if !commitRectInBounds(s.Terrain, anchor, fx, fz) {
		return -1, true, true
	}
	w, h := int32(max(fx, 1)), int32(max(fz, 1))
	inside := m.w > 0 && uint32(anchor.X-m.x0) <= uint32(m.w-w) && uint32(anchor.Z-m.z0) <= uint32(m.h-h)
	for dz := int32(0); dz < h; dz++ {
		row := int((anchor.Z+dz-m.z0)*m.w + anchor.X - m.x0)
		for dx := int32(0); dx < w; dx++ {
			c := Cell{X: anchor.X + dx, Z: anchor.Z + dz}
			if haveStood && c.X >= stood.X && c.X < stood.X+w && c.Z >= stood.Z && c.Z < stood.Z+h {
				continue
			}
			i := -1
			if inside {
				i = row + int(dx)
				switch m.cell[i] {
				case memoClear:
					continue
				case memoStatic:
					return -1, true, true
				case memoOccupied:
					id, _ := s.Grid.OccupantAt(c)
					return id, false, true
				}
			}
			if occ, static, held := s.readCell(m, i, self, profile, c); held {
				return occ, static, held
			}
		}
	}
	return -1, false, false
}

// readCell is one cell of footprintHeld's scan, read from the terrain and
// the grid and kept in m at i when i is not negative.
func (s *System) readCell(m *steerMemo, i int, self int, profile Profile, c Cell) (occ int, static, held bool) {
	if s.Terrain != nil && !profile.IsPassableCommitCell(s.Terrain, c.X, c.Z) {
		if i >= 0 {
			m.cell[i] = memoStatic
		}
		return -1, true, true
	}
	if s.Grid != nil {
		if id, ok := s.Grid.OccupantAt(c); ok && id != self {
			if i >= 0 {
				m.cell[i] = memoOccupied
			}
			return id, false, true
		}
	}
	if i >= 0 {
		m.cell[i] = memoClear
	}
	return -1, false, false
}
