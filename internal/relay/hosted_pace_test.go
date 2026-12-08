package relay

import (
	"fmt"
	"math/rand/v2"
	"testing"
	"time"
)

// paceSeat is a simulated playing seat: a link with a round trip and
// acknowledgement jitter, and a machine that simulates capacity(t) per mille
// of the room's nominal rate. Its client releases grants as the paced driver
// does, one tick of reserve behind arrival, at the room speed's interval or
// the catch-up interval with a backlog (§16.5.2), and no faster than its
// machine allows.
type paceSeat struct {
	rtt, jitter time.Duration
	capacity    func(t time.Duration) int
	// outage is a span in which the seat's link delivers nothing: an
	// acknowledgement due inside it arrives at its end.
	outage [2]time.Duration

	exec, lastAck time.Duration
	acks          []paceAck
	excess        time.Duration // the newest grant's wait beyond a keeping-up seat's
}

type paceAck struct {
	tick uint32
	at   time.Duration
}

// paceRun is one simulated room, stepped in whole milliseconds of injected
// time, with the room loop's arm and seal rules and its controller.
type paceRun struct {
	speed   uint8
	seats   []*paceSeat
	rng     *rand.Rand
	pace    hostedPace
	prog    hostedProgress
	tick    uint32
	last    time.Duration // the phase of the last seal
	readyAt time.Duration // -1 when no seal is armed
	seals   []time.Duration
	bound   []time.Duration // times a seal waited at the lead bound
	excess  []time.Duration // per tick, the worst seat's excess wait
}

func newPaceRun(speed uint8, seed uint64, seats ...*paceSeat) *paceRun {
	r := &paceRun{speed: speed, seats: seats, rng: rand.New(rand.NewPCG(seed, 1)), readyAt: -1}
	r.pace.reset(speed)
	r.prog.n = len(seats)
	for s := range seats {
		r.prog.active[s] = true
	}
	return r
}

var paceEpoch = time.Unix(1000, 0)

func (r *paceRun) arm(now time.Duration) {
	if r.readyAt >= 0 {
		return
	}
	low, _ := r.prog.slowest()
	if r.tick-low >= hostedMaxAhead {
		r.bound = append(r.bound, now)
		return
	}
	at := r.last + r.pace.interval()
	if r.tick == 0 {
		at = now
	}
	r.readyAt = max(now, at)
}

func (r *paceRun) sealNow(now time.Duration) {
	r.readyAt = -1
	r.tick++
	r.last = hostedNextPhase(paceEpoch.Add(r.last), paceEpoch.Add(now), r.pace.interval()).Sub(paceEpoch)
	r.seals = append(r.seals, now)
	r.pace.seal(paceEpoch.Add(now), r.tick, &r.prog)
	normal := hostedTickInterval(r.speed)
	catchup := normal * 30 / 33
	worst := time.Duration(0)
	for _, s := range r.seats {
		arrive := now + s.rtt/2
		ready := arrive + normal // one tick of reserve
		step := normal
		if ready < s.exec-2*normal {
			step = catchup
		}
		if c := s.capacity(s.exec); c > 0 {
			step = max(step, normal*1000/time.Duration(c))
		}
		s.exec = max(ready, s.exec+step)
		s.excess = s.exec - ready
		worst = max(worst, s.excess)
		at := s.exec + s.rtt/2
		if s.jitter > 0 {
			at += time.Duration(r.rng.Int64N(int64(s.jitter)))
		}
		if at >= s.outage[0] && at < s.outage[1] {
			at = s.outage[1]
		}
		s.lastAck = max(s.lastAck, at) // one ordered stream
		s.acks = append(s.acks, paceAck{r.tick, s.lastAck})
	}
	r.excess = append(r.excess, worst)
}

func (r *paceRun) run(until time.Duration) {
	for now := time.Duration(0); now <= until; now += time.Millisecond {
		for i, s := range r.seats {
			for len(s.acks) > 0 && s.acks[0].at <= now {
				r.prog.acked[i] = s.acks[0].tick
				s.acks = s.acks[1:]
			}
		}
		r.arm(now)
		if r.readyAt >= 0 && now >= r.readyAt {
			r.sealNow(now)
			r.arm(now)
		}
	}
}

// rate is the seals per second over [from, to).
func (r *paceRun) rate(from, to time.Duration) float64 {
	n := 0
	for _, at := range r.seals {
		if at >= from && at < to {
			n++
		}
	}
	return float64(n) / (to - from).Seconds()
}

func (r *paceRun) boundAfter(from time.Duration) int {
	n := 0
	for _, at := range r.bound {
		if at >= from {
			n++
		}
	}
	return n
}

func constant(permille int) func(time.Duration) int {
	return func(time.Duration) int { return permille }
}

func nominalRate(speed uint8) float64 {
	return float64(time.Second) / float64(hostedTickInterval(speed))
}

// Every seat that can keep up, near or distant, with jittered
// acknowledgements, leaves the interval at the speed's own.
func TestHostedPaceInertWhileEverySeatKeepsUp(t *testing.T) {
	for _, speed := range []uint8{1, 5, 10, 15, 20} {
		for seed := range uint64(4) {
			var seats []*paceSeat
			for _, rtt := range []time.Duration{0, 40, 120, 200, 300} {
				seats = append(seats, &paceSeat{rtt: rtt * time.Millisecond, jitter: 40 * time.Millisecond, capacity: constant(1000)})
			}
			r := newPaceRun(speed, seed, seats...)
			nominal := hostedTickInterval(speed)
			for now := time.Duration(0); now < 60*time.Second; now += time.Second {
				r.run(now)
				if got := r.pace.interval(); got != nominal || r.pace.rate != 1000 {
					t.Fatalf("speed %d seed %d: interval %v at %v, want %v", speed, seed, got, now, nominal)
				}
			}
			if r.pace.slowdown != 0 || len(r.bound) != 0 {
				t.Fatalf("speed %d seed %d: %d slowdowns, %d waits at the lead bound", speed, seed, r.pace.slowdown, len(r.bound))
			}
		}
	}
}

// A link outage on a machine that keeps up is not a slow seat: the seat goes
// silent and its acknowledgements return in one burst. Whatever its length,
// the room keeps its speed; an outage longer than the lead bound lasts makes
// the room wait there, as before.
func TestHostedPaceIgnoresLinkOutage(t *testing.T) {
	for _, speed := range []uint8{5, 10, 15, 20} {
		for _, outage := range []time.Duration{300, 500, 800, 2000} {
			for seed := range uint64(3) {
				near := &paceSeat{rtt: 60 * time.Millisecond, jitter: 30 * time.Millisecond, capacity: constant(1000)}
				far := &paceSeat{rtt: 120 * time.Millisecond, jitter: 30 * time.Millisecond, capacity: constant(1000)}
				far.outage = [2]time.Duration{10 * time.Second, 10*time.Second + outage*time.Millisecond}
				r := newPaceRun(speed, seed, near, far)
				for now := time.Duration(0); now < 20*time.Second; now += 50 * time.Millisecond {
					r.run(now)
					if r.pace.rate != 1000 {
						t.Fatalf("speed %d, %d ms outage, seed %d: rate %d per mille at %v", speed, outage, seed, r.pace.rate, now)
					}
				}
			}
		}
	}
}

// slowSeatRun follows one seat able to sustain 70% of the room's rate at
// speed 20 for 30 s, then lets it recover to full capacity.
type slowSeatResult struct {
	rates       []float64 // seal rate per second, as a share of the seat's
	settled     float64   // mean seal rate from 3 s to 30 s, as a share
	boundLate   int       // lead-bound waits after 3 s
	worstExcess float64   // ticks beyond a keeping-up seat's lag, after 10 s
	recovered   time.Duration
}

func slowSeatRun(seed uint64) slowSeatResult {
	const speed = HostedMaxSpeed
	capacity := 700
	slow := &paceSeat{rtt: 80 * time.Millisecond, jitter: 20 * time.Millisecond, capacity: func(time.Duration) int { return capacity }}
	fast := &paceSeat{rtt: 150 * time.Millisecond, jitter: 20 * time.Millisecond, capacity: constant(1000)}
	r := newPaceRun(speed, seed, fast, slow)
	seat := nominalRate(speed) * 0.7
	r.run(30 * time.Second)
	var res slowSeatResult
	for at := time.Duration(0); at < 30*time.Second; at += time.Second {
		res.rates = append(res.rates, r.rate(at, at+time.Second)/seat)
	}
	res.settled = r.rate(3*time.Second, 30*time.Second) / seat
	res.boundLate = r.boundAfter(3 * time.Second)
	for i, at := range r.seals {
		if at >= 10*time.Second {
			res.worstExcess = max(res.worstExcess, float64(r.excess[i])/float64(time.Second)*seat)
		}
	}
	capacity = 1000
	res.recovered = -1
	for now := 30 * time.Second; now <= 45*time.Second; now += 100 * time.Millisecond {
		r.run(now)
		if r.pace.interval() == hostedTickInterval(speed) && res.recovered < 0 {
			res.recovered = now - 30*time.Second
		}
	}
	return res
}

func TestHostedPaceFollowsSlowSeatAndRecovers(t *testing.T) {
	for seed := range uint64(8) {
		res := slowSeatRun(seed)
		peak := 0.0
		for _, r := range res.rates[3:] {
			peak = max(peak, r)
		}
		t.Logf("seed %d: rates %.2f; settled %.3f, peak %.2f, late bound waits %d, worst excess %.1f ticks, recovered in %v",
			seed, res.rates[:8], res.settled, peak, res.boundLate, res.worstExcess, res.recovered)
		if res.settled < 0.9 || res.settled > 1 {
			t.Errorf("seed %d: settled seal rate %.3f of the seat's, want 0.9 to 1", seed, res.settled)
		}
		for i, r := range res.rates[3:] {
			if r < 0.85 || r > 1.1 {
				t.Errorf("seed %d: seal rate %.2f of the seat's in second %d, want 0.85 to 1.1", seed, r, i+3)
			}
		}
		if res.boundLate != 0 {
			t.Errorf("seed %d: waited at the lead bound %d times after 3 s", seed, res.boundLate)
		}
		if res.worstExcess > 6 {
			t.Errorf("seed %d: lag %.1f ticks beyond the keeping-up baseline, want at most 6", seed, res.worstExcess)
		}
		if res.recovered < 0 || res.recovered > 10*time.Second {
			t.Errorf("seed %d: back at nominal %v after recovery, want within 10 s", seed, res.recovered)
		}
	}
}

// A seat whose capacity drops to 60% for 5 s in every 10 is followed down
// within its drop, without holding the room at the lead bound beyond a brief
// wait, and the room never slows while the seat runs at full capacity: it
// rises again at the gentle rate instead.
func TestHostedPaceFollowsOscillatingSeat(t *testing.T) {
	for _, speed := range []uint8{HostedNormalSpeed, HostedMaxSpeed} {
		capacity := func(t time.Duration) int {
			if (t/(5*time.Second))%2 == 1 {
				return 600
			}
			return 1000
		}
		r := newPaceRun(speed, 3, &paceSeat{rtt: 60 * time.Millisecond, jitter: 20 * time.Millisecond, capacity: capacity},
			&paceSeat{rtt: 200 * time.Millisecond, jitter: 20 * time.Millisecond, capacity: constant(1000)})
		nominal := nominalRate(speed)
		var cuts []time.Duration
		for now := time.Duration(0); now <= 60*time.Second; now += 10 * time.Millisecond {
			before := r.pace.slowdown
			r.run(now)
			if r.pace.slowdown != before {
				cuts = append(cuts, now)
			}
		}
		line := ""
		for at := time.Duration(0); at < 60*time.Second; at += time.Second {
			line += fmt.Sprintf(" %.0f", 100*r.rate(at, at+time.Second)/nominal)
		}
		t.Logf("speed %d seal rate %%:%s", speed, line)
		t.Logf("speed %d slowdowns at %v; %d waits at the lead bound", speed, cuts, len(r.bound))
		// The seat's machine time trails the relay's by its round trip and
		// backlog, and a window is a second long, so a slowdown up to 1.5 s
		// after the seat recovers still answers the drop.
		for _, at := range cuts {
			if in := at % (10 * time.Second); in >= 1500*time.Millisecond && in < 5*time.Second {
				t.Errorf("speed %d: slowed at %v, while the seat ran at full capacity", speed, at)
			}
		}
		// A wait at the bound lasts one acknowledgement; allow a burst of
		// them in the second after each drop, never more.
		perDrop := map[time.Duration]int{}
		for _, at := range r.bound {
			perDrop[at/(10*time.Second)]++
			if in := at % (10 * time.Second); in < 5*time.Second || in >= 7*time.Second {
				t.Errorf("speed %d: waited at the lead bound at %v", speed, at)
			}
		}
		for drop, n := range perDrop {
			if n > int(nominal) {
				t.Errorf("speed %d: %d waits at the lead bound after the drop at %ds", speed, n, drop*10+5)
			}
		}
	}
}

// The room stops following a seat whose result is final, or that has left,
// and a speed change starts again from the new speed's own interval.
func TestHostedPaceFollowsOnlyPlayingSeats(t *testing.T) {
	for _, release := range []string{"final", "left"} {
		r := newPaceRun(HostedMaxSpeed, 5, &paceSeat{rtt: 50 * time.Millisecond, capacity: constant(1000)},
			&paceSeat{rtt: 50 * time.Millisecond, capacity: constant(600)})
		r.run(10 * time.Second)
		if r.pace.rate >= 1000 {
			t.Fatalf("%s: the room did not follow the slow seat", release)
		}
		if release == "final" {
			r.prog.final[1] = true
		} else {
			r.prog.active[1] = false
		}
		r.run(20 * time.Second)
		if r.pace.interval() != hostedTickInterval(HostedMaxSpeed) {
			t.Fatalf("%s: interval %v 10 s after the slow seat stopped being followed", release, r.pace.interval())
		}
	}
	var c hostedPace
	c.reset(HostedNormalSpeed)
	c.rate, c.base[0], c.draining = 500, time.Second, 1
	c.reset(HostedMaxSpeed)
	if c.interval() != hostedTickInterval(HostedMaxSpeed) || c.base[0] != 0 || c.draining != 0 || c.n != 0 {
		t.Fatal("a speed change kept the previous speed's measurements")
	}
}
