package movement

// The setup ray's readers. The ray reads passability only as open or closed
// [04 R-PATH-01 §5][04 R-PATH-01 §15], so each reader here answers whether
// the search's own read of an anchor is nonzero, and stops as soon as that
// much is decided (path.SearchConfig.RayOpen). Every read is one the full
// read makes, of the same state; only which reads are needed, and their
// order, differ. All of them are pure reads, and the ray runs on the
// simulation goroutine with nothing writing the map while it walks.

// rayValueOpen reports whether valueOwn(x, z, own) is not blocked. Outside
// own's rectangle, and wherever the stamped value is clear, valueOwn is the
// stamped value; inside it, the anchor is classified again and is blocked
// exactly when the restamp's edge bound or a footprint cell blocks it. The
// classifier ring only chooses between steep and clear, so it is not read.
func (l *ClassLayer) rayValueOpen(x, z int32, own *ownFootprint) bool {
	v := l.Value(x, z)
	if own == nil || v == LayerClear || x < own.minX || x > own.maxX || z < own.minZ || z > own.maxZ {
		return v != LayerBlocked
	}
	if x < 0 || z < 0 || x >= l.W || z >= l.H {
		return false
	}
	fx, fz := l.footprintSize()
	if x+fx >= l.W || z+fz >= l.H {
		return false // the restamp's own edge bound
	}
	for cz := z; cz < z+fz; cz++ {
		for cx := x; cx < x+fx; cx++ {
			if l.classifyCellFresh(cx, cz, own.requester) == LayerBlocked {
				return false
			}
		}
	}
	return true
}

// rayUnmapped reports that the mapping word of tile (bx, bz), which lies
// inside the layer, does not hold player's bit: ground the reader's owner has
// not mapped, which the search reads as the optimistic 2
// [04 R-PATH-01 §2][04 R-PATH-01 §14].
func (l *ClassLayer) rayUnmapped(bx, bz int32, player uint8) bool {
	if l.mapping == nil {
		return false
	}
	word, ok := l.mapping(bx, bz)
	return ok && !airMappingBitSet(word, player)
}

// rayOpenLearned reports whether passableLearned (passableOwn when learned is
// nil) answers nonzero. That read is valueOwn on mapped or learned ground and
// the optimistic 2 elsewhere, so an anchor whose stamped value is open
// outside own's rectangle is open whatever its mapping word says; the word,
// and the learned grid, are read only for the rest.
func (l *ClassLayer) rayOpenLearned(x, z int32, footX, footZ int16, player uint8, learned *LearnedTerrain, own *ownFootprint) bool {
	if l == nil || x < 0 || z < 0 || x >= l.W || z >= l.H {
		return false
	}
	bx, bz := mappingTile(x, z, footX, footZ)
	if bx < 0 || bz < 0 || bx >= l.W>>1 || bz >= l.H>>1 {
		return false
	}
	if l.rayValueOpen(x, z, own) {
		return true
	}
	return l.rayUnmapped(bx, bz, player) && !learned.Known(bx, bz, player)
}

// rayOpenThrough reports whether passableThrough answers nonzero. An anchor
// the search's own read leaves open, or that the static view leaves open on
// unexplored ground, is open; one it blocks is open exactly when the static
// re-read of its footprint finds no blocking cell, since the terrain pass
// after that re-read only chooses between steep and clear. cells answers
// each footprint cell's static test once per ray.
func (l *ClassLayer) rayOpenThrough(x, z int32, footX, footZ int16, player uint8, learned *LearnedTerrain, keep func(id int) bool, own *ownFootprint, cells *rayCells) bool {
	if l == nil || x < 0 || z < 0 || x >= l.W || z >= l.H {
		return false
	}
	bx, bz := mappingTile(x, z, footX, footZ)
	if bx < 0 || bz < 0 || bx >= l.W>>1 || bz >= l.H>>1 {
		return false
	}
	if l.rayValueOpen(x, z, own) {
		return true
	}
	if l.rayUnmapped(bx, bz, player) && !learned.Known(bx, bz, player) {
		return true
	}
	fx, fz := l.footprintSize()
	if x+fx >= l.W || z+fz >= l.H {
		return false // the restamp's own edge bound
	}
	for cz := z; cz < z+fz; cz++ {
		for cx := x; cx < x+fx; cx++ {
			if cells.blocked(l, cx, cz, keep) {
				return false
			}
		}
	}
	return true
}

// rayCells holds staticCellBlocked's answers for one setup ray, during which
// nothing writes terrain, features, occupancy, movers or the units keep
// reads. Neighbouring anchors' footprints share most of their cells, and the
// wall follow reads neighbouring anchors. It is a sixteen by sixteen window
// addressed by the low bits of the cell; a cell that lands on another's slot
// is read again and replaces it. It lives for one ray and is never saved.
type rayCells struct {
	key    [256]uint32 // cell index plus one; zero is an empty slot
	blocks [256]bool
}

func (m *rayCells) blocked(l *ClassLayer, cx, cz int32, keep func(id int) bool) bool {
	if cx < 0 || cz < 0 || cx >= l.W || cz >= l.H {
		return l.staticCellBlocked(cx, cz, keep)
	}
	slot := (cx & 15) | (cz&15)<<4
	key := uint32(cz*l.W+cx) + 1
	if m.key[slot] == key {
		return m.blocks[slot]
	}
	b := l.staticCellBlocked(cx, cz, keep)
	m.key[slot], m.blocks[slot] = key, b
	return b
}
