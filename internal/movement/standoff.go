package movement

import (
	"github.com/nanolathe-gg/nanolathe/internal/pool"
	"github.com/nanolathe-gg/nanolathe/internal/units"
)

// Standoffs (Nanolathe Modern policy, docs/DESIGN_MOVEMENT_PATH.md "Modern
// standoffs"; Traffic.Standoff). Two friendly ground movers each of whose
// steps the other has refused for a second stop pressing against each other:
// one of the pair gives way. Retail has no yield of any kind
// [04 R-COLL-01 §7]; Strict 3.1 and Community 3.9 answer Standoff zero and
// never reach anything here.
//
// The detection reads only what the commit already leaves on each mover: its
// blocked bit and the unit that refused its last step [04 R-COLL-01 §1]. Each
// mover counts, at the start of its own steering visit, how long one friend
// has gone on refusing it. When a mover's count and the count of the friend
// refusing it both name the other and both have run for Traffic.Standoff
// ticks, the first of the two visited settles the pair: it chooses which one
// gives way and writes that on both records, so the two never disagree.
//
// The one farther from its goal gives way, and of two as far the higher
// handle: its detour is the smaller part of its trip, and the nearer one,
// once by, finishes and leaves the stream. A member that has no room to give
// way into, or is within the last stretch of its route that the arrival rules
// own, does not; the other does if it can, and when neither can, neither
// does until the hold-off ends.
//
// Giving way goes through the existing steering: on any visit on which the
// ordinary sidestep finds no way round and the partner is what stands ahead,
// the yielder wants a heading off the line between the two, across the
// partner's own heading on the side the yielder already stands, for two cells
// of travel. The commit is untouched and refuses a held cell as always; no
// unit is moved, held or slowed, and no cell is shared.
//
// The hold-off: for standoffHold ticks from the settling the pair forms no
// new standoff, so the roles cannot flip, and the yielder gives way again
// whenever its partner boxes it in. A yielder that has stepped aside is not
// drawn back into the partner's front while the partner is still passing.
//
// Everything here is integer arithmetic on committed state, read and written
// in the unit's own visit in sweep order; it draws from neither random stream.

const (
	// standoffGap is how many ticks a count survives without a refusal by its
	// friend: a blocked mover whose proposal came to rest for a tick reads no
	// refusal on that tick.
	standoffGap = 4
	// standoffHold is how many ticks a settled pair keeps its roles.
	standoffHold = 90
	// standoffLook is how many cells of travel a heading must be free for to
	// give way along it: enough to take a footprint off its partner's line.
	standoffLook = 2
)

// standoffTurns are the steps, a sixteenth of a circle each, from the
// quarter turn across the partner's heading that a yielder tries in order:
// straight across, then on toward the partner's own heading (ahead of it),
// then back toward its flank.
var standoffTurns = [...]int32{0, 1, -1, 2, -2}

// standoffState is one mover's standoff bookkeeping, on its collision record.
// The zero value is a mover that counts nothing and gives way to no one.
type standoffState struct {
	// by is the friend whose refusals the present count is of, since the
	// tick the count began, and seen the latest tick a refusal by it was
	// read.
	by    pool.Handle
	since uint32
	seen  uint32
	// with is the other member of the settled pair, until the tick its
	// hold-off ends; side is the side the yielder gives way to, +1 left or
	// -1 right of the partner's heading, and zero for the member that does
	// not give way.
	with  pool.Handle
	until uint32
	side  int8
}

// noteStandoff counts the refusal the mover's last commit read and settles a
// standoff when it and the friend refusing it have refused each other for
// tr.Standoff ticks. It runs at the start of a steering visit; a mover whose
// last step was not refused by a friendly mover writes nothing.
func (s *System) noteStandoff(u *units.Unit, coll *CollisionState, tick uint32, tr Traffic) {
	if tr.Standoff == 0 || !coll.Blocked || coll.BlockerID <= 0 {
		return
	}
	other, ok := s.friendlyMover(u, coll.BlockerID)
	if !ok {
		return
	}
	by := pool.Handle(coll.BlockerID)
	st := &coll.standoff
	if st.by != by || tick-st.seen > standoffGap {
		st.by, st.since = by, tick
	}
	st.seen = tick
	if tick-st.since < tr.Standoff || st.with == by && tick < st.until {
		return
	}
	o := &other.standoff
	if o.by != u.Handle || tick-o.seen > standoffGap || o.seen-o.since < tr.Standoff {
		return
	}
	s.settleStandoff(u, coll, by, other, tick)
}

// settleStandoff chooses which member of the pair gives way and writes the
// pair on both records.
func (s *System) settleStandoff(a *units.Unit, ac *CollisionState, bh pool.Handle, bc *CollisionState, tick uint32) {
	b := s.world.Unit(bh)
	if b == nil {
		return
	}
	until := tick + standoffHold
	ac.standoff.with, ac.standoff.until, ac.standoff.side = bh, until, 0
	bc.standoff.with, bc.standoff.until, bc.standoff.side = a.Handle, until, 0
	first, fc, second, sc := a, ac, b, bc
	if !s.standoffYieldsFirst(a, b) {
		first, fc, second, sc = b, bc, a, ac
	}
	if side, ok := s.standoffCanYield(first, fc, sc); ok {
		fc.standoff.side = side
	} else if side, ok := s.standoffCanYield(second, sc, fc); ok {
		sc.standoff.side = side
	}
}

// standoffYieldsFirst reports whether a rather than b is the one to give
// way: the one farther from its goal, and of two as far, or of two without
// a goal, the higher handle.
func (s *System) standoffYieldsFirst(a, b *units.Unit) bool {
	da, oka := s.distSqToGoal(a)
	db, okb := s.distSqToGoal(b)
	if !oka {
		da = ^uint64(0)
	}
	if !okb {
		db = ^uint64(0)
	}
	if da != db {
		return da > db
	}
	return a.Handle > b.Handle
}

// standoffCanYield reports whether the mover u, whose partner stands at
// partner, has a way to give way along now, and on which side. A mover in
// the last stretch of its route does not steer there, and does not give way.
func (s *System) standoffCanYield(u *units.Unit, coll, partner *CollisionState) (int8, bool) {
	if !routeEndClear(handleRow(s.Routes, u.Handle), coll.X>>16, coll.Z>>16) {
		return 0, false
	}
	// The side of the partner's heading the yielder stands on: the opposite
	// of the side the partner would pass it on, and its left when it stands
	// dead ahead, so that the partner keeps right.
	prefer := -sideAwayFrom(partner, coll, partner.Heading)
	_, side, ok := s.standoffWay(nil, coll, s.ProfileFor(u.Handle), partner, prefer)
	return side, ok
}

// standoffWay is the heading a yielder gives way along: across the line from
// its partner to it, on the side prefer and then the other, the first along
// which its footprint could stand for standoffLook cells.
func (s *System) standoffWay(m *steerMemo, coll *CollisionState, profile Profile, partner *CollisionState, prefer int8) (uint16, int8, bool) {
	line := HeadingFromDelta(int64(coll.X)-int64(partner.X), int64(coll.Z)-int64(partner.Z))
	for _, side := range [2]int8{prefer, -prefer} {
		across := line + uint16(int32(side)*steerSteps*steerStep)
		for _, k := range standoffTurns {
			h := across - uint16(int32(side)*k*steerStep)
			if p := s.probeIn(m, coll, profile, h, standoffLook); p.free >= standoffLook {
				return h, side, true
			}
		}
	}
	return 0, 0, false
}

// standoffGiveWay is the heading a yielder wants on a visit on which the
// ordinary sidestep found no way round and occ is what stands ahead: the way
// it gives way along, while occ is its partner in a pair still held.
func (s *System) standoffGiveWay(m *steerMemo, u *units.Unit, coll *CollisionState, profile Profile, occ int, tick uint32) (uint16, bool) {
	st := &coll.standoff
	if st.side == 0 || occ <= 0 || st.with != pool.Handle(occ) || tick >= st.until {
		return 0, false
	}
	partner := handleRow(s.Collisions, pool.Handle(occ))
	// The partner's record names this mover too, or the pair has been
	// undone: the partner was forgotten or has settled with another unit.
	if partner == nil || partner.standoff.with != u.Handle || partner.standoff.until != st.until {
		return 0, false
	}
	h, _, ok := s.standoffWay(m, coll, profile, partner, st.side)
	return h, ok
}
