package orders

import (
	"math/rand"
	"reflect"
	"testing"

	"github.com/nanolathe-gg/nanolathe/internal/units"
)

// oldReconsiderAutomaticTarget is reconsiderAutomaticTarget as it stood
// before its refusals were split and reordered, kept to lock the new form to
// it.
func oldReconsiderAutomaticTarget(q *Queue, u *units.Unit, tick uint32) {
	if u.Stunned || u.Flags>>stanceFireShift&stanceFieldMask != 2 || len(q.primary) == 0 {
		return
	}
	n := q.primary[0]
	if n == nil || n == q.danger.response {
		return
	}
	name := DescriptorFor(n.ID).Name
	if name != "Guard_NoMove" && (!n.automaticAttack || name != "Attack_Chase" && name != "Attack_NoMove") {
		return
	}
	if n.Phase == 0 || n.nextAutomaticTargetTick != 0 && int32(tick-n.nextAutomaticTargetTick) < 0 {
		return
	}
	n.nextAutomaticTargetTick = tick + dangerDecisionTicks
	target := acquireAutomaticTarget(u, n)
	if target == nil || target.Handle == n.Target {
		return
	}
	retargetAutomaticOrder(u, n, target, automaticTargetSlot(n))
}

// automaticReconsiderCase is one randomized state for the reconsideration,
// built identically twice so the two forms each run on their own copy.
type automaticReconsiderCase struct {
	stunned, empty, nilHead, isResponse, automatic, retarget bool
	stance                                                   uint32
	row                                                      string
	phase                                                    uint8
	throttle                                                 int
	tick                                                     uint32
}

func (c automaticReconsiderCase) build() (*Queue, *units.Unit, *int) {
	q, u, factory, tower, chosen, calls := automaticTargetFixture(true)
	u.Stunned = c.stunned
	u.Flags = u.Flags&^(stanceFieldMask<<stanceFireShift) | c.stance<<stanceFireShift
	if c.retarget {
		*chosen = tower.Handle
	}
	if c.empty {
		q.primary = nil
		return q, u, calls
	}
	if c.nilHead {
		q.primary = []*Node{nil}
		return q, u, calls
	}
	n := q.PushHead(Lookup(c.row), Node{Owner: u.Handle, Target: factory.Handle})
	n.automaticAttack = c.automatic
	n.Phase = c.phase
	switch c.throttle {
	case 1:
		n.nextAutomaticTargetTick = c.tick + 5
	case 2:
		n.nextAutomaticTargetTick = c.tick - 5
	case 3:
		n.nextAutomaticTargetTick = c.tick
	}
	if c.isResponse {
		q.danger.response = n
	}
	return q, u, calls
}

// TestReconsiderAutomaticTargetMatchesOld runs both forms over random stances,
// stun states, head rows, provenance, phases and throttle deadlines, and checks
// they leave the same queue, record, slots and acquisition count ("Modern
// danger response", DESIGN_UNITS_ORDERS_COB).
func TestReconsiderAutomaticTargetMatchesOld(t *testing.T) {
	rng := rand.New(rand.NewSource(5))
	rows := []string{"Guard_NoMove", "Attack_Chase", "Attack_NoMove", "Patrol", "Move_Ground", "Standby"}
	acquired := 0
	for i := 0; i < 4000; i++ {
		c := automaticReconsiderCase{
			stunned:    rng.Intn(8) == 0,
			empty:      rng.Intn(10) == 0,
			nilHead:    rng.Intn(20) == 0,
			isResponse: rng.Intn(10) == 0,
			automatic:  rng.Intn(2) == 0,
			retarget:   rng.Intn(2) == 0,
			stance:     uint32(rng.Intn(4)),
			row:        rows[rng.Intn(len(rows))],
			phase:      uint8(rng.Intn(3)),
			throttle:   rng.Intn(4),
			tick:       uint32(rng.Intn(1 << 20)),
		}
		if rng.Intn(2) == 0 {
			c.stance = 2
		}
		oq, ou, ocalls := c.build()
		nq, nu, ncalls := c.build()
		oldReconsiderAutomaticTarget(oq, ou, c.tick)
		nq.reconsiderAutomaticTarget(nu, c.tick)
		if *ocalls != *ncalls {
			t.Fatalf("case %+v: acquisitions old %d new %d", c, *ocalls, *ncalls)
		}
		acquired += *ncalls
		if len(oq.primary) != len(nq.primary) {
			t.Fatalf("case %+v: queue length differs", c)
		}
		for j := range oq.primary {
			if (oq.primary[j] == nil) != (nq.primary[j] == nil) {
				t.Fatalf("case %+v: record %d presence differs", c, j)
			}
			if oq.primary[j] != nil && !reflect.DeepEqual(*oq.primary[j], *nq.primary[j]) {
				t.Fatalf("case %+v: record %d old %+v new %+v", c, j, *oq.primary[j], *nq.primary[j])
			}
		}
		if !reflect.DeepEqual(ou.Slots, nu.Slots) {
			t.Fatalf("case %+v: slots differ", c)
		}
	}
	if acquired == 0 {
		t.Fatal("no case reached acquisition; the comparison is vacuous")
	}
}
