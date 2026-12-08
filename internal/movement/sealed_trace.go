package movement

import (
	"slices"

	"github.com/nanolathe-gg/nanolathe/internal/path"
)

// sealedAsk is one question a goal-sealed probe asked the static view, with
// the answer, and for a passable anchor the goal's heuristic there. The
// answer is kept as passable or not, which is all the probe's walk reads of
// it (path.ProbeGoalSealed). word and shift locate the anchor's stamped value
// in the layer's packed cells, worked out once when the trace is written.
// clear marks an open anchor inside the restamp bound whose footprint cells
// are all in the trace's clear list.
type sealedAsk struct {
	word  uint32
	h     int32
	x, z  uint16
	shift uint8
	open  bool
	clear bool
}

// sealedTrace is a unit's last goal-sealed probe written down as the
// questions it asked and the answers it got: whether the goal was satisfied
// at the start, the goal's cells, and every anchor on the layer in the order
// the probe first asked about it. An anchor off the layer or off the mapping
// grid reads blocked whatever the map holds, and is left out.
//
// tiles and blocks hold, once each, what the blocked anchors' answers rest
// on besides their stamped values: the mapping tiles they read, and for each
// one inside the restamp bound a footprint cell that blocked it. clear holds
// the footprint cells of the open anchors that were stamped blocked, under
// movers the static view sees through, with no cell blocking. Each is a cell
// packed as z<<16 | x, sorted.
type sealedTrace struct {
	key       sealedKey
	live      bool
	satisfied bool
	cells     []path.Cell
	asks      []sealedAsk
	tiles     []uint32
	blocks    []uint32
	clear     []uint32
	probe     path.GoalSealedProbe
}

// sealedAnchorOnLayer reports whether the static read of anchor (x, z)
// depends on the map: off the layer or off its mapping grid it is blocked
// whatever the map holds (ClassLayer.staticRead).
func sealedAnchorOnLayer(l *ClassLayer, x, z int32, footX, footZ int16) bool {
	if x < 0 || z < 0 || x >= l.W || z >= l.H {
		return false
	}
	bx, bz := mappingTile(x, z, footX, footZ)
	return bx >= 0 && bz >= 0 && bx < l.W>>1 && bz < l.H>>1
}

// finish works out, once, what the comparison reads for each question of a
// trace just written by a probe over key, and reports whether it found a
// blocking footprint cell for every blocked anchor inside the restamp bound.
// Any cell under the footprint serves, because an anchor is blocked when any
// of its cells is, and a cell that no longer blocks sends the comparison to
// the full re-read. The cell is one written down for a recent anchor, else
// the one the probe's own re-read found blocking (ClassLayer.witness: the
// probe asked about each anchor once, so its slot still names that cell),
// else the first blocking cell of the footprint. Nothing has written the map
// since the probe read it.
func (tr *sealedTrace) finish(key sealedKey) bool {
	l := key.layer
	fx, fz := l.footprintSize()
	tr.tiles, tr.blocks, tr.clear = tr.tiles[:0], tr.blocks[:0], tr.clear[:0]
	// The walk asks about neighbouring anchors in turn, so a cell written
	// down for one of the last few often blocks this one too. An empty slot
	// names column and row 65535, which no footprint inside the restamp
	// bound reaches.
	var recent [4]uint32
	for i := range recent {
		recent[i] = 0xffff_ffff
	}
	for i := range tr.asks {
		a := &tr.asks[i]
		x, z := int32(a.x), int32(a.z)
		a.word, a.shift = uint32((z>>4)*l.W+x), uint8(z&15)*2
		if a.open {
			// Stamped blocked and open: unmapped ground, or a footprint
			// with no blocking cell, whose cells are written down.
			if l.Value(x, z) == LayerBlocked && x+fx < l.W && z+fz < l.H {
				n := len(tr.clear)
				for j := int32(0); j < fx*fz; j++ {
					cx, cz := x+j%fx, z+j/fx
					if l.staticCellBlocked(cx, cz, nil) {
						tr.clear = tr.clear[:n]
						break
					}
					tr.clear = append(tr.clear, uint32(cz)<<16|uint32(cx))
				}
				a.clear = len(tr.clear) > n
			}
			continue
		}
		bx, bz := mappingTile(x, z, key.footX, key.footZ)
		tr.tiles = append(tr.tiles, uint32(bz)<<16|uint32(bx))
		if x+fx >= l.W || z+fz >= l.H {
			continue // the restamp's own edge bound: no footprint is read
		}
		if sealedFootprintHolds(recent, x, z, fx, fz) {
			continue // a cell already written down lies under this footprint
		}
		w := int32(0)
		if fx*fz < 256 && l.witness != nil {
			w = int32(l.witness[z*l.W+x])
		}
		for i := int32(0); w == 0 && i < fx*fz; i++ {
			if l.staticCellBlocked(x+i%fx, z+i/fx, nil) {
				w = i + 1
			}
		}
		if w == 0 {
			return false
		}
		c := uint32(z+(w-1)/fx)<<16 | uint32(x+(w-1)%fx)
		tr.blocks = append(tr.blocks, c)
		recent[len(tr.blocks)%len(recent)] = c
	}
	slices.Sort(tr.tiles)
	tr.tiles = slices.Compact(tr.tiles)
	slices.Sort(tr.blocks)
	tr.blocks = slices.Compact(tr.blocks)
	slices.Sort(tr.clear)
	tr.clear = slices.Compact(tr.clear)
	return true
}

// sealedFootprintHolds reports whether one of cells, packed as z<<16 | x,
// lies under the fx by fz footprint at anchor (x, z).
func sealedFootprintHolds(cells [4]uint32, x, z, fx, fz int32) bool {
	for _, c := range cells {
		if cx, cz := int32(c&0xffff), int32(c>>16); cx >= x && cx < x+fx && cz >= z && cz < z+fz {
			return true
		}
	}
	return false
}

// sealedTraceHolds reports whether the goal and the static view now give
// tr's answers to tr's questions. It asks staticOpen's questions, each of
// the same state and none of them writing anything, so only their order and
// grouping differ from asking staticOpen anchor by anchor
// (sealedTraceHoldsInFull): every stamped value first, then each mapping
// tile a blocked anchor reads once, then each footprint cell written down
// for a blocked anchor once, then each clear cell once when an anchor
// written down with clear cells is stamped blocked. An anchor stamped open
// reads open; one stamped blocked reads blocked on a mapped or learned tile
// when it lies outside the restamp bound or a footprint cell blocks it, and
// open inside the bound when none does. A kept cell that no longer answers
// as written down sends the comparison to the anchor-by-anchor re-ask.
func (s *System) sealedTraceHolds(tr *sealedTrace, goal path.Goal) bool {
	k := &tr.key
	if goal.StartSatisfied(k.start) != tr.satisfied {
		return false
	}
	s.unreachableGoals = goal.Enumerate(s.unreachableGoals[:0])
	if !slices.Equal(s.unreachableGoals, tr.cells) {
		return false
	}
	l := k.layer
	stamped := l.cells
	// An anchor stamped blocked under movers the static view sees through
	// reads its whole footprint to answer open; neighbouring anchors share
	// those cells, and nothing is written during the comparison, so each
	// is read once (cellMemo).
	var cells cellMemo
	clear := false
	for i := range tr.asks {
		a := &tr.asks[i]
		blocked := uint8(stamped[a.word]>>a.shift)&3 == LayerBlocked
		if a.open {
			if blocked {
				if a.clear {
					clear = true // settled by the clear list below
				} else if !l.staticOpen(int32(a.x), int32(a.z), k.footX, k.footZ, k.owner, k.learned, &cells) {
					return false
				}
			}
			if goal.H(path.Cell{X: int32(a.x), Z: int32(a.z)}) != a.h {
				return false
			}
			continue
		}
		if !blocked {
			return false
		}
	}
	if l.mapping != nil {
		for _, t := range tr.tiles {
			bx, bz := int32(t&0xffff), int32(t>>16)
			if word, ok := l.mapping(bx, bz); ok && !airMappingBitSet(word, k.owner) && !k.learned.Known(bx, bz, k.owner) {
				return false // unmapped and unlearned: the search's optimistic 2
			}
		}
	}
	for _, c := range tr.blocks {
		if !l.staticCellBlocked(int32(c&0xffff), int32(c>>16), nil) {
			// The written-down cell no longer blocks; another footprint
			// cell may.
			return s.sealedTraceHoldsInFull(tr, goal)
		}
	}
	if clear {
		for _, c := range tr.clear {
			if l.staticCellBlocked(int32(c&0xffff), int32(c>>16), nil) {
				// A written-down cell blocks now; its anchor may still
				// read open on unmapped ground, or be stamped open.
				return s.sealedTraceHoldsInFull(tr, goal)
			}
		}
	}
	return true
}

// sealedTraceHoldsInFull is sealedTraceHolds asked anchor by anchor through
// staticOpen. The walk asks about neighbouring anchors, whose footprints
// share cells, and nothing is written while the answers are compared: one
// footprint cell is read once for the whole comparison (cellMemo).
func (s *System) sealedTraceHoldsInFull(tr *sealedTrace, goal path.Goal) bool {
	k := &tr.key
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
