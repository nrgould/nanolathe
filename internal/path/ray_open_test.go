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

// TestRayMarkMatchesReadModifyWrite locks the setup ray's marking (rayMark)
// to the read-modify-write it replaces: over random worlds and point, annulus
// and rectangle goals, partly outside the bounds, a session's setup reads the
// same cells in the same order, charges the same steps, keeps the same
// threshold and notification, and leaves every per-cell entry the reference
// leaves, on the scheduler's table reused across trials and on the map; and
// the ray marks the same cells, in order, with the same direction bytes
// [04 R-PATH-01 §5][04 R-PATH-01 §15]. It is this build's own storage
// contract, not a retail claim.
func TestRayMarkMatchesReadModifyWrite(t *testing.T) {
	rng := rand.New(rand.NewSource(11))
	const size = 48
	bounds := Rect{Min: Cell{X: 2, Z: 2}, Max: Cell{X: size - 3, Z: size - 3}}
	ws := &Workspace{}
	goalTouches, blindTouches := 0, 0
	for trial := range 3000 {
		density := 0.1 + 0.5*rng.Float64()
		grid := make([]uint8, size*size)
		for i := range grid {
			if rng.Float64() >= density {
				grid[i] = uint8(1 + rng.Intn(3))
			}
		}
		world := func(c Cell) uint8 {
			if c.X < 0 || c.Z < 0 || c.X >= size || c.Z >= size {
				return 0
			}
			return grid[c.Z*size+c.X]
		}
		start := Cell{int32(rng.Intn(size)), int32(rng.Intn(size))}
		center := Cell{int32(rng.Intn(size)), int32(rng.Intn(size))}
		var goal Goal
		switch rng.Intn(3) {
		case 0:
			goal = PointGoal(center, int32(rng.Intn(40)))
		case 1:
			inner := int32(rng.Intn(4))
			goal = AnnulusGoal(center, inner, inner+1+int32(rng.Intn(4)))
		default:
			goal = RectPerimeterGoal(Rect{Min: center, Max: Cell{center.X + int32(rng.Intn(6)), center.Z + int32(rng.Intn(6))}})
		}
		cfg := SearchConfig{
			Start: start, Goal: goal, Scale: int32(65536 + rng.Intn(65536)),
			HasBounds: rng.Intn(4) != 0, Bounds: bounds, StartDir: uint8(rng.Intn(8)),
		}
		if rng.Intn(2) == 0 {
			cfg.Workspace = ws
		}
		var gotReads, wantReads []Cell
		cfg.PassableValue = func(c Cell) uint8 { gotReads = append(gotReads, c); return world(c) }
		got := NewSession(cfg)

		// The reference is the setup before rayMark: the goal stamp, then
		// the ray over the same memo with a marking that reads each entry,
		// sets the ray-visited bit and the direction byte, and writes it
		// back.
		cfg.PassableValue = func(c Cell) uint8 { wantReads = append(wantReads, c); return world(c) }
		ref := &Session{cfg: cfg, entries: newMapIndex()}
		var nearest Cell
		var nearestDist int64
		have := false
		var stamped Rect
		anyStamped := false
		for _, c := range goal.Enumerate(nil) {
			dx, dz := int64(c.X)-int64(start.X), int64(c.Z)-int64(start.Z)
			if d := dx*dx + dz*dz; !have || d < nearestDist {
				nearest, nearestDist, have = c, d, true
			}
			if !cfg.HasBounds || InBounds(c, bounds) {
				ref.touch(c, entry{status: 4, dir: DirNone})
				if !anyStamped {
					stamped, anyStamped = Rect{Min: c, Max: c}, true
				}
				stamped.Min.X, stamped.Min.Z = min(stamped.Min.X, c.X), min(stamped.Min.Z, c.Z)
				stamped.Max.X, stamped.Max.Z = max(stamped.Max.X, c.X), max(stamped.Max.Z, c.Z)
			}
		}
		marked := ref.entries
		marked.m = make(map[Cell]entry, len(ref.entries.m))
		for c, e := range ref.entries.m {
			marked.m[c] = e
		}
		markedBy := &Session{entries: marked}
		if goal.StartSatisfied(start) || (cfg.HasBounds && !InBounds(start, bounds)) || !have {
			got.Release()
			continue
		}
		scale := cfg.Scale
		var wantTouched, gotTouched []rayTouch
		memo := rayMemo{read: ref.passValue}
		want := walkRay(start, nearest, memo.passable, goal, scale, func(c Cell, d uint8, _ bool) bool {
			wantTouched = append(wantTouched, rayTouch{c, d})
			e := ref.entries.get(c)
			isGoal := e.status&4 != 0
			e.status |= 8
			e.dir = d
			ref.entries.set(c, e)
			return isGoal
		})
		// rayMark itself, over a copy of the same stamped table.
		replay := rayMemo{read: func(c Cell) uint8 {
			if cfg.HasBounds && !InBounds(c, bounds) {
				return 0
			}
			return world(c)
		}}
		mr := walkRay(start, nearest, replay.passable, goal, scale, func(c Cell, d uint8, _ bool) bool {
			gotTouched = append(gotTouched, rayTouch{c, d})
			if !anyStamped || !InBounds(c, stamped) {
				blindTouches++
			} else if markedBy.entries.get(c).status&4 != 0 {
				goalTouches++
			}
			return markedBy.rayMark(c, d, stamped, anyStamped)
		})
		if mr != want || !slices.Equal(gotTouched, wantTouched) {
			t.Fatalf("trial %d: rayMark ray %+v touching %v; read-modify-write %+v touching %v", trial, mr, gotTouched, want, wantTouched)
		}
		if !slices.Equal(gotReads, wantReads) {
			t.Fatalf("trial %d: setup read %d cells, reference %d, or in another order", trial, len(gotReads), len(wantReads))
		}
		wantNotified, wantDone := StatusRejected, false
		if want.best == 0 {
			wantNotified = StatusAlreadySatisfied
		} else if want.best >= ScaledHeuristic(goal.H(start), scale) {
			wantDone = true
		}
		if got.SetupSteps() != want.steps || got.tolerance != want.best || !got.hasTolerance ||
			got.Notified() != wantNotified || got.IsDone() != wantDone {
			t.Fatalf("trial %d: setup steps %d tolerance %d notified %#x done %v; reference %d %d %#x %v",
				trial, got.SetupSteps(), got.tolerance, got.Notified(), got.IsDone(), want.steps, want.best, wantNotified, wantDone)
		}
		for z := int32(-1); z <= size; z++ {
			for x := int32(-1); x <= size; x++ {
				c := Cell{x, z}
				w := ref.entries.get(c)
				if c == start && got.Seeded() {
					// The seeded start's own entry is written after the ray.
					w = got.entries.get(c)
				}
				if g := got.entries.get(c); g != w {
					t.Fatalf("trial %d: cell %v table entry %+v, reference %+v", trial, c, g, w)
				}
				if g := markedBy.entries.get(c); g != ref.entries.get(c) {
					t.Fatalf("trial %d: cell %v marked %+v, reference %+v", trial, c, g, ref.entries.get(c))
				}
			}
		}
		got.Release()
	}
	if goalTouches == 0 || blindTouches == 0 {
		t.Fatalf("%d touches read a stamped goal cell and %d wrote without a read: the trials do not exercise both", goalTouches, blindTouches)
	}
}
