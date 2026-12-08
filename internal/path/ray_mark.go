package path

// rayMark is the setup ray's touch of c [04 R-PATH-01 §5]: it sets the
// ray-visited bit and the direction byte in the session's per-cell table and
// reports the acceptable-terminal bit, which ends the ray.
//
// While the ray runs, the table holds only what setup wrote before it — the
// terminal bit and the no-direction byte on each in-bounds enumerated goal
// cell — and the ray's own earlier marks. No node exists yet, so every entry's
// node is the zero identity. A cell outside stamped, the smallest rectangle
// holding every stamped goal cell, therefore holds either the zero entry or an
// earlier mark of the ray, and its marked entry is the ray-visited bit and d
// whichever it held. Writing that entry without reading the slot first is the
// read-modify-write's result exactly; the read was what cost, because the
// ray's cells are scattered over a table sized to the whole map. A cell inside
// stamped is read as before.
func (s *Session) rayMark(c Cell, d uint8, stamped Rect, anyStamped bool) bool {
	sl := s.entries.slotOf(c)
	if !anyStamped || !InBounds(c, stamped) {
		s.entries.store(sl, c, entry{status: 8, dir: d})
		return false
	}
	e := s.entries.load(sl, c)
	goal := e.status&4 != 0
	e.status |= 8
	e.dir = d
	s.entries.store(sl, c, e)
	return goal
}
