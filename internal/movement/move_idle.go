package movement

import "github.com/nanolathe-gg/nanolathe/internal/pool"

// DeactivateMoveIfHeld is DeactivateMove for the session's per-unit visit,
// which deactivates the mover of every unit whose queue head is not
// path-backed — an idle unit, every tick. DeactivateMove is idempotent, so
// after its first call such a unit holds nothing it would clear; this reads
// the same rows first and calls it only when one of its writes would change
// something. Every tick is therefore unchanged: when the call is skipped it
// would have written each row's present value back.
//
// moveHeld must test exactly what DeactivateMove and its callees write.
// TestMoveHeldLocksDeactivateMove pins the source of each of them, so an edit
// to one fails that test until this predicate is reviewed with it.
func (s *System) DeactivateMoveIfHeld(handle pool.Handle) {
	if s.moveHeld(handle) {
		s.DeactivateMove(handle)
	}
}

// moveHeld reports whether DeactivateMove(handle) would write anything: a
// value other than the one a row already holds, a row it would grow, or a
// release it would call.
func (s *System) moveHeld(h pool.Handle) bool {
	if s == nil {
		return false
	}
	// CancelPathRequest: the scheduler cancels exactly the work HasRequest
	// reports, and the session row is released and cleared when present.
	if s.Scheduler != nil {
		if s.Scheduler.HasRequest(h) {
			return true
		}
		if int(h) < len(s.sessions) && s.sessions[h] != nil {
			return true
		}
	}
	// clearPathState and invalidatePathState: the route's request state is
	// reset and the route is marked inactive and dirty.
	if r := handleRow(s.Routes, h); r != nil {
		if r.Active || r.WantsRepath || r.Status != 0 || !r.Dirty || r.LastRequestTick != 0 || r.firstHold != 0 {
			return true
		}
	}
	// ClearPathFailure writes only an addressed row.
	if int(h) < len(s.pathFailures) && s.pathFailures[h] != nil {
		return true
	}
	// A non-nil row is grown to address the handle before its write.
	if s.activeOrders != nil && (int(h) >= len(s.activeOrders) || s.activeOrders[h] != nil) {
		return true
	}
	if handleRow(s.unreachable, h).order != nil {
		return true
	}
	if int(h) < len(s.pockets) && s.pockets[h] != (pocketCert{}) {
		return true
	}
	if int(h) < len(s.jamReleases) && s.jamReleases[h].run != 0 {
		return true
	}
	if s.arrivalHandles != nil && (int(h) >= len(s.arrivalHandles) || s.arrivalHandles[h] != nil) {
		return true
	}
	return false
}
