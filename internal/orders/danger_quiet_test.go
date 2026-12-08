package orders

import (
	"fmt"
	"math/rand"
	"testing"

	"github.com/nanolathe-gg/nanolathe/internal/sim/numeric"
	"github.com/nanolathe-gg/nanolathe/internal/units"
)

// TestDangerQuietSkipMatchesFullStep locks Queue.dangerQuiet to the full
// danger step. Two identical fixtures take the same random observations,
// commands, stance changes and steps; the reference clears the flag before
// every step, so it always runs the uncached computation. Their queues,
// danger state and units must agree after every operation.
func TestDangerQuietSkipMatchesFullStep(t *testing.T) {
	r := rand.New(rand.NewSource(7))
	skipped := 0
	for trial := 0; trial < 200; trial++ {
		fast, ref := newDangerTwin(), newDangerTwin()
		tick := uint32(10)
		for op := 0; op < 120; op++ {
			kind, bearing, advance := r.Intn(10), numeric.Angle(r.Intn(65536)), uint32(1+r.Intn(120))
			for _, tw := range []*dangerTwin{fast, ref} {
				switch kind {
				case 0:
					ObserveImpact(tw.u, bearing, tick)
				case 1:
					ObserveDanger(tw.u, tw.enemy, tick)
				case 2:
					tw.u.Flags ^= 1 << units.StandingMoveShift
				case 3:
					tw.enemy.X += numeric.FixedFromInt(int64(bearing%200) - 100)
				case 4:
					if bearing%4 == 0 {
						tw.q.Push(Lookup("Patrol"), Node{Owner: tw.u.Handle})
					}
				default:
					if tw == ref {
						tw.q.dangerQuiet = false
					} else if tw.q.dangerQuiet {
						skipped++
					}
					StepDangerResponse(tw.u, tick)
				}
			}
			if kind >= 5 {
				tick += advance
			}
			if a, b := fast.summary(), ref.summary(); a != b {
				t.Fatalf("trial %d op %d kind %d: cached step diverged\nfast %s\nfull %s", trial, op, kind, a, b)
			}
		}
	}
	if skipped == 0 {
		t.Fatal("no step took the quiet path; the test exercises nothing")
	}
}

type dangerTwin struct {
	q        *Queue
	u, enemy *units.Unit
}

func newDangerTwin() *dangerTwin {
	q, u, enemy := dangerFixture(true)
	q.primary = []*Node{{ID: Lookup("Patrol"), Owner: u.Handle, Phase: 1}}
	return &dangerTwin{q: q, u: u, enemy: enemy}
}

func (tw *dangerTwin) summary() string {
	node := func(n *Node) string {
		if n == nil {
			return "-"
		}
		return fmt.Sprintf("%d/%d/%d/%v/%v/%d", n.ID, n.Phase, n.Target, n.GoalX, n.GoalZ, n.Deadline)
	}
	d := &tw.q.danger
	s := fmt.Sprintf("u=%v,%v,%d impacts=%v anchor=%v,%v,%v,%v,%v next=%d quiet=%d opp=%d resp=%s resume=%s ret=%s",
		tw.u.X, tw.u.Z, tw.u.Flags, d.impacts, d.anchorX, d.anchorY, d.anchorZ, d.anchored, d.withdrew,
		d.nextDecision, d.quietUntil, d.opportunityTarget, node(d.response), node(d.resume), node(d.returnMove))
	for _, c := range d.contacts {
		s += fmt.Sprintf(" c=%v,%d,%d,%d,%v,%v", c.unit != nil, c.handle, c.tick, c.failedUntil, c.x, c.z)
	}
	for _, n := range tw.q.primary {
		s += " p=" + node(n)
	}
	return s
}
