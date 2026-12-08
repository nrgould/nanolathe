package units

import (
	"math/rand"
	"testing"

	"github.com/nanolathe-gg/nanolathe/internal/content"
	"github.com/nanolathe-gg/nanolathe/internal/pool"
)

// oldNeedsDeathFinalization is NeedsDeathFinalization as it stood before its
// test was reordered to read the slot's record first, kept to lock the
// reordered form to it.
func oldNeedsDeathFinalization(w *World, handle pool.Handle) bool {
	if w == nil || w.pool == nil || handle == 0 {
		return false
	}
	if !w.pool.Alive(handle) {
		return false
	}
	idx := int(handle)
	if idx < 0 || idx >= len(w.units) {
		return false
	}
	u := w.units[idx]
	if u == nil || !u.Alive {
		return false
	}
	return u.Dying
}

// TestNeedsDeathFinalizationMatchesOld drives worlds through random deaths,
// frees and record states — including a record the pool no longer holds and a
// live record whose Alive word is clear — and checks the slot-end test agrees
// with its earlier form for every handle, the null and out-of-range ones
// included [01 §4.4].
func TestNeedsDeathFinalizationMatchesOld(t *testing.T) {
	rng := rand.New(rand.NewSource(11))
	def := &content.UnitDef{UnitName: "death-unit", MaxDamage: 100, Limit: -1}
	var nilWorld *World
	if nilWorld.NeedsDeathFinalization(1) != oldNeedsDeathFinalization(nilWorld, 1) {
		t.Fatal("nil world disagrees")
	}
	trues := 0
	for round := 0; round < 40; round++ {
		w := newFixtureWorld(64, nil)
		var handles []pool.Handle
		for i := 0; i < 40; i++ {
			h, err := w.Create(def, uint8(rng.Intn(3)), 0, 0, 0)
			if err != nil {
				t.Fatal(err)
			}
			handles = append(handles, h)
		}
		for step := 0; step < 60; step++ {
			h := handles[rng.Intn(len(handles))]
			u := w.units[h]
			switch rng.Intn(6) {
			case 0:
				if u != nil {
					u.Dying = !u.Dying
				}
			case 1:
				if u != nil {
					u.Alive = !u.Alive
				}
			case 2:
				// The pool releases the slot while the record stays put.
				w.pool.Free(h)
			case 3:
				if u != nil && u.Dying {
					w.FinalizeDeath(h, uint32(step))
				}
			case 4:
				if nh, err := w.Create(def, uint8(rng.Intn(3)), 0, 0, 0); err == nil {
					handles = append(handles, nh)
					if rng.Intn(2) == 0 {
						w.units[nh].Dying = true
					}
				}
			}
			for probe := 0; probe <= len(w.units)+2; probe++ {
				ph := pool.Handle(probe)
				got, want := w.NeedsDeathFinalization(ph), oldNeedsDeathFinalization(w, ph)
				if got != want {
					t.Fatalf("round %d step %d handle %d: got %v, want %v", round, step, probe, got, want)
				}
				if want {
					trues++
				}
			}
		}
	}
	if trues == 0 {
		t.Fatal("no handle ever needed finalization; the comparison is vacuous")
	}
}
