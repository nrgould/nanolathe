package relay

import "time"

// The relay follows the slowest seat (DESIGN_MULTIPLAYER §4.4 "Following the
// slowest seat", §16.5.2). A seat that cannot simulate at the room's speed
// would otherwise sit at the 30-tick lead bound for the rest of the battle:
// its commands land up to a second late, its client runs flat out in
// catch-up, and every other seat receives grants in the bursts of its
// acknowledgements. Instead the room's seal interval eases down to what that
// seat sustains and back up when it recovers. This is Nanolathe online
// policy in every gameplay mode, not a retail mechanic; it changes only when
// ticks are sealed, never what they compute.
const (
	// hostedPaceWindow is the span over which a seat's acknowledgement rate
	// and the growth of its lag are measured.
	hostedPaceWindow = time.Second
	// hostedPaceSamples holds more than one window of seals at speed 20.
	hostedPaceSamples = 128
	// hostedPaceGrowth is the lag growth, in ticks over one window, that
	// marks a seat as falling behind; the growth must also be present in
	// both halves of the window, so one late burst of acknowledgements from
	// a jittery connection is not mistaken for a slow machine.
	hostedPaceGrowth = 3
	// hostedPacePersist is how long a seat must keep falling behind before
	// the room slows: a burst of late acknowledgements passes within it.
	hostedPacePersist = time.Second / 5
	// hostedPaceKeepUp is the share of the seal rate, in percent, below
	// which a seat's acknowledgement rate is not keeping up.
	hostedPaceKeepUp = 95
	// hostedPaceCut is the share of the slow seat's measured
	// acknowledgement rate, in percent, the room drops to, so the backlog
	// it built drains.
	hostedPaceCut = 92
	// hostedPaceStep and hostedPaceRise: while no followed seat's lag is
	// growing or draining, the rate rises by hostedPaceRise per mille of the
	// speed's rate every step, 5% of it a second, until it is the speed's
	// own again.
	hostedPaceStep = time.Second / 4
	hostedPaceRise = 12
	// hostedPaceAbove is how far, in ticks, a seat the room has slowed for
	// may rise above the lag it kept up with before it counts as falling
	// behind again; hostedPaceHeld is the share of the seal rate, in
	// percent, below which such a seat, or one holding the room at the
	// lead bound, is not keeping up.
	hostedPaceAbove = 3
	hostedPaceHeld  = 99
	// hostedPaceDrain is the lag shrink over one window, in ticks, that
	// marks a seat as still draining a backlog; the rate holds until it has.
	hostedPaceDrain = 2
)

// hostedPaceSample is the room's state at one seal.
type hostedPaceSample struct {
	at     time.Time
	sealed uint32
	rate   int64  // the controller's rate at this seal
	follow uint16 // slots followed: playing, and result not final
	acked  [HostedMaxSeats]uint32
}

// hostedPace is the room loop's seal-rate controller. It has no goroutine and
// no clock: the loop reports each seal with its time and the progress table,
// and reads interval. Its rate is per mille of the speed's own; while every
// followed seat keeps up it stays 1000 and interval is exactly
// hostedTickInterval(speed), so the loop's phase-keeping is untouched.
type hostedPace struct {
	nominal time.Duration
	rate    int64 // per mille of the speed's rate
	samples [hostedPaceSamples]hostedPaceSample
	n, next int       // samples held, and the ring index the next one takes
	cut     time.Time // the last slowdown; windows start no earlier
	behind  time.Time // since when a seat has been falling behind, or zero
	stepped time.Time // the last rise
	// base is, per slot the room has slowed for, the lag that seat had
	// while it kept up, as a delay so it converts to ticks at any rate;
	// zero for a seat never followed. draining marks the slots whose lag
	// has not yet fallen back to it since the last slowdown.
	base     [HostedMaxSeats]time.Duration
	draining uint16
	slowdown int // slowdowns since the last reset, for tests
}

// reset starts following at speed, as at a room speed change: the rate is
// the speed's own and no earlier measurement carries over.
func (c *hostedPace) reset(speed uint8) {
	*c = hostedPace{nominal: hostedTickInterval(speed), rate: 1000}
}

// interval is the seal interval the room uses now.
func (c *hostedPace) interval() time.Duration {
	if c.rate >= 1000 {
		return c.nominal
	}
	return time.Duration(int64(c.nominal) * 1000 / c.rate)
}

// seal records the room's state just after sealing tick at now and updates
// the rate. Slots that have left, or whose result is final, are not followed.
func (c *hostedPace) seal(now time.Time, tick uint32, p *hostedProgress) {
	s := hostedPaceSample{at: now, sealed: tick, rate: c.rate}
	for slot := range p.n {
		if p.active[slot] && !p.final[slot] {
			s.follow |= 1 << slot
			s.acked[slot] = p.acked[slot]
		}
	}
	c.samples[c.next] = s
	c.next = (c.next + 1) % hostedPaceSamples
	c.n = min(c.n+1, hostedPaceSamples)
	c.decide(now)
}

// at returns the newest sample at least age old and no older than the last
// slowdown, if any.
func (c *hostedPace) at(now time.Time, age time.Duration) (*hostedPaceSample, bool) {
	for i := 1; i <= c.n; i++ {
		s := &c.samples[(c.next-i+hostedPaceSamples)%hostedPaceSamples]
		if s.at.Before(c.cut) {
			return nil, false
		}
		if now.Sub(s.at) >= age {
			return s, true
		}
	}
	return nil, false
}

func (c *hostedPace) decide(now time.Time) {
	cur := &c.samples[(c.next-1+hostedPaceSamples)%hostedPaceSamples]
	for slot := range HostedMaxSeats {
		if cur.follow&(1<<slot) == 0 {
			c.base[slot] = 0
			c.draining &^= 1 << slot
		}
	}
	old, ok := c.at(now, hostedPaceWindow)
	if !ok {
		return
	}
	mid, _ := c.at(now, hostedPaceWindow/2)
	recent, _ := c.at(now, hostedPacePersist)
	elapsed := int64(cur.at.Sub(old.at))
	follow := old.follow & mid.follow & cur.follow
	slow, steady := c.rate, true
	var base [HostedMaxSeats]time.Duration
	for slot := range HostedMaxSeats {
		// A seat is judged once it has acknowledged: before that its lag
		// is still rising to its round trip, which is not falling behind.
		bit := uint16(1) << slot
		if follow&bit == 0 || old.acked[slot] == 0 {
			continue
		}
		lagOld := int64(old.sealed) - int64(old.acked[slot])
		lagMid := int64(mid.sealed) - int64(mid.acked[slot])
		lagCur := int64(cur.sealed) - int64(cur.acked[slot])
		growth := lagCur - lagOld
		// The seat's base lag in ticks at the current rate.
		baseLag := int64(c.base[slot]) * c.rate / (int64(c.nominal) * 1000)
		if lagCur <= baseLag+1 {
			c.draining &^= bit
		}
		if growth > 1 || growth <= -hostedPaceDrain || c.draining&bit != 0 {
			steady = false
		}
		acks := int64(cur.acked[slot]) - int64(old.acked[slot])
		if acks <= 0 || cur.acked[slot] == recent.acked[slot] {
			// No rate to follow: the lead bound and the progress
			// deadline govern a seat that has stopped. A seat silent
			// for hostedPacePersist is stopped, not slow: a link outage
			// on a fast machine looks like that, and its
			// acknowledgements return in one burst, while a slow
			// machine acknowledges steadily at a lower rate. The span
			// is the persistence span, so no outage of any length can
			// keep a seat falling behind for long enough to slow the
			// room.
			continue
		}
		// The seat's acknowledgement rate, per mille of the speed's rate.
		acked := acks * int64(c.nominal) * 1000 / elapsed
		// A seat falls behind when it acknowledges below the seal rate and
		// its lag grows through the whole window, or has grown past the
		// lag it kept up with when the room last slowed for it, or holds
		// the room at the lead bound. Lag size alone never decides: a
		// distant seat that keeps up has a large lag that does not grow.
		growing := growth >= hostedPaceGrowth && lagMid > lagOld && lagCur > lagMid && acked*100 < c.rate*hostedPaceKeepUp
		above := c.base[slot] != 0 && lagCur >= baseLag+hostedPaceAbove && acked*100 < c.rate*hostedPaceHeld
		bound := lagCur >= hostedMaxAhead && acked*100 < c.rate*hostedPaceHeld
		if !growing && !above && !bound {
			continue
		}
		// A little under this seat's rate, so its backlog drains.
		slow = min(slow, max(1, acked*hostedPaceCut/100))
		// Its lag at the window's start, before this growth, as a delay.
		base[slot] = time.Duration(lagOld * int64(c.nominal) * 1000 / old.rate)
	}
	if slow >= c.rate {
		c.behind = time.Time{}
	} else if c.behind.IsZero() {
		c.behind = now
	}
	switch {
	case slow < c.rate && now.Sub(c.behind) >= hostedPacePersist:
		c.rate, c.cut, c.stepped, c.behind = slow, now, now, time.Time{}
		c.slowdown++
		for slot, d := range base {
			if d != 0 {
				if c.base[slot] == 0 || d < c.base[slot] {
					c.base[slot] = d
				}
				c.draining |= 1 << slot
			}
		}
	case steady && c.rate < 1000 && now.Sub(c.stepped) >= hostedPaceStep:
		c.rate = min(1000, c.rate+hostedPaceRise)
		c.stepped = now
	}
}

// hostedNextPhase is the time the room records for a seal at now when the
// previous one was at last: it keeps the seal phase when the timer wakes
// late, so wake-up delay does not accumulate into sealing slower than the
// interval, and restarts the phase without a burst after a longer gap, such
// as a wait at the lead bound (§16.5.2).
func hostedNextPhase(last, now time.Time, interval time.Duration) time.Time {
	if next := last.Add(interval); !last.IsZero() && now.Sub(next) < interval {
		return next
	}
	return now
}
