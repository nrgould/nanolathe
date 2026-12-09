package path

import (
	"slices"

	"github.com/nanolathe-gg/nanolathe/internal/pool"
)

// Nanolathe Modern parallel path batches (docs/DESIGN_MOVEMENT_PATH.md
// "Modern parallel path batches"; docs/INVARIANTS.md I1 "Parallel simulation
// exception").
//
// The retail scheduler holds one search at a time: a request is admitted, its
// search runs in 100-pop slices until it publishes, and only then is the next
// request polled [04 R-PATH-01 §6]. Under the Modern rule set the scheduler
// instead latches up to a fixed number of admitted searches and expands them
// together, in one round a call. A round is fixed before it starts — which
// searches, in admission order, and how many pops each may take — and is a
// function of simulation state alone. The call admits and plans the round;
// a session holds it (HoldRound) and runs it after the tick's last writer,
// beside frame publication (StartRound), and joins and settles it before the
// tick ends (FinishRound). The searches of a round expand concurrently, each
// on its own storage, against inputs nothing writes until the round has
// joined; the simulation goroutine then charges every search's work and
// publishes the finished ones in admission order. Which goroutine ran which
// search, and how many ran at once, cannot reach anything the scheduler
// computes.

// batchProvider is the optional boundary of Modern parallel path batches. A
// provider that does not implement it, or answers zero, keeps the retail
// single-request scheduler [04 R-PATH-01 §6].
type batchProvider interface {
	// PathBatch is asked once per scheduler call. searches > 0 selects the
	// batch scheduler: at most that many admitted searches are latched at
	// once, and no search expands more than pops pops in one call.
	PathBatch() (searches int, pops int32)
	// OpenBatch readies a latched request's search on the simulation
	// goroutine: request opening when it has no open search, nothing when
	// it has. slot is the batch place the request holds, stable while it is
	// latched. It returns the search a round may resume, or nil with the
	// finished result of a request that ended while opening; the WorkResult
	// carries the work to charge either way. A search whose setup ray it
	// deferred (SetupPending) takes part in the next round whatever its
	// budget, and the round runs the ray.
	OpenBatch(r Request, scale int32, slot int) (Search, WorkResult)
	// SettleBatch takes, on the simulation goroutine and in admission order,
	// what one round's resume of the request's search reported. It answers
	// what the scheduler charges and publishes, as a SearchFunc slice does.
	SettleBatch(r Request, scale int32, slot int, slice BatchSlice) WorkResult
}

// BatchSlice is one search's part of a round: the route, status and finish
// its resume reported and the work it did (heap pops and kernel probes).
// SetUp marks a round that ran the search's deferred setup ray, whose steps
// and notification SetupSteps and Notified carry.
type BatchSlice struct {
	Points     []Point
	Status     Status
	Done       bool
	Pops       int
	SetUp      bool
	SetupSteps int
	Notified   Status
}

// latchedSearch is one admitted request of a Modern batch.
type latchedSearch struct {
	req    Request
	player int
	scale  int32
	// slot is the request's batch place, the lowest free one at admission.
	// Movement keys per-search storage by it.
	slot int
	// spent counts the pops expanded in the current call. It is reset at the
	// start of every call, so it carries nothing between ticks.
	spent int32
	// budget is the pops the search was handed for the coming round, and
	// fromParked the part of it drawn from its player's parked work. Both are
	// set while a round is planned and cleared when it has run, so they are
	// zero between calls.
	budget, fromParked int32
	// pending marks a search whose setup ray its opening deferred to the
	// next round (SetupPending). It is false between calls.
	pending bool
}

// latchedPlayer reports whether player owns a latched search.
func (s *Scheduler) latchedPlayer(player int) bool {
	for i := range s.latched {
		if s.latched[i].player == player {
			return true
		}
	}
	return false
}

// latchedIndex is the place of unit's latched search, or -1.
func (s *Scheduler) latchedIndex(unit pool.Handle) int {
	for i := range s.latched {
		if s.latched[i].req.Unit == unit {
			return i
		}
	}
	return -1
}

// removeLatched removes the latched search at i, keeping the order of the
// rest. A budget it was handed for a round that has not run goes back to the
// round, so a later search may be handed it.
func (s *Scheduler) removeLatched(i int) {
	if m := s.latched[i]; m.budget > 0 {
		s.round.pool -= m.budget - m.fromParked
		s.round.parked[m.player] -= m.fromParked
	}
	s.latched = append(s.latched[:i], s.latched[i+1:]...)
}

// freeSlot is the lowest batch place no latched search holds.
func (s *Scheduler) freeSlot() int {
	for slot := 0; ; slot++ {
		held := false
		for i := range s.latched {
			if s.latched[i].slot == slot {
				held = true
				break
			}
		}
		if !held {
			return slot
		}
	}
}

// recordBatchTrace keeps the opt-in diagnostic copy of one batch result.
func (s *Scheduler) recordBatchTrace(req Request, work WorkResult, tick uint32) {
	if !s.traceEnabled {
		return
	}
	goal := DescribeGoal(req.Goal)
	s.recordTrace(Trace{Request: RequestTrace{Unit: req.Unit, Player: req.Player, Start: req.Start, Goal: goal, Activation: req.Activation}, Goal: goal, Points: append([]Point(nil), work.Points...), Status: work.Status, Done: work.Done, Tick: tick})
}

// batchRounds is the most rounds one scheduler call runs. Each round ends in
// a join that waits for its longest search, so fewer rounds keep more of the
// helpers busy; a second round fills the places the first freed, which keeps
// requests from waiting a tick longer when many come due together. It is a
// constant of the batch scheduler, never anything of the host
// (docs/DESIGN_MOVEMENT_PATH.md "Modern parallel path batches").
const batchRounds = 2

// heldRound is what one Modern batch call keeps from the call that planned
// its first round until FinishRound has settled its last.
type heldRound struct {
	// armed marks a planned round FinishRound has not yet settled, and
	// started one StartRound has opened and handed to the helpers.
	armed, started bool
	tick           uint32
	bp             batchProvider
	// The call's admission inputs, and total the work it has left, for the
	// rounds after the first.
	maxSearches int
	popCap      int32
	total       int32
	bound       workBoundProvider
	sweepStop   bool
}

// tickBatch is one scheduler call under Modern parallel path batches, after
// the call's shares have been added and total is the call's work. Polling,
// its charges, the idle-run batching and the bounded-work stop are retail's
// admission loop; what differs is that admission does not wait for the
// latched searches to finish, and that the latched searches expand together
// in one round a call.
//
// The call first hands the searches already latched their budgets, then
// fills the free places, then hands the searches it admitted theirs from
// what is left. That fixes the round. Unless the scheduler's owner held it
// (HoldRound), the call then runs and settles it; a held round runs when
// the owner starts it and is settled when the owner finishes it. A place a
// search frees in the round is filled by the next call.
func (s *Scheduler) tickBatch(tick uint32, bp batchProvider, maxSearches int, popCap int32, total int32, bound workBoundProvider, sweepStop bool, hold bool) {
	// A request the retail scheduler latched before a switch to a batching
	// set becomes the first latched search; nothing it did is repeated.
	if s.active != nil {
		slot := s.freeSlot()
		s.latched = append(s.latched, latchedSearch{})
		copy(s.latched[1:], s.latched)
		s.latched[0] = latchedSearch{req: *s.active, player: s.activePlayer, scale: s.activeScale, slot: slot}
		s.active = nil
	}
	for i := range s.latched {
		s.latched[i].spent = 0
	}
	s.held = heldRound{tick: tick, bp: bp, maxSearches: maxSearches, popCap: popCap, total: total, bound: bound, sweepStop: sweepStop}
	s.planRound()
	if !hold {
		s.FinishRound()
	}
}

// planRound fixes the call's next round. The searches already latched are
// handed their budgets before anything is polled, as the retail loop
// continues its active search before it polls [04 R-PATH-01 §6]: the
// admission loop sees only what they leave of the total. The searches
// admitted then are handed theirs from what is left.
func (s *Scheduler) planRound() {
	h := &s.held
	s.round.reset()
	s.planBatch(h.popCap, h.total)
	if reserved := s.round.pool; h.total-reserved > 0 && len(s.latched) < h.maxSearches {
		h.total = s.admitBatch(h.tick, h.bp, h.maxSearches, h.total-reserved, h.bound, h.sweepStop) + reserved
	}
	s.planBatch(h.popCap, h.total)
	h.armed, h.started = true, false
}

// HoldRound asks the scheduler's next call to leave its Modern batch round
// to the caller, who must finish it (FinishRound) before anything else of the
// simulation runs: a session holds it to run beside frame publication. Under
// the retail scheduler the call plans no round, and there is nothing to
// finish.
func (s *Scheduler) HoldRound() {
	if s != nil {
		s.hold = true
	}
}

// RoundHeld reports whether a planned batch round awaits FinishRound.
func (s *Scheduler) RoundHeld() bool { return s != nil && s.held.armed }

// StartRound opens a held round's members on the calling goroutine — the
// simulation goroutine — and hands the round to the idle helpers, which
// expand it while the caller goes on. Until FinishRound returns, the caller
// may only read simulation state: the searches read it. Nothing is handed out
// on a host with one processor, and FinishRound then runs every search.
func (s *Scheduler) StartRound() {
	if s == nil || !s.held.armed || s.held.started {
		return
	}
	s.openRound()
	s.held.started = true
	// Every search may go to a helper: the caller is busy with publication.
	s.round.start(len(s.round.items))
}

// FinishRound joins a held round — the calling goroutine expands whatever no
// helper has taken, then waits for the helpers — and settles it on the
// calling goroutine in admission order: work charged, finished routes
// published. A round that was never started is opened and run here. What a
// swept player's searches did not spend is then credited as polls, as the
// retail loop credits it at the stop (docs/DESIGN_MOVEMENT_PATH.md "Modern
// bounded path work"). Without a held round it does nothing.
func (s *Scheduler) FinishRound() {
	if s == nil {
		return
	}
	// A hold no call took (the tick never reached the scheduler) lapses.
	s.hold = false
	if !s.held.armed {
		return
	}
	// The first round may have run beside publication; the rest of the
	// call's rounds run here, each planned from what the one before left.
	for rounds := 1; s.joinRound() && rounds < batchRounds; rounds++ {
		s.planRound()
	}
	s.held = heldRound{}
	for p := range s.parked {
		s.serviceCount[p] += s.parked[p]
		s.parked[p] = 0
	}
}

// joinRound runs the call's planned round to its end on the calling
// goroutine — opening it first unless StartRound did, expanding whatever no
// helper has taken and waiting for the helpers — and settles it. It reports
// whether the round had any member.
func (s *Scheduler) joinRound() bool {
	if !s.held.started {
		s.openRound()
		s.held.started = true
		// The caller takes part, so one search fewer goes to a helper.
		s.round.start(len(s.round.items) - 1)
	}
	s.round.join()
	s.held.armed = false
	ran := len(s.round.units) > 0
	s.settleRound(s.held.tick, s.held.bp)
	return ran
}

// chargeBatch charges a batched search's work to its player: first from what
// the player's swept polling parked this call, then from its accumulator
// and the call's total, which may go below zero as a retail continuation's
// does [04 R-PATH-01 §6].
func (s *Scheduler) chargeBatch(player int, charge int32) {
	if charge <= 0 {
		return
	}
	from := min(charge, s.parked[player])
	s.parked[player] -= from
	s.accumulator[player] -= charge - from
	s.held.total -= charge - from
}

// planBatch hands the round's budgets to the latched searches that have none
// yet, in admission order.
//
// Every latched search continues on the call's combined total whatever its
// player's balance, as the retail scheduler's one active search does, and is
// charged to its own player [04 R-PATH-01 §6]; positive credit is required
// only to admit a request. A player's searches may also spend the work its
// swept polling parked this call, which no other player's search may. No
// search takes more than it has left of the call's per-search pops, and a
// round never hands out more than the call has left. Work is handed out in
// whole retail slices: the retail loop runs a 100-pop slice while any work
// remains [04 R-PATH-01 §6]. A search left without budget waits for the
// next call.
func (s *Scheduler) planBatch(popCap int32, total int32) {
	round := &s.round
	for i := range s.latched {
		m := &s.latched[i]
		if m.budget > 0 || m.spent >= popCap {
			continue
		}
		p := m.player
		left := max(total-round.pool, 0) + s.parked[p] - round.parked[p]
		budget := min(popCap-m.spent, (left+popsPerRequest-1)/popsPerRequest*popsPerRequest)
		if budget <= 0 {
			continue
		}
		fromParked := max(min(budget, s.parked[p]-round.parked[p]), 0)
		round.parked[p] += fromParked
		round.pool += budget - fromParked
		m.budget, m.fromParked = budget, fromParked
	}
}

// admitBatch polls for requests while the batch has a free place and work
// remains, opening each admitted request's search on the simulation
// goroutine in admission order. Every charge is the retail admission loop's:
// one per poll, and 100 plus the setup steps per admission
// [04 R-PATH-01 §6]. A request that finishes while opening publishes at once,
// as a retail admission does. A search whose setup ray its opening deferred
// is charged that setup, and published if it finishes there, when the round
// that walks the ray settles.
func (s *Scheduler) admitBatch(tick uint32, bp batchProvider, maxSearches int, total int32, bound workBoundProvider, sweepStop bool) int32 {
	for total > 0 && len(s.latched) < maxSearches {
		if idle, ok := s.provider.(idleCandidateProvider); ok {
			total = s.skipIdleRounds(idle, bound, total)
			if total <= 0 {
				break
			}
		}
		player := s.nextPlayer()
		if player < 0 {
			break
		}
		if !s.provider.Eligible(player) {
			s.accumulator[player] = 0
			continue
		}
		req, poll := s.provider.Poll(player)
		s.serviceCount[player]++ // every visited candidate consumes one poll [04 R-PATH-01 §6]
		s.accumulator[player]--
		total--
		if sweepStop {
			// Nanolathe Modern bounded path work, as the retail loop applies
			// it: the player is polled no more this call and the rest of its
			// work leaves the total. In a batch that rest is parked rather
			// than credited at once — the player's latched searches may still
			// spend it this call — and what is left is credited as polls when
			// the call ends.
			if poll == PollRequest {
				s.sweepPolls[player] = 0
			} else if s.sweepPolls[player]++; s.accumulator[player] > 0 && s.swept(bound, player) {
				s.parked[player] += s.accumulator[player]
				total -= s.accumulator[player]
				s.accumulator[player] = 0
				continue
			}
		}
		if poll != PollRequest || s.accumulator[player] < 0 {
			continue
		}
		// A unit has one search. A request admitted for a unit whose earlier
		// request is still latched replaces it, as a cancellation followed by
		// an admission would; movement keeps the open search when the goal
		// and activation are unchanged.
		if i := s.latchedIndex(req.Unit); i >= 0 {
			s.removeLatched(i)
		}
		scale := s.ScaleFor(uint8(player))
		slot := s.freeSlot()
		search, work := bp.OpenBatch(req, scale, slot)
		charge := int32(100 + work.SetupSteps + work.Pops)
		s.accumulator[player] -= charge
		total -= charge
		if work.Done || search == nil {
			work.Done = true
			s.recordBatchTrace(req, work, tick)
			if s.publish != nil {
				s.publish(req, work.Points, work.Status)
			}
			continue
		}
		s.recordBatchTrace(req, work, tick)
		s.latched = append(s.latched, latchedSearch{req: req, player: player, scale: scale, slot: slot, pending: search.SetupPending()})
	}
	return total
}

// openRound names the round's members, opens (or finds) their searches on
// the simulation goroutine in admission order and adds them to the round. A
// member is every latched search that was handed a budget, and every one
// whose setup ray is still deferred, whatever its budget, so no call ends
// with a setup pending.
//
// The members are named by unit before anything is opened or published, and
// each is looked up again before it is touched: a publication that cancelled
// a member's request leaves nothing of it to resume or settle.
func (s *Scheduler) openRound() {
	round := &s.round
	round.units = round.units[:0]
	round.items = round.items[:0]
	for i := range s.latched {
		if s.latched[i].budget > 0 || s.latched[i].pending {
			round.units = append(round.units, s.latched[i].req.Unit)
		}
	}
	bp, tick := s.held.bp, s.held.tick
	// A search that has to be set up again — its storage was dropped while
	// it was latched — is opened again here, and its setup ray runs in the
	// round and is charged at its settlement, as a retail continuation
	// charges a setup.
	for _, unit := range round.units {
		i := s.latchedIndex(unit)
		if i < 0 || s.latched[i].budget <= 0 && !s.latched[i].pending {
			continue
		}
		m := s.latched[i]
		search, work := bp.OpenBatch(m.req, m.scale, m.slot)
		s.chargeBatch(m.player, int32(work.SetupSteps+work.Pops))
		if work.Done || search == nil {
			work.Done = true
			s.removeLatched(i)
			s.recordBatchTrace(m.req, work, tick)
			if s.publish != nil {
				s.publish(m.req, work.Points, work.Status)
			}
			continue
		}
		round.add(unit, search, int(m.budget))
	}
	// A publication while opening may have cancelled a member opened before
	// it, and cancellation drops the member's search: it is not resumed.
	round.items = slices.DeleteFunc(round.items, func(it batchItem) bool { return s.latchedIndex(it.unit) < 0 })
}

// settleRound settles a joined round on the simulation goroutine, in
// admission order: each search's work is charged and a finished one is
// published.
func (s *Scheduler) settleRound(tick uint32, bp batchProvider) {
	round := &s.round
	for i := range s.latched {
		s.latched[i].budget, s.latched[i].fromParked = 0, 0
	}
	for k := range round.items {
		it := &round.items[k]
		i := s.latchedIndex(it.unit)
		if i < 0 {
			continue
		}
		m := s.latched[i]
		s.latched[i].pending = false
		work := bp.SettleBatch(m.req, m.scale, m.slot, BatchSlice{Points: it.points, Status: it.status, Done: it.done, Pops: it.pops, SetUp: it.pending, SetupSteps: it.setup, Notified: it.notified})
		s.chargeBatch(m.player, int32(work.SetupSteps+work.Pops))
		s.latched[i].spent += int32(it.pops)
		s.recordBatchTrace(m.req, work, tick)
		if work.Done {
			s.removeLatched(i)
			if s.publish != nil {
				s.publish(m.req, work.Points, work.Status)
			}
		}
	}
	round.release()
}
