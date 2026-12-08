package movement

import (
	"testing"

	"github.com/nanolathe-gg/nanolathe/internal/content"
	"github.com/nanolathe-gg/nanolathe/internal/world"
)

// The goal-sealed probe's re-read tests first the footprint cell that blocked
// an anchor last time. This locks it to the plain re-read for every anchor
// inside the restamp bound, with remembered cells left over from an earlier
// state of the map: after a building's stamp and removal, a mobile unit's,
// leftover slots under a dead identity, and a blocking feature written and
// cleared with no restamp at all, which is what must not matter. It is this
// build's own storage contract, not a retail claim.
func TestWitnessedRereadMatchesPlainReread(t *testing.T) {
	terrain := syntheticTerrainFlat()
	grid := NewOccupancyGrid()
	sys := NewSystem(terrain, wiringProfile, grid)
	w := newMovementFixtureWorld(8)
	sys.BindWorld(w)
	reg := sys.ensureLayerRegistry()
	layers := []*ClassLayer{reg.For("", wiringProfile), reg.For("kbot2", kbotsSS2), reg.For("spid3", spid3)}

	check := func(step string) int {
		t.Helper()
		blocked := 0
		// Twice: the first pass reads with the cells remembered before this
		// step, the second with the ones the first pass left.
		for pass := range 2 {
			blocked = 0
			for _, l := range layers {
				fx, fz := l.footprintSize()
				// One memo per sweep of a layer: nothing writes the map
				// during it, and the layer is wider than the memo's window,
				// so cells also meet on a shared slot.
				var cells cellMemo
				for z := int32(0); z+fz < l.H; z++ {
					for x := int32(0); x+fx < l.W; x++ {
						plain := false
						for cz := z; cz < z+fz && !plain; cz++ {
							for cx := x; cx < x+fx && !plain; cx++ {
								plain = l.staticCellBlocked(cx, cz, nil)
							}
						}
						if got := l.witnessedBlocked(x, z, fx, fz, nil); got != plain {
							t.Fatalf("%s, pass %d: footprint %dx%d anchor (%d,%d): witnessed blocked=%v, plain re-read blocked=%v", step, pass, fx, fz, x, z, got, plain)
						}
						if got := l.witnessedBlocked(x, z, fx, fz, &cells); got != plain {
							t.Fatalf("%s, pass %d: footprint %dx%d anchor (%d,%d): witnessed blocked=%v through the cell memo, plain re-read blocked=%v", step, pass, fx, fz, x, z, got, plain)
						}
						if plain {
							blocked++
						}
					}
				}
			}
		}
		// staticOpen is the witnessed static read's passable bit, under
		// every mapping and learned reading and off the layer's edge.
		for _, l := range layers {
			saved := l.mapping
			learned := &LearnedTerrain{w: l.W >> 1, h: l.H >> 1, words: make([]uint16, int(l.W>>1)*int(l.H>>1))}
			for i := range learned.words {
				learned.words[i] = uint16(i*7) & 3
			}
			views := []struct {
				mapping MappingWordSource
				learned *LearnedTerrain
			}{
				{nil, nil},
				{func(bx, bz int32) (uint16, bool) { return 0x3ff, true }, nil},
				{func(bx, bz int32) (uint16, bool) { return 0, true }, nil},
				{func(bx, bz int32) (uint16, bool) { return uint16(bx+bz) & 3, true }, nil},
				{func(bx, bz int32) (uint16, bool) { return uint16(bx+bz) & 3, (bx*bz)%5 != 0 }, learned},
				{func(bx, bz int32) (uint16, bool) { return 0, true }, learned},
			}
			fx, fz := l.Profile.FootPrintX, l.Profile.FootPrintZ
			for vi, view := range views {
				l.mapping = view.mapping
				for player := uint8(0); player < 2; player++ {
					var cells cellMemo
					for z := int32(-2); z < l.H+2; z++ {
						for x := int32(-2); x < l.W+2; x++ {
							want := l.staticPassableWitnessed(x, z, fx, fz, player, view.learned) != LayerBlocked
							if got := l.staticOpen(x, z, fx, fz, player, view.learned, &cells); got != want {
								t.Fatalf("%s, view %d, player %d: anchor (%d,%d): staticOpen %v, static read passable %v", step, vi, player, x, z, got, want)
							}
						}
					}
				}
			}
			l.mapping = saved
		}
		return blocked
	}
	base := check("allocation")

	sys.BeginTick(41)
	at := world.CellToWorld(12)
	building := &content.UnitDef{UnitName: "stationary", MaxDamage: 100, BMCode: 0, FootprintX: 2, FootprintZ: 2}
	hb, err := w.Create(building, 0, at, terrain.HeightAt(at, at), at)
	if err != nil {
		t.Fatalf("create building: %v", err)
	}
	sys.EnsureUnit(w.Unit(hb))
	withBuilding := check("building stamp")
	if withBuilding <= base {
		t.Fatalf("building stamp blocked %d anchors, no more than the %d before it", withBuilding, base)
	}

	at2 := world.CellToWorld(6)
	hm, err := w.Create(wiringDef(), 0, at2, terrain.HeightAt(at2, at2), at2)
	if err != nil {
		t.Fatalf("create mobile: %v", err)
	}
	sys.EnsureUnit(w.Unit(hm))
	if got := check("mobile stamp"); got != withBuilding {
		t.Fatalf("mobile stamp changed the static view: %d blocked anchors, want %d", got, withBuilding)
	}

	// Written straight to the plot: no restamp, no notification.
	terrain.FeatureDefs = []*content.FeatureDef{{DefinitionHeader: content.DefinitionHeader{CanonicalKey: "rock"}, Blocking: true, FootprintX: 1, FootprintZ: 1}}
	if err := terrain.StampFeatureRect(3, 3, 0, 1, 1); err != nil {
		t.Fatal(err)
	}
	withFeature := check("feature stamp")
	if withFeature <= withBuilding {
		t.Fatalf("feature stamp blocked %d anchors, no more than the %d before it", withFeature, withBuilding)
	}
	terrain.PlotAt(3, 3).SetFeature(world.PlotFeatureNone)
	if got := check("feature cleared"); got != withBuilding {
		t.Fatalf("clearing the feature left %d blocked anchors, want %d", got, withBuilding)
	}

	sys.ForgetUnit(hb)
	if got := check("building removal"); got >= withBuilding {
		t.Fatalf("building removal left %d blocked anchors, no fewer than %d", got, withBuilding)
	}
	sys.ForgetUnit(hm)
	afterRemoval := check("mobile removal")

	// Slots left under a dead unit's identity block like a building's until
	// a unit with a mover takes that identity.
	if !grid.Stamp(Cell{X: 15, Z: 4}, 2, 2, int(hm)) {
		t.Fatal("stamping the leftover slots failed")
	}
	withStale := check("leftover slots")
	if withStale <= afterRemoval {
		t.Fatalf("leftover slots blocked %d anchors, no more than the %d before them", withStale, afterRemoval)
	}
	sys.EnsureUnit(w.Unit(hm))
	check("identity reused by a mobile")
	sys.ForgetUnit(hm)
	check("reusing mobile removed")
}
