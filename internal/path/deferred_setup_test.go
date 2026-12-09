package path

import (
	"slices"
	"testing"
)

// Nanolathe Modern parallel path batches open a request on the simulation
// goroutine and walk its setup ray in the batch round (SearchConfig.DeferSetup,
// docs/DESIGN_MOVEMENT_PATH.md "Modern parallel path batches"). A search's
// route for a given request against a given world must be the same whichever
// of the two ran its setup: the same route, status, notification, setup steps
// and pops at every slice, through the retail kernel and the Modern smoothing
// kernel alike.
func TestDeferredSetupMatchesSetupAtOpening(t *testing.T) {
	bounds := Rect{Min: Cell{0, 0}, Max: Cell{39, 39}}
	wall := func(c Cell) uint8 {
		// A wall across the middle with one gap, and some steep ground.
		if c.Z == 20 && c.X != 33 {
			return 0
		}
		if c.X >= 10 && c.X <= 14 && c.Z >= 5 && c.Z <= 12 {
			return 1
		}
		return 3
	}
	closed := func(c Cell) uint8 {
		if c.X == 25 || c.Z == 25 {
			return 0
		}
		return 3
	}
	open := func(Cell) uint8 { return 3 }
	cases := []struct {
		name  string
		start Cell
		goal  Goal
		pass  func(Cell) uint8
		ray   bool
	}{
		{"detour", Cell{3, 3}, PointGoal(Cell{5, 35}, 0), wall, false},
		{"detour-ray-reader", Cell{3, 3}, PointGoal(Cell{5, 35}, 0), wall, true},
		{"ray-reaches-goal", Cell{3, 3}, PointGoal(Cell{30, 9}, 0), open, true},
		{"unreachable", Cell{3, 3}, PointGoal(Cell{30, 30}, 0), closed, false},
		{"annulus", Cell{2, 30}, AnnulusGoal(Cell{30, 36}, 2, 4), wall, false},
		{"already-there", Cell{8, 8}, PointGoal(Cell{8, 8}, 1), open, false},
	}
	kernels := []struct {
		name   string
		kernel Kernel
	}{{"retail", RetailKernel{}}, {"smooth", SmoothKernel{}}}
	for _, k := range kernels {
		for _, tc := range cases {
			for _, budget := range []int{7, 100, 4096} {
				open := func(defer_ bool) (Search, *int) {
					revised := new(int)
					cfg := SearchConfig{
						Start: tc.start, Goal: tc.goal, Scale: 65536 * 3 / 2,
						HasBounds: true, Bounds: bounds, PassableValue: tc.pass,
						Revise:     func() { *revised++ },
						DeferSetup: defer_,
					}
					if tc.ray {
						pass := tc.pass
						cfg.RayOpen = func(c Cell) bool { return pass(c) != 0 }
					}
					return k.kernel.NewSession(cfg), revised
				}
				eager, eagerRevised := open(false)
				lazy, lazyRevised := open(true)
				if *eagerRevised != 1 || *lazyRevised != 1 {
					t.Fatalf("%s/%s: revision pass ran %d and %d times at opening, want once each", k.name, tc.name, *eagerRevised, *lazyRevised)
				}
				if eager.SetupPending() {
					t.Fatalf("%s/%s: a search opened without DeferSetup reports its setup pending", k.name, tc.name)
				}
				if eager.Config().DeferSetup || lazy.Config().DeferSetup {
					t.Fatalf("%s/%s: an opened search still asks for deferral", k.name, tc.name)
				}
				pendingAtOpen := lazy.SetupPending()
				for slice := 0; ; slice++ {
					ep, es, ed := eager.Resume(budget)
					lp, ls, ld := lazy.Resume(budget)
					if lazy.SetupPending() {
						t.Fatalf("%s/%s: setup still pending after a resume", k.name, tc.name)
					}
					if !slices.Equal(ep, lp) || es != ls || ed != ld {
						t.Fatalf("%s/%s budget %d slice %d: deferred setup reported %v %#x %v, setup at opening %v %#x %v", k.name, tc.name, budget, slice, lp, ls, ld, ep, es, ed)
					}
					if eager.Popped() != lazy.Popped() || eager.SetupSteps() != lazy.SetupSteps() || eager.Notified() != lazy.Notified() {
						t.Fatalf("%s/%s budget %d slice %d: work %d/%d notified %#x, setup at opening %d/%d %#x", k.name, tc.name, budget, slice, lazy.Popped(), lazy.SetupSteps(), lazy.Notified(), eager.Popped(), eager.SetupSteps(), eager.Notified())
					}
					if ed {
						break
					}
					if slice > 1000 {
						t.Fatalf("%s/%s: no result", k.name, tc.name)
					}
				}
				if tc.name == "already-there" && pendingAtOpen {
					t.Fatalf("%s: a start the goal already satisfies left setup pending", k.name)
				}
				if tc.name != "already-there" && !pendingAtOpen {
					t.Fatalf("%s/%s: DeferSetup ran the setup ray at opening", k.name, tc.name)
				}
				eager.Release()
				lazy.Release()
			}
		}
	}
}

// A deferred setup's first resume runs the ray even with no budget; a search
// that finishes during the ray reports it there, and one released before its
// setup never runs it.
func TestDeferredSetupRunsOnAZeroBudgetResume(t *testing.T) {
	bounds := Rect{Min: Cell{0, 0}, Max: Cell{31, 31}}
	reads := 0
	cfg := SearchConfig{Start: Cell{2, 2}, Goal: PointGoal(Cell{20, 20}, 0), Scale: 65536, HasBounds: true, Bounds: bounds,
		PassableValue: func(Cell) uint8 { reads++; return 3 }, DeferSetup: true}
	s := NewSession(cfg)
	if reads != 0 || !s.SetupPending() {
		t.Fatalf("opening read %d cells and left setup pending %v, want none read and pending", reads, s.SetupPending())
	}
	points, _, done := s.Resume(0)
	if s.SetupPending() || reads == 0 || s.SetupSteps() == 0 {
		t.Fatalf("a zero-budget resume left setup pending %v after %d reads and %d steps", s.SetupPending(), reads, s.SetupSteps())
	}
	if done || points != nil || s.Popped() != 0 {
		t.Fatalf("a zero-budget resume expanded %d nodes (done %v)", s.Popped(), done)
	}
	released := NewSession(cfg)
	reads = 0
	released.Release()
	if _, status, done := released.Resume(100); !done || status != StatusRejected || reads != 0 {
		t.Fatalf("a released deferred session resumed to %#x %v after %d reads", status, done, reads)
	}
}
