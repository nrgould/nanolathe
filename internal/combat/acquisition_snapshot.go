package combat

import (
	"github.com/nanolathe-gg/nanolathe/internal/content"
	"github.com/nanolathe-gg/nanolathe/internal/pool"
	"github.com/nanolathe-gg/nanolathe/internal/sim/numeric"
	"github.com/nanolathe-gg/nanolathe/internal/units"
	"github.com/nanolathe-gg/nanolathe/internal/visibility"
)

// scanSnapshot is a storage shortcut for the autonomous maintenance scan's
// candidate filter [06 §3.1][06 §3.2]. Every acquisition the scan makes walks
// the scanning player's whole primary list and re-tests each entry's liveness,
// death latch and planar range, which loads every listed unit record once per
// weapon slot of every visited unit. Inside one StepAutonomousForPlayer call
// the inputs of those tests do not change, so the scan files them once per
// owner in list order and each slot's filter reads the compact copy; only an
// entry that passes the range test touches its unit record again, to build the
// candidate exactly as the uncached filter does.
//
// Why the copy is exact for the whole call. The cached operands are the
// primary list itself, the record each handle resolves to through
// units.World.Unit (allocator liveness plus the record's alive bit), the
// record's handle, death latch and planar position. Between begin and end the
// scan runs only: the admission and retention reads of autonomous.go; the
// rule set's AutonomousSlot, ReconsiderTarget, TargetLockRelease and
// SelectTarget (Strict's sampled pick draws the simulation stream; Modern's
// ranking writes only combat scratch and the air board's claims); the
// interceptor search, which reads projectiles; the slot target writers
// (FireWeaponPoint and the scan's own Target and Pending stores, which write
// the visiting unit's slot words only); and the TargetCleared start, which is
// deferred to the unit's next COB drain [06 §3.2] ("this pass does not run the
// weapon pipeline or a COB drain"). None of them creates, frees, kills, moves
// or rebuilds anything: the registry is rebuilt only by
// RebuildTargetRegistryIfDue at the strategic refresh, which runs before the
// scan in the per-player phase. The copy is dropped at the end of the call and
// is never saved (it is derived scratch, listed in WriteCheckpoint's exclusions).
type scanSnapshot struct {
	active  bool
	built   [combatPlayerSlots]bool
	entries [combatPlayerSlots][]scanSnapshotEntry
}

// scanSnapshotEntry is one primary-list entry that resolved to a live record
// whose death latch was clear when the snapshot was filed.
type scanSnapshotEntry struct {
	handle pool.Handle // the list's handle, used to resolve the record again
	self   pool.Handle // the record's own handle, the self-exclusion operand
	x, z   numeric.Fixed
}

func (s *scanSnapshot) begin() {
	s.active = true
}

func (s *scanSnapshot) end() {
	s.active = false
	s.built = [combatPlayerSlots]bool{}
}

// entriesFor files one owner's primary list on first use inside the call. The
// tests are exactly materializeCandidatesInRange's liveness and latch tests.
func (s *scanSnapshot) entriesFor(owner uint8, w *units.World, list []pool.Handle) []scanSnapshotEntry {
	if s.built[owner] {
		return s.entries[owner]
	}
	out := s.entries[owner][:0]
	for _, h := range list {
		cand := w.Unit(h)
		if cand == nil || !cand.Alive || cand.Dying {
			continue // alive bit set, death latch clear [06 §3.1]
		}
		out = append(out, scanSnapshotEntry{handle: h, self: cand.Handle, x: cand.X, z: cand.Z})
	}
	s.entries[owner] = out
	s.built[owner] = true
	return out
}

// materializeSnapshotInRange is materializeCandidatesInRange over the scan's
// filed copy of the primary list: the same accepted set, in the same list
// order, built by the same acquisitionCandidate from the live record.
func (s *Service) materializeSnapshotInRange(u *units.Unit, w *units.World, list []pool.Handle, seaLevel numeric.Fixed, vis *visibility.Service, catalog *content.Catalog, rangeLimit int32) []Candidate {
	if len(list) == 0 {
		return nil
	}
	entries := s.scanSnap.entriesFor(u.Owner, w, list)
	out := s.candidateScratch[:0]
	for i := range entries {
		e := &entries[i]
		if e.self == u.Handle || !WithinRange(u.X, u.Z, e.x, e.z, rangeLimit) {
			continue
		}
		cand := w.Unit(e.handle)
		if cand == nil {
			continue
		}
		out = append(out, acquisitionCandidate(u, cand, seaLevel, perspectiveStatus(vis, u.Owner, cand), catalog))
	}
	s.candidateScratch = out
	if len(out) == 0 {
		return nil
	}
	return out
}
