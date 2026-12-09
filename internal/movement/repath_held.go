package movement

import (
	"github.com/nanolathe-gg/nanolathe/internal/orders"
	"github.com/nanolathe-gg/nanolathe/internal/path"
	"github.com/nanolathe-gg/nanolathe/internal/pool"
	"github.com/nanolathe-gg/nanolathe/internal/units"
)

// Nanolathe Modern policy: a held follower waits for its way to change
// (docs/DESIGN_MOVEMENT_PATH.md "Modern prompt re-routing", "Held followers").
// Strict 3.1 and Community 3.9 answer RepathDelay with retail's sixty
// [04 R-MOV-01 §7] and never reach any of this.
//
// Modern lets a follower ask for a route again fifteen ticks after its last
// admission. A follower that is still standing where that admission found it,
// at the start of the route the search gave it, and whose last step a mobile
// unit refused, would search again from the same cell to the same goal over
// the same ground: the request revision pass walls a mobile occupant only once
// its commit tick is more than thirty ticks old [04 R-PATH-01 §14], so until
// then the unit in its way reads as passable to the new search as it did to
// the old one. Such a follower is admitted again when that unit would be
// walled, if it has not moved meanwhile — no earlier than fifteen ticks and no
// later than sixty after its last admission. Everything it reads is committed
// state the movement system already keeps; it writes nothing.

// modernHeldRepathCap is the longest a held follower waits after its last
// admission: retail's own throttle period [04 R-MOV-01 §7]. It is Nanolathe
// Modern policy tuning (docs/DESIGN_MOVEMENT_PATH.md "Modern prompt
// re-routing").
const modernHeldRepathCap = retailRepathDelay

// occupantWallAge is how many ticks after its last commit a mobile occupant is
// first walled by a search's revision pass: the watermark is the tick less
// thirty, and the gate walls a commit tick below it [04 R-PATH-01 §14].
const occupantWallAge = 31

// modernRepathDelayFor is ModernRules.RepathDelay for the follower at slot,
// last admitted at tick last: the held follower's wait, lengthened by the
// quiet back-off while the same unit keeps refusing it.
func (s *System) modernRepathDelayFor(slot int, last uint32) uint32 {
	if s == nil {
		return modernRepathDelay
	}
	delay := s.heldRepathDelay(slot, last)
	if quiet := s.quietRepathDelay(pool.Handle(slot), last); quiet > delay {
		return quiet
	}
	return delay
}

// heldRepathDelay is the held follower's wait ("Held followers").
func (s *System) heldRepathDelay(slot int, last uint32) uint32 {
	h := pool.Handle(slot)
	coll := handleRow(s.Collisions, h)
	// Refused by a unit, and no cell changed since the last admission: a
	// search now starts from the cell that one started from. The commit tick
	// is written only when the footprint changes cells.
	if coll == nil || !coll.Blocked || coll.BlockerID <= 0 || coll.LastStampTick > last {
		return modernRepathDelay
	}
	blocker := handleRow(s.Collisions, pool.Handle(coll.BlockerID))
	if blocker == nil || blocker.Building || !s.standsAtRouteStart(h, coll) {
		// A building is walled from its first classification
		// [04 R-PATH-01 §14]; a follower whose route was not searched from
		// where it stands — a new goal's straight line, or a route it has
		// walked along — has something new to ask.
		return modernRepathDelay
	}
	walled := blocker.LastStampTick + occupantWallAge
	switch {
	case walled <= last+modernRepathDelay:
		return modernRepathDelay
	case walled >= last+modernHeldRepathCap:
		return modernHeldRepathCap
	}
	return walled - last
}

// standsAtRouteStart reports whether the route h holds begins at the cell its
// committed footprint stands on, in the published form of a search's first
// point: the start cell doubled and narrowed to sixteen bits, plus the
// requester's footprint, times eight [04 R-PATH-01 §7]. A route the search
// gave the follower begins there until the follower passes its first
// waypoint; the goal installer's straight line begins at the unit's own
// position [04 R-PATH-01 §8].
func (s *System) standsAtRouteStart(h pool.Handle, coll *CollisionState) bool {
	route := handleRow(s.Routes, h)
	if route == nil || route.Count == 0 {
		return false
	}
	p := s.ProfileFor(h)
	a := coll.CachedAnchor
	here := Point{X: (int32(int16(a.X*2)) + int32(p.FootPrintX)) * 8, Z: (int32(int16(a.Z*2)) + int32(p.FootPrintZ)) * 8}
	return route.Points[0] == here
}

// Nanolathe Modern policy: quiet refusal (docs/DESIGN_MOVEMENT_PATH.md
// "Modern quiet refusal"). A ground mover a unit keeps refusing repeats three
// things that change nothing while it stands: a route search every fifteen
// ticks, the reinstall of its order's unchanged goal (a guard's or a
// repairer's every thirty to fifty-nine ticks, each one a straight line that
// turns it toward its goal), and a walk-script restart whenever one step is
// let through. While Traffic.Quiet is positive the searches back off, the
// reinstall is skipped and the one-visit restart is held. Strict 3.1 and
// Community 3.9 answer a zero Traffic, so none of this is reached there.

// refusingUnit is the unit whose cell refused coll's last cross-cell step, or
// zero: a mobile unit, not ground, a feature or a building.
func (s *System) refusingUnit(coll *CollisionState) int32 {
	if coll == nil || !coll.Blocked || coll.BlockerID <= 0 {
		return 0
	}
	blocker := handleRow(s.Collisions, pool.Handle(coll.BlockerID))
	if blocker == nil || blocker.Building {
		return 0
	}
	return int32(coll.BlockerID)
}

// quietRepathDelay is the quiet back-off for h, last admitted at tick last:
// fifteen ticks doubled once for each admission in a row that found the same
// unit refusing h with h on the same cell, at most Traffic.Quiet; zero when h
// is not in such a run. It reads and writes nothing else.
func (s *System) quietRepathDelay(h pool.Handle, last uint32) uint32 {
	limit := s.trafficNow.Quiet
	if limit == 0 || int(h) >= len(s.traffic) {
		return 0
	}
	st := &s.traffic[h]
	if st.quietLevel == 0 || st.quietAt != last {
		return 0
	}
	coll := handleRow(s.Collisions, h)
	if coll == nil || s.refusingUnit(coll) != st.quietBlocker || coll.LastStampTick != st.quietStamp {
		return 0
	}
	delay := uint32(modernRepathDelay) << st.quietLevel
	if delay > limit {
		return limit
	}
	return delay
}

// quietMaxLevel bounds quietLevel so the doubling cannot overflow; at fifteen
// ticks it is far past any cap a rule set answers.
const quietMaxLevel = 8

// noteQuietAdmission records h's admission at tick, whose previous admission
// was at prev, for the quiet back-off. The run grows when the same unit
// refuses h from the same cell as at the previous admission, and starts
// again otherwise; a new goal ends it (clearQuiet).
func (s *System) noteQuietAdmission(h pool.Handle, prev, tick uint32) {
	if s.trafficNow.Quiet == 0 {
		return
	}
	coll := handleRow(s.Collisions, h)
	blocker := s.refusingUnit(coll)
	st := handleRow(s.traffic, h)
	if blocker == 0 {
		if st.quietBlocker != 0 || st.quietLevel != 0 {
			st.quietBlocker, st.quietStamp, st.quietAt, st.quietLevel = 0, 0, 0, 0
			setHandleRow(&s.traffic, h, st)
		}
		return
	}
	level := uint8(0)
	if prev != 0 && st.quietAt == prev && st.quietBlocker == blocker && st.quietStamp == coll.LastStampTick {
		level = st.quietLevel + 1
		if level > quietMaxLevel {
			level = quietMaxLevel
		}
	}
	st.quietBlocker, st.quietStamp, st.quietAt, st.quietLevel = blocker, coll.LastStampTick, tick, level
	setHandleRow(&s.traffic, h, st)
}

// clearQuiet ends h's back-off run: its order was given another goal.
func (s *System) clearQuiet(h pool.Handle) {
	if int(h) >= len(s.traffic) {
		return
	}
	st := &s.traffic[h]
	st.quietBlocker, st.quietStamp, st.quietAt, st.quietLevel = 0, 0, 0, 0
}

// quietKeepsGoal reports whether installing goal for n on owner can be
// skipped: quiet refusal is on, n's goal is the one bound, it is the same
// goal — same family, cells and radii — and a unit refuses owner. Such a
// reinstall would only cancel the pending search, reset the throttle and lay
// a straight line toward the goal through the unit in the way.
func (s *System) quietKeepsGoal(owner pool.Handle, n *orders.Node, goal path.Goal) bool {
	if goal == nil || s.rules().Traffic(s).Quiet == 0 {
		return false
	}
	g := handleRow(s.moveGoals, owner)
	if g == nil || g.order != n || g.goal == nil {
		return false
	}
	if s.refusingUnit(handleRow(s.Collisions, owner)) == 0 {
		return false
	}
	was, now := path.DescribeGoal(g.goal), path.DescribeGoal(goal)
	return !was.Unknown && !now.Unknown && was.Kind == now.Kind && was.Center == now.Center &&
		was.A == now.A && was.B == now.B && was.Rect == now.Rect
}

// quietWalkVisits is how many visits in a row a ground mover refused at
// tier zero must classify as moving before its scripts are told it moves
// ("Modern quiet refusal"). Two: the first moving visit is held.
const quietWalkVisits = 2

// quietWalkTier is the walk-script hold: the move-rate category cat that u
// is given this visit. A ground mover whose last visit was refused at tier
// zero — its blocked bit set — keeps tier zero on its first visit with a
// moving verdict, and takes the verdict on the next if it still moves. A unit
// that stops is classified as always, so StopMoving is never held, and one
// whose scripts were told it moves is never held.
func (s *System) quietWalkTier(u *units.Unit, cat int, blocked bool) int {
	if s.trafficNow.Quiet == 0 || u.Def == nil || u.Def.CanFly {
		return cat
	}
	st := handleRow(s.traffic, u.Handle)
	hold := st.walkHold
	switch {
	case cat == 0:
		hold = 0
		if blocked {
			hold = 1
		}
	case hold >= 1 && hold < quietWalkVisits:
		hold++
		cat = 0
	default:
		hold = 0
	}
	if hold != st.walkHold {
		st.walkHold = hold
		setHandleRow(&s.traffic, u.Handle, st)
	}
	return cat
}
