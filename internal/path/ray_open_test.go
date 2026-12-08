package path

import (
	"math/rand"
	"slices"
	"testing"
)

// TestRayOpenMatchesPassableValueSetup locks SearchConfig.RayOpen to the
// setup it replaces: a session whose ray reads RayOpen, which answers only
// whether PassableValue is nonzero, notifies, charges, keeps the threshold
// and marks the per-cell table as the session whose ray reads PassableValue,
// and then expands to the same route [04 R-PATH-01 §5][04 R-PATH-01 §15]. The
// worlds hold every nonzero value, so the two readers differ in what they
// return and agree only in what the ray reads of it. It is this build's own
// storage contract, not a retail claim.
func TestRayOpenMatchesPassableValueSetup(t *testing.T) {
	rng := rand.New(rand.NewSource(7))
	const size = 64
	bounds := Rect{Max: Cell{X: size - 1, Z: size - 1}}
	finishedAtSetup, expanded := 0, 0
	for trial := range 1500 {
		density := 0.1 + 0.5*rng.Float64()
		grid := make([]uint8, size*size)
		for i := range grid {
			if rng.Float64() >= density {
				grid[i] = uint8(1 + rng.Intn(3))
			}
		}
		// The world reaches past the bounds, so the session's own bounds
		// test is what closes them under either reader.
		world := func(c Cell) uint8 {
			if c.X < -1 || c.Z < -1 || c.X > size || c.Z > size {
				return 0
			}
			if c.X < 0 || c.Z < 0 || c.X >= size || c.Z >= size {
				return 3
			}
			return grid[c.Z*size+c.X]
		}
		start := Cell{int32(rng.Intn(size)), int32(rng.Intn(size))}
		goal := PointGoal(Cell{int32(rng.Intn(size)), int32(rng.Intn(size))}, int32(rng.Intn(3)))
		cfg := SearchConfig{
			Start: start, Goal: goal, Scale: int32(65536 + rng.Intn(65536)),
			HasBounds: rng.Intn(2) == 0, Bounds: bounds,
			PassableValue: world, StartDir: uint8(rng.Intn(8)),
		}
		want := NewSession(cfg)
		opened := cfg
		opened.RayOpen = func(c Cell) bool { return world(c) != 0 }
		got := NewSession(opened)
		if got.cfg.RayOpen != nil {
			t.Fatalf("trial %d: the session kept the ray's reader after setup", trial)
		}
		if got.SetupSteps() != want.SetupSteps() || got.Notified() != want.Notified() || got.IsDone() != want.IsDone() ||
			got.Seeded() != want.Seeded() || got.tolerance != want.tolerance || got.hasTolerance != want.hasTolerance {
			t.Fatalf("trial %d: RayOpen setup steps %d notified %#x done %v seeded %v tolerance %d; PassableValue %d %#x %v %v %d",
				trial, got.SetupSteps(), got.Notified(), got.IsDone(), got.Seeded(), got.tolerance,
				want.SetupSteps(), want.Notified(), want.IsDone(), want.Seeded(), want.tolerance)
		}
		for z := int32(-1); z <= size; z++ {
			for x := int32(-1); x <= size; x++ {
				c := Cell{x, z}
				if g, w := got.entries.get(c), want.entries.get(c); g != w {
					t.Fatalf("trial %d: cell %v table entry %+v under RayOpen, %+v under PassableValue", trial, c, g, w)
				}
			}
		}
		if want.IsDone() {
			finishedAtSetup++
		} else {
			expanded++
		}
		gp, gs, gd := got.Resume(1 << 20)
		wp, ws, wd := want.Resume(1 << 20)
		if !slices.Equal(gp, wp) || gs != ws || gd != wd || got.Popped() != want.Popped() {
			t.Fatalf("trial %d: RayOpen search %d points %#x done %v after %d pops; PassableValue %d %#x %v after %d", trial, len(gp), gs, gd, got.Popped(), len(wp), ws, wd, want.Popped())
		}
	}
	if finishedAtSetup == 0 || expanded == 0 {
		t.Fatalf("%d searches finished at setup and %d expanded: the trials do not exercise both", finishedAtSetup, expanded)
	}
}
