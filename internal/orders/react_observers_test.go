package orders

import (
	"math/rand"
	"testing"

	"github.com/nanolathe-gg/nanolathe/internal/content"
	"github.com/nanolathe-gg/nanolathe/internal/pool"
	"github.com/nanolathe-gg/nanolathe/internal/units"
)

// referenceNotifyTargetObservers is the observer walk as it stood before the
// visitor was reshaped for inlining. It is kept here as the reference the
// production walk must match record for record [04 R-MOV-03 §7].
func referenceNotifyTargetObservers(w *units.World, target pool.Handle, event uint32, unlink bool) {
	if w == nil || target == 0 {
		return
	}
	w.EachLive(func(u *units.Unit) {
		q := QueueOfUnit(u)
		if q == nil {
			return
		}
		for _, segment := range [][]*Node{q.primary, q.secondary} {
			for _, n := range segment {
				if n == nil || n.Target != target {
					continue
				}
				n.Satisfied |= event
				if unlink {
					n.BindTarget(0)
				}
			}
		}
	})
}

type observerRecordState struct {
	target    pool.Handle
	satisfied uint32
}

// TestObserverWalkMatchesReference drives the production walk and the
// reference over randomized worlds: queues on both segments, nil and shared
// records, dead units still holding observing records, unqueued units, and
// sequences of notice, cloak and removal events against random victims and
// the zero handle. After every event both walks must leave every record's
// target link and pending word identical.
func TestObserverWalkMatchesReference(t *testing.T) {
	events := []struct {
		code   uint32
		unlink bool
	}{{observerNotice, false}, {pendTargetCloaked, false}, {pendTargetRemoved, true}}
	// Starting pending words include the event bits themselves, so a walk
	// that skipped an already-marked record (and so its unlink) would differ.
	pendingBits := []uint32{0, 1, observerNotice, pendTargetCloaked, pendTargetRemoved, pendTargetRemoved | observerNotice | 2}
	for seed := int64(1); seed <= 40; seed++ {
		r := rand.New(rand.NewSource(seed))
		w := newOrdersFixtureWorld(64, &content.Catalog{})
		def := &content.UnitDef{UnitName: "observer", MaxDamage: 100}
		var handles []pool.Handle
		for p := 0; p < 4; p++ {
			for i, n := 0, 5+r.Intn(40); i < n; i++ {
				h, err := w.Create(def, uint8(p), 0, 0, 0)
				if err != nil {
					t.Fatal(err)
				}
				handles = append(handles, h)
			}
		}
		pickTarget := func() pool.Handle {
			if r.Intn(4) == 0 {
				return 0
			}
			return handles[r.Intn(len(handles))]
		}
		var records []*Node
		segment := func(owner pool.Handle) []*Node {
			var s []*Node
			for i, n := 0, r.Intn(4); i < n; i++ {
				switch {
				case r.Intn(8) == 0:
					s = append(s, nil)
				case len(records) > 0 && r.Intn(10) == 0:
					s = append(s, records[r.Intn(len(records))]) // shared record
				default:
					rec := newNode(Lookup("Attack_NoMove"), Node{Owner: owner, Target: pickTarget(), Satisfied: pendingBits[r.Intn(len(pendingBits))]})
					records = append(records, rec)
					s = append(s, rec)
				}
			}
			return s
		}
		for _, h := range handles {
			u := w.Unit(h)
			if r.Intn(10) == 0 {
				continue // no queue bound
			}
			q := QueueForUnit(u)
			q.SetPrimary(segment(h))
			q.SetSecondary(segment(h))
			if r.Intn(8) == 0 {
				u.Alive = false // a dead record's observers are not reached
			}
		}
		snapshot := func() []observerRecordState {
			out := make([]observerRecordState, len(records))
			for i, n := range records {
				out[i] = observerRecordState{n.Target, n.Satisfied}
			}
			return out
		}
		restore := func(s []observerRecordState) {
			for i, n := range records {
				n.Target, n.Satisfied = s[i].target, s[i].satisfied
			}
		}
		for step := 0; step < 30; step++ {
			e := events[r.Intn(len(events))]
			victim := pickTarget()
			before := snapshot()
			referenceNotifyTargetObservers(w, victim, e.code, e.unlink)
			want := snapshot()
			restore(before)
			switch e.code {
			case observerNotice:
				var u *units.Unit
				if victim != 0 {
					u = w.Unit(victim)
				}
				if u == nil {
					notifyTargetObservers(w, victim, e.code, e.unlink)
				} else {
					ObserverNotice(w, u)
				}
			case pendTargetCloaked:
				TargetCloaked(w, victim)
			default:
				TargetRemoved(w, victim)
			}
			got := snapshot()
			for i := range want {
				if got[i] != want[i] {
					t.Fatalf("seed %d step %d event %#x victim %d: record %d is %+v, reference %+v", seed, step, e.code, victim, i, got[i], want[i])
				}
			}
		}
	}
}
