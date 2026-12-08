// Observer publication and retirement: C2, C3, C5, C6 [PLAN_05 WU-05-2].

package visibility

// Publish publishes an observer's footprint [03 §3.2] C2-C6.
//
// Mode bit 2 selects the raster shape only; both paths write the same word mask
// and the same per-player byte refcount [C2].
func (s *Service) Publish(owner PlayerID, cx, cz int32, heightByte uint8, radius int32) {
	s.publish(owner, cx, cz, heightByte, radius, nil)
}

// publish is Publish's body. A non-nil record collects every cell the walk
// visits, in visit order, and is returned extended; Refresh keeps it as the
// footprint's removal record (removalRecord). A publication that returns
// before walking returns nil, which leaves its removal to the walk.
func (s *Service) publish(owner PlayerID, cx, cz int32, heightByte uint8, radius int32, record []int32) []int32 {
	if s == nil || !validPlayer(owner) || s.wordMask == nil || s.W == 0 || s.H == 0 {
		return nil
	}
	// Both rasters read only authored data fixed for the battle
	// (removalRecord), so the cells are collected first and the grids written
	// afterwards, in visit order: the same writes in the same order as
	// writing each cell as it is visited.
	cells := record
	if cells == nil {
		cells = s.cellScratch[:0]
	}
	if s.mode&ModeTerrainRay != 0 {
		cells = s.appendTerrainRayCells(cells, cx, cz, heightByte, radius)
	} else {
		s.walkSpriteMask(cx, cz, radius, func(idx int) { cells = append(cells, int32(idx)) })
	}
	changed := false
	// Disabled stores are prefilled by rebuild and are not publication
	// targets. This also makes the dirty result describe the selected mode.
	if s.mode.HistoryEnabled() {
		changed = s.setWordBits(cells, owner)
	}
	if s.mode.CurrentEnabled() {
		changed = s.stepByteGrids(cells, owner, s.coverageSaturates(), true) || changed
	}
	// Only a LOCAL player's cell change clears the fog-cache-valid bit and wakes
	// the composer; remote players' changes dirty nothing [03 §3.2] C15.
	if s.localSide(owner) && changed {
		s.invalidatePresentation()
	}
	if record == nil {
		s.cellScratch = cells[:0]
		return nil
	}
	return cells
}

// Unpublish removes an observer's contribution from the byte refcount. The word
// mask never decrements — it is cleared only by a full rebuild [03 §3.2] C4.
func (s *Service) Unpublish(owner PlayerID, cx, cz int32, heightByte uint8, radius int32) bool {
	if s == nil || !validPlayer(owner) || s.wordMask == nil || s.W == 0 || s.H == 0 {
		return false
	}
	changed := false
	saturates := s.mode.CurrentEnabled() && s.coverageSaturates()
	visit := func(idx int) {
		if s.mode.CurrentEnabled() {
			changed = s.decByteGrid(idx, owner, saturates) || changed
		}
	}
	if s.mode&ModeTerrainRay != 0 {
		s.walkTerrainRay(cx, cz, heightByte, radius, visit)
	} else {
		s.walkSpriteMask(cx, cz, radius, visit)
	}
	if s.localSide(owner) && changed {
		s.invalidatePresentation()
	}
	return changed
}

// removalRecord is the exact cell sequence one Refresh publication visited,
// with the walk inputs that produced it. Both rasters are pure functions of
// those inputs and of authored data fixed for the battle — the shape table,
// the ray tables and the load-time LOS words [03 §3.2] — so a removal whose
// footprint carries the same inputs, under the same raster, would walk exactly
// these cells in this order. Replaying them applies the same decrements in the
// same order without walking the shape a second time: a moved observer used to
// pay two walks a tick, one to publish and one to remove.
//
// The record is derived storage, never simulation state: no checkpoint or
// save carries it, and a footprint with no matching record — a mode-refresh
// publication, a raster switch, a record dropped by a rebuild — removes by
// walking, which stays the reference behaviour.
type removalRecord struct {
	ray        bool
	cx, cz     int32
	heightByte uint8
	radius     int32
	cells      []int32
}

// matches reports whether the record was produced by the walk a removal of
// old would run now.
func (r *removalRecord) matches(old footprint, ray bool) bool {
	return r != nil && r.cells != nil && r.ray == ray && r.cx == old.cx && r.cz == old.cz &&
		r.heightByte == old.heightByte && r.radius == old.radius
}

// unpublishRecorded is Unpublish replaying a removal record instead of
// walking: the same entry test, the same decrements in the same order under
// the same arithmetic — wrapping bytes or the saturating wide count, whichever
// the bound rule answers now — and the same local invalidation.
func (s *Service) unpublishRecorded(owner PlayerID, cells []int32) bool {
	if s == nil || !validPlayer(owner) || s.wordMask == nil || s.W == 0 || s.H == 0 {
		return false
	}
	changed := false
	if s.mode.CurrentEnabled() {
		changed = s.stepByteGrids(cells, owner, s.coverageSaturates(), false)
	}
	if s.localSide(owner) && changed {
		s.invalidatePresentation()
	}
	return changed
}

// dropRemovalRecords discards every removal record. Any later removal walks.
func (s *Service) dropRemovalRecords() {
	if s != nil {
		s.removalRecords = nil
	}
}

// spriteShapeIndex quantizes a sight radius to a shape index [03 §3.2] C2 [P0-18].
//
// Common quantization q = floor(radius/32) via (s+(s>>31&0x1F))>>5 then idx=clamp(q-5,0,nsMask-1).
// The -5 is an INDEX bias, not a radius reduction: shape k covers a radius of
// k+5 tiles, so the subtraction is undone by the frame geometry. The division
// floors via signed bias (s>>31 &0x1F) which differs from truncation only for negative radii,
// where the clamp absorbs the difference but the formula is preserved for bit-exactness [P0-18].
func (s *Service) spriteShapeIndex(radius int32) int {
	n := s.shapes.Count()
	if n == 0 {
		return -1
	}
	q := int(floorDiv32(radius)) - 5 // [P0-18] q=floor(r/32) via (s+(s>>31&0x1F))>>5
	if q < 0 {
		q = 0
	}
	if q >= n {
		q = n - 1
	}
	return q
}

// rayTableIndex quantizes a sight radius to the terrain-ray table GROUP
// g = clamp(floor(radius/32), 0, numtables-1) [03 §3.2] C2 [P0-18][SC9].
//
// The table-by-index accessor is one-based, so the record read for group g is
// g-1 — and that record was filled from the section named TABLE g, because the
// loader builds each slot's section name from the slot plus one. The two
// off-by-ones cancel: group g walks TABLE g [03 R-COMP-02 §1]. walkTerrainRay
// hands g-1 to raySpokes, which indexes the compiled slot list.
func (s *Service) rayTableIndex(radius int32) int {
	n := s.rayTableCount()
	if n == 0 {
		return -1
	}
	q := int(floorDiv32(radius)) // [P0-18] q=floor(r/32) via (s+(s>>31&0x1F))>>5
	if q < 0 {
		q = 0
	}
	if q >= n {
		q = n - 1
	}
	return q
}

// floorDiv32 implements q = floor(radius/32) via (s+(s>>31&0x1F))>>5 [P0-18][03 §3.2].
func floorDiv32(s int32) int32 {
	return (s + (s >> 31 & 0x1F)) >> 5
}

// walkSpriteMask visits every covered cell of the authored shape [03 §3.2] C3.
//
// Clipping is start-inclusive/end-exclusive: right and bottom ends clip to the
// half-resolution grid, negative left and top origins skip to max(0, -origin),
// every bounds compare is unsigned so signed underflow cannot wrap into border
// cells, and only opaque mask bytes touch the grids.
func (s *Service) walkSpriteMask(cx, cz, radius int32, visit func(idx int)) {
	i := s.spriteShapeIndex(radius)
	shape := s.shapes.Shape(i)
	if shape == nil {
		// No authored shape table: publish nothing rather than synthesize a
		// footprint. A fabricated circle is worse than an absent one — it is
		// indistinguishable from real coverage at every call site.
		return
	}
	ox := cx - shape.AnchorX
	oz := cz - shape.AnchorY
	startX, startZ := int32(0), int32(0)
	if ox < 0 {
		startX = -ox // skip to max(0, -origin) [C3]
	}
	if oz < 0 {
		startZ = -oz
	}
	for dz := startZ; dz < shape.H; dz++ {
		gz := oz + dz
		if uint32(gz) >= uint32(s.H) { // unsigned compare [C3]
			continue
		}
		for dx := startX; dx < shape.W; dx++ {
			gx := ox + dx
			if uint32(gx) >= uint32(s.W) {
				continue
			}
			if !shape.Covers(dx, dz) { // transparent sentinel [C3]
				continue
			}
			visit(int(gz*s.W + gx))
		}
	}
}

// walkTerrainRay visits every cell the horizon rule admits [03 §3.2] C5.
//
// The origin cell is admitted unconditionally before any spoke is walked. Each
// spoke step bounds-checks unsigned BEFORE any terrain read, and is admitted
// only when its height-relative slope strictly exceeds the retained horizon —
// equality fails. The retained numerator/distance pair starts at (-1, 0) per
// spoke and step distances count from one:
//
//	admit iff retainedNumerator*stepDistance < candidateDiff*retainedDistance
//
// The candidate difference comes from the LOW byte of the aggregated two-byte
// terrain word. After admission the HIGH byte is tested with the identical
// comparison against the same retained pair, and only then does the pair become
// that high-byte difference and step distance.
func (s *Service) walkTerrainRay(cx, cz int32, heightByte uint8, radius int32, visit func(idx int)) {
	// The walk reads only load-time data, so visiting after it has finished
	// is visiting as it goes.
	cells := s.appendTerrainRayCells(s.cellScratch[:0], cx, cz, heightByte, radius)
	for _, idx := range cells {
		visit(int(idx))
	}
	s.cellScratch = cells[:0]
}

// appendTerrainRayCells appends, in visit order, every cell walkTerrainRay
// visits for these inputs.
func (s *Service) appendTerrainRayCells(cells []int32, cx, cz int32, heightByte uint8, radius int32) []int32 {
	if s.terrain == nil {
		return cells
	}
	g := s.rayTableIndex(radius)
	if g < 0 {
		return cells
	}
	// Group g reads slot g-1, which the loader filled from the section named
	// TABLE g, so group g walks TABLE g and covers exactly g cells — the same
	// extent the sprite-mask raster's index bias produces [03 R-COMP-02 §1].
	// The surviving off-by-one is at the top: the clamp stops at numtables-1
	// while the one-based accessor would need numtables, so the last loaded
	// table (TABLE 9 with the reference install's declared nine) is unreachable,
	// as are its three undeclared sections (SC9).
	//
	// Group 0 (sightdistance < 32) reads the record 16 bytes BEFORE the table
	// list's storage in retail, and what those bytes hold at run time is still
	// Unknown [03 R-COMP-02 §1]; the doc sanctions an empty line list as a
	// stated divergence, so only the origin is admitted. That divergence is
	// unobservable on stock content: WU-19-158's census of all 278 stock
	// definitions found every one authoring a sightdistance, the smallest being
	// 55, so the lowest group any stock unit selects is 1 and group 0 is never
	// reached [03 R-COMP-02 §1]. It becomes visible only under a mod, and only
	// a retail capture of such a unit could settle what retail draws there.
	var spokes [][]step
	if g >= 1 {
		spokes = s.raySpokes(g - 1)
	}
	// Origin admitted unconditionally when the selected authored table exists
	// [C5]. A missing table is an absent asset, not a synthetic one.
	if uint32(cx) < uint32(s.W) && uint32(cz) < uint32(s.H) {
		cells = append(cells, cz*s.W+cx)
	}
	// The LOS words, read in place: a cell outside them, or an unbuilt grid,
	// reads as the zero word LOSHeightWord answers there.
	words, wordsW, wordsH := s.terrain.LOSHeightWords()
	gridW, gridH := uint32(s.W), uint32(s.H)
	height := int32(heightByte)
	for _, spoke := range spokes {
		retainedNum, retainedDen := int32(-1), int32(0)
		for i := range spoke {
			step := &spoke[i]
			gx, gz := cx+step.dx, cz+step.dz
			// Skip out-of-map points before any terrain read [03 R-VIS-01 §3].
			// Later authored points can re-enter; their original ordinal remains
			// the denominator even when intervening points were skipped.
			if uint32(gx) >= gridW || uint32(gz) >= gridH {
				continue
			}
			var word uint16
			if gx < wordsW && gz < wordsH {
				word = words[gz*wordsW+gx]
			}
			candidateDiff := int32(uint8(word)) - height
			// Strictly greater; an exact tie never admits [C5]. With the
			// retained pair still (-1, 0) the right side is zero and the left
			// is negative, so the first candidate on each spoke admits.
			if int64(retainedNum)*int64(step.dist) >= int64(candidateDiff)*int64(retainedDen) {
				continue
			}
			cells = append(cells, gz*s.W+gx)
			// The high byte gates the horizon UPDATE, not the admission [C5].
			highDiff := int32(uint8(word>>8)) - height
			if int64(retainedNum)*int64(step.dist) < int64(highDiff)*int64(retainedDen) {
				retainedNum, retainedDen = highDiff, step.dist
			}
		}
	}
	return cells
}

// Refresh is the throttled per-observer entry point [03 §3.2] C6.
//
// Nothing is recomputed unless something the raster depends on moved. In
// terrain-ray mode that is: coverage tile X changed, tile Y changed, or the
// observer height byte moved by MORE than 5. Sprite-mask mode substitutes a
// changed quantized-radius byte for the height test.
//
// On a refresh the old footprint is removed first — current coverage must be
// enabled, and, ray branch only, the old height byte must have been nonzero;
// the sprite branch carries no such guard [03 R-VIS-01 §2] — the new origin is
// stored, and the new raster publishes. Only terrain-ray rejects an out-of-bounds
// observer cell; sprite masks clip their footprint even when the center is off-map.
//
// Publish and Unpublish remain the unconditional primitives underneath; this is
// the state machine that decides whether to call them.
func (s *Service) Refresh(id ObserverID, ob Observer) {
	if s == nil || !validPlayer(ob.Owner) || s.wordMask == nil {
		return
	}
	if s.footprints == nil {
		s.footprints = make(map[ObserverID]footprint)
	}
	ray := s.mode&ModeTerrainRay != 0
	quantized := int32(s.spriteShapeIndex(ob.Radius))
	if ray {
		quantized = int32(s.rayTableIndex(ob.Radius))
	}
	storedCX, storedCZ := ob.CX, ob.CZ
	storedByte := ob.HeightByte
	if !ray {
		storedCX, storedCZ = s.spriteStoredOrigin(ob.CX, ob.CZ, ob.Radius)
		storedByte = uint8(quantized)
	}

	old, had := s.footprints[id]
	if had {
		moved := old.owner != ob.Owner || old.storedCX != storedCX || old.storedCZ != storedCZ
		changed := old.storedByte != storedByte
		if ray {
			d := int32(ob.HeightByte) - int32(old.storedByte)
			if d < 0 {
				d = -d
			}
			changed = d > 5 // strictly more than 5 [C6]
		}
		if !moved && !changed {
			return // throttled even when no active contribution remains [C6]
		}
	}
	// Read only past the throttle: most observers stop there on most ticks.
	record := s.removalRecords[id]
	if had && old.live {
		s.removeFootprint(old, record)
	}

	next := footprint{
		owner: ob.Owner, cx: ob.CX, cz: ob.CZ, heightByte: ob.HeightByte,
		radius: ob.Radius, quantized: quantized,
		storedCX: storedCX, storedCZ: storedCZ, storedByte: storedByte,
	}
	// Only the ray branch rejects an off-map observer cell. Circular masks
	// still publish their clipped overlap [03 R-VIS-01 §2].
	if ray && (uint32(ob.CX) >= uint32(s.W) || uint32(ob.CZ) >= uint32(s.H)) {
		s.footprints[id] = next
		return
	}
	next.live = true
	s.footprints[id] = next
	if record == nil {
		if s.removalRecords == nil {
			s.removalRecords = make(map[ObserverID]*removalRecord)
		}
		record = &removalRecord{cells: make([]int32, 0, 64)}
		s.removalRecords[id] = record
	}
	*record = removalRecord{ray: ray, cx: ob.CX, cz: ob.CZ, heightByte: ob.HeightByte, radius: ob.Radius,
		cells: s.publish(ob.Owner, ob.CX, ob.CZ, ob.HeightByte, ob.Radius, record.cells[:0])}
}

// RetireObserver removes the stored current-coverage footprint, rather than
// reconstructing one from a unit that may already have moved or changed owner.
// It returns whether local presentation was dirtied [03 §3.2].
func (s *Service) RetireObserver(id ObserverID) bool {
	if s == nil || s.footprints == nil {
		return false
	}
	old, ok := s.footprints[id]
	if !ok {
		return false
	}
	dirty := s.removeFootprint(old, s.removalRecords[id])
	delete(s.footprints, id)
	delete(s.removalRecords, id)
	return dirty
}

// removeFootprint decides the removal by branch, because the stored coverage
// byte means something different in each [03 R-VIS-01 §2] "The stored coverage
// byte carries two different quantities":
//
//   - ray branch: heightByte is the emitter height byte, and retail guards its
//     removal call on storedByte != 0 — kept below.
//   - sprite branch: the "stored coverage byte" retail guards nothing on is
//     the quantized SHAPE INDEX, which this footprint keeps in `quantized`, not
//     `heightByte`; index 0 is a legitimate published shape (any sightdistance
//     below 192 clamps to it), so gating removal on `heightByte == 0` — a field
//     that is not even the sprite branch's stored byte — leaked coverage for
//     every such unit that moved. Retail's sprite removal call carries NO
//     nonzero guard at all [03 R-VIS-01 §2] "Retail edge, stated as a
//     contract"; `old.live` (already required above) is what bounds retail's
//     own unbalanced first-refresh decrement — a record that was never
//     actually published is never removed here, without reproducing that
//     decrement itself.
//
// record, when it matches old under the current raster, replays the cells
// old's publication visited instead of walking them again (removalRecord).
func (s *Service) removeFootprint(old footprint, record *removalRecord) bool {
	if s == nil || !old.live || !s.mode.CurrentEnabled() {
		return false
	}
	ray := s.mode&ModeTerrainRay != 0
	if ray && old.heightByte == 0 {
		return false // ray branch's storedByte != 0 guard [03 R-VIS-01 §2]
	}
	var changed bool
	if record.matches(old, ray) {
		changed = s.unpublishRecorded(old.owner, record.cells)
	} else {
		changed = s.Unpublish(old.owner, old.cx, old.cz, old.heightByte, old.radius)
	}
	return s.localSide(old.owner) && changed
}

// Forget drops an observer's stored footprint without touching the grids. The
// caller unpublishes first when it wants the coverage removed.
func (s *Service) Forget(id ObserverID) {
	if s != nil && s.footprints != nil {
		delete(s.footprints, id)
	}
	if s != nil {
		delete(s.removalRecords, id)
	}
}
