package movement

import (
	"testing"

	"github.com/nanolathe-gg/nanolathe/internal/content"
	"github.com/nanolathe-gg/nanolathe/internal/sim/numeric"
)

// The steering probe does not read again the footprint cells it found free
// one anchor back. This locks it to the probe that reads every cell of every
// anchor, over footprints of one to three cells, every sixteenth heading and
// starts across a map with blocking features and other occupants, including
// starts that stand on blocked ground or on another occupant. It is this
// build's own storage contract, not a retail claim.
func TestSteerProbeMatchesFullFootprintReads(t *testing.T) {
	terrain := syntheticTerrainFlat()
	terrain.FeatureDefs = []*content.FeatureDef{{DefinitionHeader: content.DefinitionHeader{CanonicalKey: "rock"}, Blocking: true, FootprintX: 1, FootprintZ: 1}}
	for _, c := range []Cell{{X: 4, Z: 4}, {X: 5, Z: 9}, {X: 12, Z: 3}, {X: 13, Z: 13}, {X: 8, Z: 15}} {
		if err := terrain.StampFeatureRect(c.X, c.Z, 0, 1, 1); err != nil {
			t.Fatal(err)
		}
	}
	grid := NewOccupancyGrid()
	sys := NewSystem(terrain, wiringProfile, grid)
	for i, c := range []Cell{{X: 9, Z: 6}, {X: 3, Z: 12}, {X: 15, Z: 8}, {X: 10, Z: 11}} {
		if !grid.Stamp(c, 2, 2, 20+i) {
			t.Fatalf("stamping occupant %d failed", i)
		}
	}

	full := func(coll *CollisionState, heading uint16, cells int32) probeResult {
		sin := int64(numeric.Sin(numeric.Angle(heading)))
		cos := int64(numeric.Cos(numeric.Angle(heading)))
		bx, bz := coll.HalfBias()
		last := coll.CachedAnchor
		res := probeResult{occ: -1}
		for k := int64(1); k <= int64(cells)*probeFine; k++ {
			px := int64(coll.X) - sin*(steerCellRaw/probeFine)*k
			pz := int64(coll.Z) - cos*(steerCellRaw/probeFine)*k
			a := QuantizedAnchor(int32(px), int32(pz), bx, bz)
			if a != last {
				occ, static, held := sys.footprintHeld(coll.ID, wiringProfile, a, coll.FootPrintX, coll.FootPrintZ)
				if held {
					res.occ, res.static = occ, static
					return res
				}
				last = a
			}
			res.free = int32(k / probeFine)
		}
		return res
	}

	var free, static, occupied int
	for foot := int16(1); foot <= 3; foot++ {
		for z := int32(1); z < 19; z++ {
			for x := int32(1); x < 19; x++ {
				coll := &CollisionState{ID: 7, FootPrintX: foot, FootPrintZ: foot}
				// A start a little off the cell's corner, so the samples
				// cross cell edges at different steps along each axis.
				coll.X, coll.Z = (x*16+5)<<16, (z*16+11)<<16
				bx, bz := coll.HalfBias()
				coll.CachedAnchor = QuantizedAnchor(coll.X, coll.Z, bx, bz)
				for h := 0; h < 16; h++ {
					heading := uint16(h * 4096)
					for _, cells := range []int32{1, 3, 6} {
						want := full(coll, heading, cells)
						if got := sys.probe(coll, wiringProfile, heading, cells); got != want {
							t.Fatalf("footprint %d from (%d,%d) heading %d look %d: probe %+v, full reads %+v", foot, x, z, heading, cells, got, want)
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
		}
	}
	if free < 1000 || static < 1000 || occupied < 1000 {
		t.Fatalf("the run was one-sided: %d free, %d stopped by ground or the edge, %d by an occupant", free, static, occupied)
	}
}
