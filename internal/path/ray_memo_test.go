package path

import (
	"math/rand"
	"testing"
)

// TestRayMemoMatchesUncachedRay locks the setup ray's passability memo to the
// uncached walk over random worlds: every read the walk makes answers what the
// world answers, so the touched cells, their direction bytes, the step charge
// and the threshold are those of the walk that reads the world each time
// [04 R-PATH-01 §5][04 R-PATH-01 §15]. Rays long enough to revisit a memo slot
// with a different cell are included, which is what catches a memo that
// answers for the wrong cell.
func TestRayMemoMatchesUncachedRay(t *testing.T) {
	rng := rand.New(rand.NewSource(1))
	const size = 96
	hits, collisions := 0, 0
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
		target := Cell{int32(rng.Intn(size)), int32(rng.Intn(size))}
		goal := PointGoal(target, int32(rng.Intn(3)))
		scale := int32(65536 + rng.Intn(65536))

		run := func(passable func(Cell) uint8) (rayResult, []rayTouch, []uint8) {
			var touched []rayTouch
			var answers []uint8
			r := walkRay(start, target, func(c Cell) uint8 {
				v := passable(c)
				answers = append(answers, v)
				return v
			}, goal, scale, func(c Cell, d uint8, _ bool) bool {
				touched = append(touched, rayTouch{c, d})
				return goal.H(c) == 0
			})
			return r, touched, answers
		}
		wantR, wantTouched, wantAnswers := run(world)
		reads := 0
		seen := map[Cell]bool{}
		memo := rayMemo{read: func(c Cell) uint8 {
			reads++
			if seen[c] {
				collisions++
			}
			seen[c] = true
			return world(c)
		}}
		gotR, gotTouched, gotAnswers := run(memo.passable)
		if gotR != wantR {
			t.Fatalf("trial %d: memo ray %+v, uncached %+v", trial, gotR, wantR)
		}
		if len(gotAnswers) != len(wantAnswers) || len(gotTouched) != len(wantTouched) {
			t.Fatalf("trial %d: memo ray made %d reads and %d touches, uncached %d and %d", trial, len(gotAnswers), len(gotTouched), len(wantAnswers), len(wantTouched))
		}
		for i := range wantAnswers {
			if gotAnswers[i] != wantAnswers[i] {
				t.Fatalf("trial %d: read %d answered %d, world %d", trial, i, gotAnswers[i], wantAnswers[i])
			}
		}
		for i := range wantTouched {
			if gotTouched[i] != wantTouched[i] {
				t.Fatalf("trial %d: touch %d is %+v, uncached %+v", trial, i, gotTouched[i], wantTouched[i])
			}
		}
		hits += len(wantAnswers) - reads
	}
	// The test must exercise both a memo answer and a slot that a different
	// cell took over, or it proves nothing about either.
	if hits == 0 || collisions == 0 {
		t.Fatalf("memo answered %d reads, re-read %d evicted cells: the trials do not exercise it", hits, collisions)
	}
}
