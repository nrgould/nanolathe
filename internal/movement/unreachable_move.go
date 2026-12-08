package movement

import (
	"slices"

	"github.com/nanolathe-gg/nanolathe/internal/orders"
	"github.com/nanolathe-gg/nanolathe/internal/path"
	"github.com/nanolathe-gg/nanolathe/internal/pool"
	"github.com/nanolathe-gg/nanolathe/internal/units"
)

// Nanolathe Modern policy: docs/DESIGN_MOVEMENT_PATH.md "Modern unreachable
// moves". Nothing here is a retail claim; Strict 3.1 and Community 3.9 answer
// (0, 0) from Rules.UnreachableMoves and never reach any of it.
//
// A route search that publishes nothing for a live order was rejected at
// setup (its ray found no cell nearer the goal than the start) or exhausted
// its open list. Both read the class layer, which walls stationary mobile
// units [04 R-PATH-01 §14], so neither says whether the goal is out of reach
// or merely behind a crowd. At the one site where an empty publication raises
// the cannot-get-there bit [04 R-PATH-01 §7], the movement system re-runs the
// same setup ray from the unit's committed cell over a static view of the
// same layer — terrain, features and buildings, the owner's mapping and
// learned knowledge, every mobile occupant transparent — and records a
// certificate only when that walk closes its boundary loop without reaching
// the goal and the unit already stands near the walk's frontier. Unexplored
// ground stays optimistic exactly as the search reads it, so fog never
// produces a certificate.
//
// The certificate belongs to the order record, not to one activation: the
// retail retry re-installs the goal under a new activation every 30–59 ticks
// [04 R-ORD-01 §4], and each later empty publication re-certifies while
// keeping the first certification tick. Once the dwell has passed, the
// follower re-probes from where the unit stands; if the goal is still sealed
// and the unit still at the frontier, the order completes through the
// ordinary arrival and release, exactly as crowded arrival does. Orders owns
// which records may finish this way (orders.UnreachableMoveArrival).

// unreachableCert is one unit's certificate. A nil order is no certificate.
type unreachableCert struct {
	// order is the move the certificate belongs to. Holding the pointer keeps
	// the identity unique for the certificate's lifetime.
	order *orders.Node
	// activation is the request activation whose empty publication last
	// certified the order; the follower completes only while it is live.
	activation uint64
	// since is the tick of the order's first certification, the start of the
	// dwell. Re-certification of the same order keeps it.
	since uint32
	// goal is the goal object the closing probe re-tests.
	goal path.Goal
}

// Modern tuning for unreachable moves (docs/DESIGN_MOVEMENT_PATH.md "Modern
// unreachable moves"). Six cells is the 96 world units of Modern crowded
// arrival; 90 ticks is its dwell. Neither is a retail constant.
const (
	modernUnreachableFrontierCells = 6
	modernUnreachableDwell         = 90
)

// UnreachableMoves certifies sealed goals and finishes eligible moves at
// their frontier after the dwell (docs/DESIGN_MOVEMENT_PATH.md "Modern
// unreachable moves").
func (*ModernRules) UnreachableMoves(*System) (int32, uint32) {
	return modernUnreachableFrontierCells, modernUnreachableDwell
}

// noteRouteUnavailable is asked once per empty publication that raised the
// cannot-get-there bit on u's live order n [04 R-PATH-01 §7]. Under Strict it
// returns after one zero answer. Orders' eligibility is asked before the
// probe, so an ineligible record pays nothing more.
func (s *System) noteRouteUnavailable(u *units.Unit, n *orders.Node, r path.Request) {
	frontier, _ := s.rules().UnreachableMoves(s)
	if frontier <= 0 || u == nil || n == nil {
		return
	}
	if !orders.UnreachableMoveArrival(u, n) {
		s.clearUnreachable(u.Handle)
		return
	}
	if !s.goalSealedFrom(u, r.Goal, frontier) {
		// A crowd or an open gap: the retail retry continues, and a later
		// certification starts a fresh dwell.
		s.clearUnreachable(u.Handle)
		return
	}
	since := s.tick
	if old := handleRow(s.unreachable, u.Handle); old.order == n {
		since = old.since
	}
	s.setUnreachable(u.Handle, unreachableCert{order: n, activation: r.Activation, since: since, goal: r.Goal})
}

// noteRouteFound voids a certificate when a route published for its order
// ends in the goal's zero band: the search has just shown the goal reachable
// (a reclaimed wreck, an opened gate). A route to the tolerance frontier ends
// outside the band and leaves the certificate standing.
func (s *System) noteRouteFound(h pool.Handle, n *orders.Node, goal path.Goal, points []path.Point) {
	if s.unreachableLive == 0 || goal == nil {
		return
	}
	if cert := handleRow(s.unreachable, h); cert.order == nil || cert.order != n {
		return
	}
	profile := s.ProfileFor(h)
	if end, ok := path.RouteEndCell(points, int32(profile.FootPrintX), int32(profile.FootPrintZ)); ok && goal.H(end) == 0 {
		s.clearUnreachable(h)
	}
}

// unreachableArrival is the follower's question, asked only while some
// certificate is live. True completes head through the ordinary arrival.
func (s *System) unreachableArrival(u *units.Unit, head *orders.Node, tick uint32) bool {
	if s.unreachableLive == 0 || u == nil || head == nil {
		return false
	}
	cert := handleRow(s.unreachable, u.Handle)
	if cert.order == nil {
		return false
	}
	if cert.order != head {
		s.clearUnreachable(u.Handle) // the order changed
		return false
	}
	frontier, dwell := s.rules().UnreachableMoves(s)
	if frontier <= 0 {
		s.clearUnreachable(u.Handle) // the session left Modern
		return false
	}
	// Between the retry's re-install and its search's publication the
	// certificate is waiting to be renewed or cleared; only the activation it
	// was made for may complete.
	binding := handleRow(s.activeOrders, u.Handle)
	if binding == nil || binding.order != head || binding.token != cert.activation {
		return false
	}
	if tick-cert.since < dwell {
		return false // the ordinary retry continues through the dwell
	}
	// Closing probe: the goal must still be sealed from where the unit now
	// stands, with the unit still at the frontier. A goal that reopened
	// during the dwell is reached by the ordinary retry instead.
	sealed := s.goalSealedFrom(u, cert.goal, frontier)
	s.clearUnreachable(u.Handle)
	return sealed && orders.UnreachableMoveArrival(u, head)
}

// goalSealedFrom probes the static view from u's committed cell and reports
// whether the goal is sealed with u within frontier cells, per axis, of the
// walk's frontier cell. A sealed unit farther away — held back by a crowd,
// or still walking — keeps the retail retry and may close in.
func (s *System) goalSealedFrom(u *units.Unit, goal path.Goal, frontier int32) bool {
	if s.Terrain == nil || goal == nil || (u.Def != nil && u.Def.CanFly) {
		return false
	}
	profile := s.ProfileFor(u.Handle)
	reg := s.ensureLayerRegistry()
	if reg == nil {
		return false
	}
	reg.BindMappingWordWithCheckpointBinding(s.checkpointMappingWordSource(u.Handle))
	layer := reg.For(s.classKeyFor(u.Handle), profile)
	if layer == nil {
		return false
	}
	footX, footZ := profile.FootPrintX, profile.FootPrintZ
	owner := u.Owner
	learned := s.rules().LearnedTerrain(s)
	start := s.pathStartCell(u)
	bounds := path.Rect{Max: path.Cell{X: s.Terrain.CellW - 1, Z: s.Terrain.CellH - 1}}
	probe, _ := s.sealedProbe(u.Handle, sealedKey{layer: layer, learned: learned, start: start, max: bounds.Max, footX: footX, footZ: footZ, owner: owner}, goal)
	if !probe.Sealed {
		return false
	}
	dx, dz := probe.Frontier.X-start.X, probe.Frontier.Z-start.Z
	return max(dx, -dx, dz, -dz) <= frontier
}

// sealedKey names what one goal-sealed probe was asked from: the layer and
// reading it probed, the cell it started on and the last cell of the map.
type sealedKey struct {
	layer        *ClassLayer
	learned      *LearnedTerrain
	start, max   path.Cell
	footX, footZ int16
	owner        uint8
}

// sealedAsk is one question a goal-sealed probe asked the static view, with
// the answer, and for a passable anchor the goal's heuristic there. The
// answer is kept as passable or not, which is all the probe's walk reads of
// it (path.ProbeGoalSealed).
type sealedAsk struct {
	h    int32
	x, z uint16
	open bool
}

// sealedTrace is a unit's last goal-sealed probe written down as the
// questions it asked and the answers it got: whether the goal was satisfied
// at the start, the goal's cells, and every anchor in the order the probe
// first asked about it.
type sealedTrace struct {
	key       sealedKey
	live      bool
	satisfied bool
	cells     []path.Cell
	asks      []sealedAsk
	probe     path.GoalSealedProbe
}

const (
	// sealedTraceAsks is the most anchors one trace holds; a longer probe
	// is not written down. sealedTraceBudget is the most all traces hold.
	// Both bound memory only: a probe with no trace is run in full.
	sealedTraceAsks   = 1 << 14
	sealedTraceBudget = 1 << 22
)

// sealedProbe is path.ProbeGoalSealed over the static view key names, for
// unit h. A unit that stands short of its goal is probed again every few
// ticks from the same cell toward the same goal, and almost always over the
// same map. The probe is a fixed procedure: what it asks next depends only on
// the answers it has had. So when the goal and the map give the last probe's
// answers to the last probe's questions, a new probe would ask those
// questions, get those answers and end as that one ended, and its result is
// returned without walking. The questions are asked of the map as it stands
// now, so nothing has to say when the map changed; any other answer runs the
// probe in full. The traces are derived, never saved, and never change a
// verdict. kept reports that the result came from the kept probe.
func (s *System) sealedProbe(h pool.Handle, key sealedKey, goal path.Goal) (probe path.GoalSealedProbe, kept bool) {
	s.sealedTraces = growHandleRow(s.sealedTraces, int(h))
	tr := &s.sealedTraces[h]
	if tr.live {
		if tr.key == key && s.sealedTraceHolds(tr, goal) {
			return tr.probe, true
		}
		s.sealedAsksLive -= len(tr.asks)
		tr.live = false
	}
	tr.asks = tr.asks[:0]
	// The anchors are kept as sixteen-bit pairs.
	record := key.max.X < 1<<16 && key.max.Z < 1<<16
	if record {
		tr.satisfied = goal.StartSatisfied(key.start)
		tr.cells = goal.Enumerate(tr.cells[:0])
	}
	layer := key.layer
	layer.beginProbe()
	probe, s.unreachableGoals = path.ProbeGoalSealed(key.start, goal, true, path.Rect{Max: key.max}, func(c path.Cell) uint8 {
		v, first := layer.staticPassableProbed(c.X, c.Z, key.footX, key.footZ, key.owner, key.learned)
		if first && record {
			if len(tr.asks) == sealedTraceAsks {
				record = false
				return v
			}
			a := sealedAsk{x: uint16(c.X), z: uint16(c.Z), open: v != LayerBlocked}
			if a.open {
				a.h = goal.H(c)
			}
			tr.asks = append(tr.asks, a)
		}
		return v
	}, s.unreachableGoals)
	if record && s.sealedAsksLive+len(tr.asks) <= sealedTraceBudget {
		tr.key, tr.probe, tr.live = key, probe, true
		s.sealedAsksLive += len(tr.asks)
	} else {
		tr.asks = nil
	}
	return probe, false
}

// sealedTraceHolds reports whether the goal and the static view now give
// tr's answers to tr's questions.
func (s *System) sealedTraceHolds(tr *sealedTrace, goal path.Goal) bool {
	k := &tr.key
	if goal.StartSatisfied(k.start) != tr.satisfied {
		return false
	}
	s.unreachableGoals = goal.Enumerate(s.unreachableGoals[:0])
	if !slices.Equal(s.unreachableGoals, tr.cells) {
		return false
	}
	// The walk asks about neighbouring anchors, whose footprints share cells,
	// and nothing is written while the answers are compared: one footprint
	// cell is read once for the whole comparison (cellMemo).
	var cells cellMemo
	for i := range tr.asks {
		a := &tr.asks[i]
		x, z := int32(a.x), int32(a.z)
		if k.layer.staticOpen(x, z, k.footX, k.footZ, k.owner, k.learned, &cells) != a.open {
			return false
		}
		if a.open && goal.H(path.Cell{X: x, Z: z}) != a.h {
			return false
		}
	}
	return true
}

// forgetSealedTrace drops h's trace, if any. It never grows the row.
func (s *System) forgetSealedTrace(h pool.Handle) {
	if s == nil || int(h) >= len(s.sealedTraces) {
		return
	}
	if tr := &s.sealedTraces[h]; tr.live {
		s.sealedAsksLive -= len(tr.asks)
	}
	s.sealedTraces[h] = sealedTrace{}
}

// setUnreachable writes one certificate row, keeping the live count the
// follower gates on. The row grows only here, so Strict never allocates it.
func (s *System) setUnreachable(h pool.Handle, c unreachableCert) {
	if handleRow(s.unreachable, h).order != nil {
		s.unreachableLive--
	}
	if c.order != nil {
		s.unreachableLive++
	}
	setHandleRow(&s.unreachable, h, c)
}

// clearUnreachable drops h's certificate, if any. It never grows the row.
func (s *System) clearUnreachable(h pool.Handle) {
	if s != nil && handleRow(s.unreachable, h).order != nil {
		s.setUnreachable(h, unreachableCert{})
	}
}

// staticPassable is the search's passability read with mobile occupants made
// transparent. Every anchor the layer admits keeps its answer, so the view is
// never stricter than the search's own read; unexplored ground stays the
// search's optimistic value 2 unless the owner learned it under Modern
// learned terrain. A blocked anchor on known ground is re-read inside the
// restamp bound from the terrain and feature chain and from building
// occupancy (an occupant with no mover) over its footprint
// [04 R-PATH-01 §2][04 R-PATH-01 §14][04 R-SLOPE-01 §3].
func (l *ClassLayer) staticPassable(x, z int32, footX, footZ int16, player uint8, learned *LearnedTerrain) uint8 {
	return l.staticPassableKeeping(x, z, footX, footZ, player, learned, nil, nil)
}

// staticPassableKeeping is staticPassable with the mobile occupants for which
// keep reports true still blocking; a nil keep makes every mobile occupant
// transparent. Modern jam release keeps hostile movers. own is the search's
// own reading of its requester's footprint, nil for the shared layer's
// (own_footprint.go).
func (l *ClassLayer) staticPassableKeeping(x, z int32, footX, footZ int16, player uint8, learned *LearnedTerrain, keep func(id int) bool, own *ownFootprint) uint8 {
	return l.staticRead(x, z, footX, footZ, player, learned, keep, own, false, nil)
}

// staticPassableWitnessed is staticPassable for the goal-sealed probe, which
// re-reads the same blocked anchors on every call. The answer is the same;
// the re-read tests first the footprint cell that blocked this anchor last
// time (ClassLayer.witness). It writes that hint, so only the simulation
// goroutine may call it: a parallel path batch's readers use the others.
func (l *ClassLayer) staticPassableWitnessed(x, z int32, footX, footZ int16, player uint8, learned *LearnedTerrain) uint8 {
	return l.staticRead(x, z, footX, footZ, player, learned, nil, nil, true, nil)
}

// beginProbe starts one goal-sealed probe over l: no answer of an earlier
// probe counts in it.
func (l *ClassLayer) beginProbe() {
	if l.probed == nil {
		l.probed = make([]uint32, int(l.W)*int(l.H))
	}
	if l.probedGen++; l.probedGen >= 1<<24 {
		clear(l.probed)
		l.probedGen = 1
	}
}

// staticPassableProbed is staticPassableWitnessed asked once per anchor in
// one probe. A probe is a pure read of the map: it writes no terrain,
// occupancy, mover, mapping or learned state, and nothing else runs while it
// does, so a repeated question has the answer the first one got. first
// reports that the anchor had not been asked about in this probe. The caller
// began the probe (beginProbe) and asks with one footprint, player and
// learned view throughout it.
func (l *ClassLayer) staticPassableProbed(x, z int32, footX, footZ int16, player uint8, learned *LearnedTerrain) (value uint8, first bool) {
	if x < 0 || z < 0 || x >= l.W || z >= l.H {
		return l.staticRead(x, z, footX, footZ, player, learned, nil, nil, true, nil), true
	}
	slot := &l.probed[z*l.W+x]
	if *slot>>8 == l.probedGen {
		return uint8(*slot), false
	}
	v := l.staticRead(x, z, footX, footZ, player, learned, nil, nil, true, nil)
	*slot = l.probedGen<<8 | uint32(v)
	return v, true
}

// staticRead is the one body of the static view's reads. witnessed selects
// the mover-transparent re-read that tests the remembered cell first; cells,
// when not nil, answers that re-read's footprint cells once each.
func (l *ClassLayer) staticRead(x, z int32, footX, footZ int16, player uint8, learned *LearnedTerrain, keep func(id int) bool, own *ownFootprint, witnessed bool, cells *cellMemo) uint8 {
	v := l.passableOwn(x, z, footX, footZ, player, own)
	if v == LayerUnmapped && learned != nil {
		if bx, bz := mappingTile(x, z, footX, footZ); learned.Known(bx, bz, player) {
			v = l.valueOwn(x, z, own)
		}
	}
	if v != LayerBlocked {
		return v
	}
	if x < 0 || z < 0 || x >= l.W || z >= l.H {
		return LayerBlocked
	}
	if bx, bz := mappingTile(x, z, footX, footZ); bx < 0 || bz < 0 || bx >= l.W>>1 || bz >= l.H>>1 {
		return LayerBlocked
	}
	fx, fz := l.footprintSize()
	if x+fx >= l.W || z+fz >= l.H {
		return LayerBlocked // the restamp's own edge bound
	}
	if witnessed && fx*fz < 256 {
		if l.witnessedBlocked(x, z, fx, fz, cells) {
			return LayerBlocked
		}
		return LayerSteep
	}
	for cz := z; cz < z+fz; cz++ {
		for cx := x; cx < x+fx; cx++ {
			if l.staticCellBlocked(cx, cz, keep) {
				return LayerBlocked
			}
		}
	}
	return LayerSteep
}

// staticOpen reports whether the witnessed static read of an anchor is not
// blocked, which is all a kept goal-sealed probe's comparison reads of it. It
// is staticRead's answer reached by the cheapest question first. An anchor
// the layer and the mapping grid both hold reads open whenever its stamped
// value is not blocked: unmapped ground reads the optimistic 2, and mapped or
// learned ground reads that value. So the stamped value is read before the
// mapping word, and the word, the learned grid and the footprint re-read are
// consulted only for an anchor stamped blocked. Every read is the one
// staticRead makes, of the same state; only their order differs.
func (l *ClassLayer) staticOpen(x, z int32, footX, footZ int16, player uint8, learned *LearnedTerrain, cells *cellMemo) bool {
	if x < 0 || z < 0 || x >= l.W || z >= l.H {
		return false
	}
	bx, bz := mappingTile(x, z, footX, footZ)
	if bx < 0 || bz < 0 || bx >= l.W>>1 || bz >= l.H>>1 {
		return false
	}
	if l.Value(x, z) != LayerBlocked {
		return true
	}
	if l.mapping != nil {
		if word, ok := l.mapping(bx, bz); ok && !airMappingBitSet(word, player) && !learned.Known(bx, bz, player) {
			return true // unmapped and unlearned: the search's optimistic 2
		}
	}
	fx, fz := l.footprintSize()
	if x+fx >= l.W || z+fz >= l.H {
		return false // the restamp's own edge bound
	}
	if fx*fz < 256 {
		return !l.witnessedBlocked(x, z, fx, fz, cells)
	}
	for cz := z; cz < z+fz; cz++ {
		for cx := x; cx < x+fx; cx++ {
			if l.staticCellBlocked(cx, cz, nil) {
				return false
			}
		}
	}
	return true
}

// staticCellBlocked is the re-read's test of one footprint cell: blocked
// ground, an occupant with no mover, or a mobile occupant keep names.
func (l *ClassLayer) staticCellBlocked(cx, cz int32, keep func(id int) bool) bool {
	if l.Profile.classifyCell(l.Terrain, cx, cz) == ClassBlocked {
		return true
	}
	if l.Grid != nil {
		if id, ok := l.Grid.OccupantAt(Cell{X: cx, Z: cz}); ok && (l.movers == nil || !l.movers.HasMover(pool.Handle(id)) || keep != nil && keep(id)) {
			return true
		}
	}
	return false
}

// witnessedBlocked is the mover-transparent re-read of one anchor inside the
// restamp bound, whose footprint has fewer than 256 cells. An anchor is
// blocked when any footprint cell is, so the cell that blocked it last time
// is tested first, as it stands now; when that cell no longer blocks, every
// cell is read as the plain re-read reads them. The remembered cell decides
// only which cell is read first, never the answer, so nothing has to keep it
// current.
func (l *ClassLayer) witnessedBlocked(x, z, fx, fz int32, cells *cellMemo) bool {
	if l.witness == nil {
		l.witness = make([]uint8, int(l.W)*int(l.H))
	}
	slot := &l.witness[z*l.W+x]
	if w := int32(*slot); w != 0 {
		if cells.blocked(l, x+(w-1)%fx, z+(w-1)/fx) {
			return true
		}
	}
	for dz := int32(0); dz < fz; dz++ {
		for dx := int32(0); dx < fx; dx++ {
			if cells.blocked(l, x+dx, z+dz) {
				*slot = uint8(dz*fx + dx + 1)
				return true
			}
		}
	}
	*slot = 0
	return false
}

// cellMemo holds the mover-transparent answers of staticCellBlocked for one
// stretch of reads during which nothing writes terrain, features, occupancy
// or movers, such as one comparison of a kept goal-sealed probe. A cell is
// read from the map the first time and answered from here after that, so
// the answers are the map's own. It is a sixteen by sixteen window addressed
// by the low bits of the cell, which neighbouring footprints never share
// between two cells; a cell that lands on another's slot is read again and
// replaces it. A nil memo reads the map every time. The zero value is empty.
type cellMemo struct {
	key    [256]uint32 // cell index plus one
	blocks [256]bool
}

func (m *cellMemo) blocked(l *ClassLayer, cx, cz int32) bool {
	if m == nil || cx < 0 || cz < 0 || cx >= l.W || cz >= l.H {
		return l.staticCellBlocked(cx, cz, nil)
	}
	slot := (cx & 15) | (cz&15)<<4
	key := uint32(cz*l.W+cx) + 1
	if m.key[slot] == key {
		return m.blocks[slot]
	}
	b := l.staticCellBlocked(cx, cz, nil)
	m.key[slot], m.blocks[slot] = key, b
	return b
}
