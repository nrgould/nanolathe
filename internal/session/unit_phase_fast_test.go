package session

import (
	"math/rand"
	"reflect"
	"testing"

	"github.com/nanolathe-gg/nanolathe/internal/orders"
	"github.com/nanolathe-gg/nanolathe/internal/units"
	"github.com/nanolathe-gg/nanolathe/internal/world"
)

// The phase-2 sweep's per-unit acts were split so that the refusal almost
// every unit takes is tested inline, or skips a write that stores the value
// already held. The functions below are those acts as they stood before, kept
// to lock the new forms to them [04 R-MOV-03 §1].

func oldStepHealTimeSelfRepair(s *Session, u *units.Unit, tick uint32) {
	if s == nil || u == nil || u.Def == nil || s.Build == nil {
		return
	}
	if u.Def.HealTime == 0 {
		return
	}
	if uint32(u.Health) >= uint32(u.Def.MaxDamage) {
		return
	}
	s.Build.StepPassiveRepair(u, tick)
}

func oldStepWindGeneratorCallbacks(s *Session, u *units.Unit) {
	if s == nil || s.Wind == nil || !s.Wind.Changed || u == nil || u.Def == nil || !(u.Def.WindGenerator > 0) {
		return
	}
	if bridge := u.ScriptBridge(); bridge != nil {
		bridge.SetDirection(s.Wind.Heading)
		bridge.SetSpeed(s.Wind.Strength)
	}
}

func oldBindExistingOrderQueue(s *Session, u *units.Unit) {
	if s == nil || u == nil || s.Build == nil || s.Build.OrderBinding == nil {
		return
	}
	if q := orders.QueueOfUnit(u); q != nil {
		q.SetBinding(s.Build.OrderBinding)
		s.registerOwnedOrderRows(q)
	}
}

// TestHealTimeSelfRepairMatchesOld runs the old and new act on two identical
// fixtures over random `healtime` words, health (negative and full included),
// build fractions, ticks and a missing construction service, and checks the
// unit and its energy bucket end identical [05 R-WORK-01 §3].
func TestHealTimeSelfRepairMatchesOld(t *testing.T) {
	rng := rand.New(rand.NewSource(3))
	oldS, oldDef := healTimeFixture(t, 0)
	newS, newDef := healTimeFixture(t, 0)
	oldDef.MaxDamage, newDef.MaxDamage = 100, 100
	oldU := oldS.Units.Unit(healTimeSpawn(t, oldS, oldDef, 50))
	newU := newS.Units.Unit(healTimeSpawn(t, newS, newDef, 50))
	oldBuild, newBuild := oldS.Build, newS.Build
	healed := 0
	for i := 0; i < 3000; i++ {
		heal := []int32{0, 0, 0, 1, 27, 300}[rng.Intn(6)]
		health := int32(rng.Intn(110)) - 5
		remaining := []float32{0, 0, 0.5}[rng.Intn(3)]
		tick := uint32(rng.Intn(64))
		build := rng.Intn(10) != 0
		oldDef.HealTime, newDef.HealTime = heal, heal
		oldU.Health, newU.Health = health, health
		oldU.Remaining, newU.Remaining = remaining, remaining
		oldS.Build, newS.Build = nil, nil
		if build {
			oldS.Build, newS.Build = oldBuild, newBuild
		}
		oldStepHealTimeSelfRepair(oldS, oldU, tick)
		newS.stepHealTimeSelfRepair(newU, tick)
		if oldU.Health != newU.Health {
			t.Fatalf("case %d: health old %d new %d", i, oldU.Health, newU.Health)
		}
		if health != newU.Health {
			healed++
		}
		if ob, nb := oldS.Econ.UnitBuckets(oldU.Handle), newS.Econ.UnitBuckets(newU.Handle); *ob != *nb {
			t.Fatalf("case %d: buckets old %+v new %+v", i, *ob, *nb)
		}
	}
	oldS.Build, newS.Build = oldBuild, newBuild
	var nilS *Session
	nilS.stepHealTimeSelfRepair(newU, 8)
	newS.stepHealTimeSelfRepair(nil, 8)
	if healed == 0 {
		t.Fatal("no case healed; the comparison is vacuous")
	}
}

// TestWindGeneratorCallbacksMatchOld runs the old and new act on two units of
// one definition over random wind states, generator words and script
// bindings, and checks each unit's script receives the same callbacks
// [05 R-PROD-01 §3].
func TestWindGeneratorCallbacksMatchOld(t *testing.T) {
	rng := rand.New(rand.NewSource(9))
	s := strictNewSessionWithUnits(t, 2, 71, 19)
	us := s.Units.IterSliced()
	oldU, newU := us[0], us[1]
	called := 0
	for i := 0; i < 400; i++ {
		var oldRecord, newRecord []windGeneratorCallback
		bound := rng.Intn(4) != 0
		oldU.ScriptState, newU.ScriptState = nil, nil
		if bound {
			attachCallbackWindowVM(oldU, windGeneratorRecorderVM(&oldRecord))
			oldU.ScriptState.Bridge = oldU.COBBinding().Callbacks
			attachCallbackWindowVM(newU, windGeneratorRecorderVM(&newRecord))
			newU.ScriptState.Bridge = newU.COBBinding().Callbacks
		}
		oldU.Def.WindGenerator = []float64{0, -1, 1, 0.5}[rng.Intn(4)]
		s.Wind = nil
		if rng.Intn(5) != 0 {
			s.Wind = &world.Wind{Changed: rng.Intn(2) == 0, Heading: uint16(rng.Intn(1 << 16)), Strength: int32(rng.Intn(3000))}
		}
		oldStepWindGeneratorCallbacks(s, oldU)
		s.stepWindGeneratorCallbacks(newU)
		if bound {
			oldU.Script.Drain(1)
			newU.Script.Drain(1)
		}
		if !reflect.DeepEqual(oldRecord, newRecord) {
			t.Fatalf("case %d: callbacks old %#v new %#v", i, oldRecord, newRecord)
		}
		called += len(newRecord)
	}
	s.stepWindGeneratorCallbacks(nil)
	var nilS *Session
	nilS.stepWindGeneratorCallbacks(newU)
	if called == 0 {
		t.Fatal("no case started a callback; the comparison is vacuous")
	}
}

// TestBindExistingOrderQueueMatchesOld puts two queues of one session in the
// same random state — no binding, a foreign binding or the session's own, and
// owned rows cleared or replaced — binds one through the old form and one
// through the new, and checks both end with the same binding and the same
// handler on every row [04 §3.3].
func TestBindExistingOrderQueueMatchesOld(t *testing.T) {
	rng := rand.New(rand.NewSource(13))
	s := strictNewSessionWithUnits(t, 2, 71, 19)
	us := s.Units.IterSliced()
	oldU, newU := us[0], us[1]
	foreign := &orders.QueueBinding{}
	stray := orders.OwnedHandler(func(*units.Unit, *orders.Node, uint32, uint32) (orders.Code, bool) { return 0, false })
	rows := []orders.ID{orders.Lookup("VTOL_Standby"), orders.Lookup("BuildingBuild"), orders.Lookup("MobileBuild"), orders.Lookup("ReclaimUnit"), orders.Lookup("GetBuilt")}
	for i := 0; i < 300; i++ {
		kind := rng.Intn(3)
		var edits [][2]int
		for j := rng.Intn(3); j > 0; j-- {
			edits = append(edits, [2]int{rng.Intn(len(rows)), rng.Intn(2)})
		}
		prepare := func(u *units.Unit) *orders.Queue {
			q := orders.QueueForUnit(u)
			switch kind {
			case 0:
				q.SetBinding(nil)
			case 1:
				q.SetBinding(foreign)
			case 2:
				q.SetBinding(s.Build.OrderBinding)
			}
			for _, e := range edits {
				if e[1] == 0 {
					q.SetOwnedHandler(rows[e[0]], nil)
				} else {
					q.SetOwnedHandler(rows[e[0]], stray)
				}
			}
			return q
		}
		oq, nq := prepare(oldU), prepare(newU)
		oldBindExistingOrderQueue(s, oldU)
		s.bindExistingOrderQueue(newU)
		if oq.Binding() != nq.Binding() {
			t.Fatalf("case %d: binding differs", i)
		}
		for id := orders.ID(1); id < 128; id++ {
			oh, nh := oq.OwnedHandlerFor(id), nq.OwnedHandlerFor(id)
			if (oh == nil) != (nh == nil) || oh != nil && reflect.ValueOf(oh).Pointer() != reflect.ValueOf(nh).Pointer() {
				t.Fatalf("case %d: row %d handler differs", i, id)
			}
		}
	}
	// A unit with no queue is left without one.
	bare := &units.Unit{}
	s.bindExistingOrderQueue(bare)
	if orders.QueueOfUnit(bare) != nil {
		t.Fatal("binding built a queue")
	}
}
