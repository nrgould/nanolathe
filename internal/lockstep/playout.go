package lockstep

import "time"

// These are provisional host pacing limits, never inputs to a tick
// (DESIGN_MULTIPLAYER §16.5.2). The normal interval is the window host's own
// step period, so a grant due on a host step is never missed by rounding.
const (
	pacedReceiveLimit      = 32
	playoutInterval        = time.Second / 30
	playoutCatchupInterval = (time.Second + 32) / 33
	// Host steps land on display refreshes: on a 75 Hz display they alternate
	// 26.7 and 40 ms apart, and a window updating at 20 Hz takes two steps at
	// one instant. Lateness up to two normal intervals is that quantization,
	// not a stall, so it is retained; at most three catch-up deadlines then
	// fit in it at normal speed, and proportionally more when the room runs
	// faster (DESIGN_MULTIPLAYER §4.4).
	playoutLateness   = 2 * playoutInterval
	playoutBurstLimit = int(playoutLateness/playoutCatchupInterval) + 1 // at normal speed
	// playoutPumpBudget is the host time after which one pump starts no
	// further tick: one host step. A machine that keeps the room's pace runs
	// its due ticks well inside it, a catch-up burst included; one that
	// cannot returns to its host after the tick that crosses it.
	playoutPumpBudget = playoutInterval
	// playoutNormalSpeed is retail's speed 10 on its 1..20 scale [01 §4.3].
	playoutNormalSpeed = 10
	// The relay may seal below the room's speed while it follows a slow
	// seat (DESIGN_MULTIPLAYER §4.4). The client then releases at the
	// arrival interval it observes over playoutObserveWindow, once that is
	// more than playoutFollowSlack per mille slower than the room's; host
	// steps quantize arrivals by up to one step, so a smaller difference is
	// not distinguishable from a room at speed and is ignored.
	playoutObserveWindow = 2 * time.Second
	playoutFollowSlack   = 30
)

// playoutIntervals are the normal and catch-up tick periods at speed: the
// speed-10 periods scaled by 10/speed. A speed outside 1..20 is normal.
func playoutIntervals(speed uint8) (normal, catchup time.Duration) {
	if speed < 1 || speed > 20 {
		speed = playoutNormalSpeed
	}
	return playoutInterval * playoutNormalSpeed / time.Duration(speed),
		playoutCatchupInterval * playoutNormalSpeed / time.Duration(speed)
}

// playoutClock is used only by the host caller. Injecting now lets tests move
// monotonic host time without waiting or putting a clock in the simulation.
type playoutClock struct {
	now       func() time.Time
	next      time.Time
	running   bool
	waiting   bool
	waitSince time.Time
	// speed is the room's game speed the grants are played at, 1..20; zero
	// means normal. Only the host caller sets it, from the relay's note.
	speed uint8
	// Arrival observation: grants counted since since, the depth left
	// after the previous call, the speed being observed, and the observed
	// arrival interval when it is the one releases follow, else zero.
	since    time.Time
	arrived  int
	held     int
	observed uint8
	follow   time.Duration
}

// observe counts the grants that arrived since the previous call and, once a
// window has passed, the interval releases follow: the observed arrival
// interval when the relay seals clearly slower than the room's speed, never
// faster than it.
func (p *playoutClock) observe(now time.Time, depth int, normal time.Duration) {
	if p.observed != p.speed || p.since.IsZero() {
		p.observed, p.since, p.arrived, p.follow = p.speed, now, 0, 0
	} else if depth > p.held {
		p.arrived += depth - p.held
	}
	p.held = depth
	if elapsed := now.Sub(p.since); elapsed >= playoutObserveWindow {
		p.follow = 0
		if p.arrived > 0 {
			if every := elapsed / time.Duration(p.arrived); every*1000 > normal*(1000+playoutFollowSlack) {
				// Err slow: a backlog drains at the catch-up interval, an
				// underrun stops for a refill.
				p.follow = every + every/50
			}
		}
		p.since, p.arrived = now, 0
	}
}

// due reports how many of depth received grants to run now. The window host
// calls Pump once per 30 Hz host step, and those steps land on display
// refreshes rather than on exact deadlines, so one call may owe several ticks.
func (p *playoutClock) due(depth int) (n int) {
	now := p.now()
	normal, catchup := playoutIntervals(p.speed)
	burstLimit := int(playoutLateness/catchup) + 1
	p.observe(now, depth, normal)
	defer func() { p.held -= n }()
	if !p.running {
		// Keep one granted tick behind the first execution, at entry and
		// after an underrun. While running, that reserve may absorb jitter.
		if depth == 0 {
			p.waiting = false
			return 0
		}
		if depth == 1 {
			if !p.waiting {
				p.waiting, p.waitSince = true, now
			}
			// A peer's terminal ACK stops further grants. A lone final grant
			// must still run, so reserve refill may wait only two intervals.
			if now.Sub(p.waitSince) < 2*normal {
				return 0
			}
		}
		p.running, p.waiting, p.next = true, false, now
	}
	// Preserve phase across host-step quantization, but never bank a long
	// stall as a burst of owed simulation work: lateness beyond that
	// quantization is discarded.
	if now.Sub(p.next) > playoutLateness {
		p.next = now.Add(-playoutLateness)
	}
	n = 0
	for n < burstLimit && !now.Before(p.next) {
		if n == depth {
			p.running = false
			break
		}
		// Excess backlog drains at no more than 33 Hz. Steady releases
		// follow a relay that seals below the room's speed.
		interval := max(normal, p.follow)
		if depth-n > 2 {
			interval = catchup
		}
		p.next = p.next.Add(interval)
		n++
	}
	return n
}

// postpone takes back k ticks that due reported and the pump left unrun at its
// budget. Their grants are still buffered and their deadlines are owed again,
// within the lateness the next call retains.
func (p *playoutClock) postpone(k int) {
	_, catchup := playoutIntervals(p.speed)
	p.next = p.next.Add(-time.Duration(k) * catchup)
	p.running = true
	p.held += k
}
