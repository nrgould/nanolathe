package movement

import (
	"math/rand"
	"testing"

	"github.com/nanolathe-gg/nanolathe/internal/world"
)

// A steering decision reads each cell near the unit once (steerMemo). This
// locks the memoized decision to the one that reads every cell of every
// probe: the same heading, brake, traffic row and laboratory counters, over
// random ground, features, map edges and occupants (the unit itself, a
// friendly mover in any state, and identities with no unit), random
// footprints, headings, remembered sides and Traffic switches. Probes sharing
// one memo are compared with unmemoized probes as well. It is this build's
// own storage contract, not a retail claim.
func TestSteerMemoMatchesUnmemoizedRound(t *testing.T) {
	rng := rand.New(rand.NewSource(20261208))
	var steered, braked, kept, static, occupied, free int
	for fixture := 0; fixture < 60; fixture++ {
		sys, w, a, b, _ := trafficFixture(t, Traffic{}, 0)
		ter := sys.Terrain
		ter.SeaLevel = 20 // the flat ground at 10 stays within wading depth
		for i := 0; i < 40; i++ {
			x, z := int32(rng.Intn(int(ter.CellW))), int32(rng.Intn(int(ter.CellH)))
			if rng.Intn(2) == 0 {
				ter.PlotAt(x, z).SetFeature(world.PlotFeatureVoid)
			} else {
				ter.PlotAt(x, z).SetMinHeight(0) // deeper than the profile wades
			}
		}
		ids := []int{int(a), int(b), 900, 901}
		for i := 0; i < 30; i++ {
			c := Cell{X: int32(rng.Intn(int(ter.CellW))), Z: int32(rng.Intn(int(ter.CellH)))}
			sys.Grid.Stamp(c, int16(1+rng.Intn(2)), int16(1+rng.Intn(2)), ids[rng.Intn(len(ids))])
		}
		u := w.Unit(a)
		base := *handleRow(sys.Collisions, a)
		route := handleRow(sys.Routes, a)
		other := handleRow(sys.Collisions, b)
		for trial := 0; trial < 300; trial++ {
			coll := base
			coll.FootPrintX, coll.FootPrintZ = int16(1+rng.Intn(4)), int16(1+rng.Intn(4))
			coll.halfBiasSet = false
			coll.X = int32(rng.Int63n(int64(ter.CellW) << 20))
			coll.Z = int32(rng.Int63n(int64(ter.CellH) << 20))
			coll.Heading = uint16(rng.Intn(1 << 16))
			coll.Blocked = rng.Intn(2) == 0
			bx, bz := coll.HalfBias()
			coll.CachedAnchor = QuantizedAnchor(coll.X, coll.Z, bx, bz)
			if rng.Intn(4) == 0 {
				coll.CachedAnchor.X += int32(rng.Intn(3) - 1)
			}
			other.Heading = uint16(rng.Intn(1 << 16))
			other.Speed = int32(rng.Intn(3)) << 16
			other.Blocked = rng.Intn(3) == 0
			x, z := coll.X>>16, coll.Z>>16
			end := Point{X: x + int32(rng.Intn(400)) - 200, Z: z + int32(rng.Intn(400)) - 200}
			mid := Point{X: x + int32(rng.Intn(80)) - 40, Z: z + int32(rng.Intn(80)) - 40}
			route.PublishAtRevision([]Point{{X: x, Z: z}, mid, end}, sys.staticObstacleRevision())
			if rng.Intn(2) == 0 {
				ox, oz := other.X>>16, other.Z>>16
				handleRow(sys.Routes, b).PublishAtRevision([]Point{{X: ox, Z: oz}, {X: ox + 100, Z: oz}}, sys.staticObstacleRevision())
			} else {
				handleRow(sys.Routes, b).Active = false
			}
			setHandleRow(&sys.traffic, a, trafficState{
				side:      int8(rng.Intn(3) - 1),
				sideUntil: uint32(rng.Intn(60)),
				round:     uint16(rng.Intn(1 << 16)),
			})
			tr := Traffic{
				Sidestep: true, KeepRound: rng.Intn(2) == 0, NoOvertake: rng.Intn(2) == 0,
				PassBehind: rng.Intn(2) == 0, NoBrake: rng.Intn(3) == 0,
				ClearOnly: rng.Intn(2) == 0, ToWaypoint: rng.Intn(2) == 0,
			}
			desired := uint16(rng.Intn(1 << 16))
			tick := uint32(rng.Intn(60))

			savedRows := append([]trafficState(nil), sys.traffic...)
			savedStats := sys.labStats
			wantH, wantBrake := sys.steerRoundIn(nil, u, &coll, sys.ProfileFor(a), route, desired, tick, tr)
			wantRow, wantStats := handleRow(sys.traffic, a), sys.labStats
			sys.traffic, sys.labStats = savedRows, savedStats
			gotH, gotBrake := sys.steerRound(u, &coll, sys.ProfileFor(a), route, desired, tick, tr)
			if gotH != wantH || gotBrake != wantBrake || handleRow(sys.traffic, a) != wantRow || sys.labStats != wantStats {
				t.Fatalf("fixture %d trial %d: memoized round wants %#x brake %v row %+v, unmemoized %#x brake %v row %+v (counters equal: %v)",
					fixture, trial, gotH, gotBrake, handleRow(sys.traffic, a), wantH, wantBrake, wantRow, sys.labStats == wantStats)
			}
			if gotH != desired {
				steered++
			} else if wantRow.side != 0 {
				kept++
			}
			if gotBrake {
				braked++
			}

			var m steerMemo
			m.open(&coll)
			for p := 0; p < 12; p++ {
				heading := uint16(rng.Intn(1 << 16))
				cells := int32(1 + rng.Intn(steerLook))
				want := sys.probe(&coll, sys.ProfileFor(a), heading, cells)
				if got := sys.probeIn(&m, &coll, sys.ProfileFor(a), heading, cells); got != want {
					t.Fatalf("fixture %d trial %d probe %d heading %#x look %d: memoized %+v, unmemoized %+v", fixture, trial, p, heading, cells, got, want)
				}
				switch {
				case want.static:
					static++
				case want.occ >= 0:
					occupied++
				default:
					free++
				}
			}
		}
	}
	t.Logf("%d steered, %d braked, %d kept; probes %d static, %d occupied, %d free", steered, braked, kept, static, occupied, free)
	if steered < 500 || braked < 500 || kept < 100 || static < 2000 || occupied < 2000 || free < 2000 {
		t.Fatalf("the run was one-sided: %d steered, %d braked, %d kept a side; probes %d static, %d occupied, %d free",
			steered, braked, kept, static, occupied, free)
	}
}
