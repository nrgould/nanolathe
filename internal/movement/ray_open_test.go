package movement

import (
	"testing"

	"github.com/nanolathe-gg/nanolathe/internal/content"
	"github.com/nanolathe-gg/nanolathe/internal/pool"
	"github.com/nanolathe-gg/nanolathe/internal/world"
)

// The setup ray's readers answer whether the search's own read of an anchor
// is nonzero (ray_open.go). This locks each to its read for every anchor on
// and off the layer: under every mapping and learned view, with no own
// reading and with each unit's, with stale units, a building, steep and
// blocked ground about them, and for the view through friends under several
// wall tests, with one footprint memo for each sweep as one ray keeps it. It
// is this build's own storage contract, not a retail claim.
func TestRayReadersMatchTheSearchReads(t *testing.T) {
	p := Profile{FootPrintX: 2, FootPrintZ: 2, MaxWaterDepth: 12, MinWaterDepth: -10000, MaxSlope: 50, BadSlope: 25, MaxWaterSlope: 30, BadWaterSlope: 15}
	terrain := layerTerrain(40, 40, 0)
	setDerived(terrain, 8, 13, 30, 60) // steep
	setDerived(terrain, 13, 9, 0, 200) // blocked
	for z := int32(20); z < 30; z++ {
		setDerived(terrain, 22, z, 0, 200)
	}
	grid := NewOccupancyGrid()
	sys := NewSystem(terrain, p, grid)
	w := newMovementFixtureWorld(10)
	sys.BindWorld(w)
	def := setScratchMovement(wiringDef(), p)
	var hs []pool.Handle
	for i, c := range [][2]int32{{10, 10}, {12, 12}, {8, 10}, {11, 14}, {20, 24}, {24, 26}, {30, 5}} {
		x, z := world.CellToWorld(c[0])+8<<16, world.CellToWorld(c[1])+8<<16
		h, err := w.Create(def, uint8(i%2), x, terrain.HeightAt(x, z), z)
		if err != nil {
			t.Fatal(err)
		}
		sys.EnsureUnit(w.Unit(h))
		hs = append(hs, h)
	}
	at := world.CellToWorld(16)
	building := &content.UnitDef{UnitName: "stationary", MaxDamage: 100, BMCode: 0, FootprintX: 2, FootprintZ: 2}
	hb, err := w.Create(building, 1, at, terrain.HeightAt(at, at), at)
	if err != nil {
		t.Fatal(err)
	}
	sys.EnsureUnit(w.Unit(hb))
	sys.BeginTick(200)
	layer := sys.ensureLayerRegistry().ReviseFor("", p, 0, 200) // every unit stale and walled
	// One unit fresh again with no restamp: the stamped layer and the own
	// reading's classification then disagree about it.
	layer.NoteCommit(hs[1], 200)

	owns := []*ownFootprint{nil}
	for _, h := range hs {
		if own := sys.ownFootprintFor(h, layer); own != nil {
			owns = append(owns, own)
		}
	}
	if len(owns) < 3 {
		t.Fatalf("only %d own readings: the units have no committed footprints", len(owns)-1)
	}
	learned := &LearnedTerrain{w: layer.W >> 1, h: layer.H >> 1, words: make([]uint16, int(layer.W>>1)*int(layer.H>>1))}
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
		{func(bx, bz int32) (uint16, bool) { return uint16(bx+bz) & 3, true }, learned},
		{func(bx, bz int32) (uint16, bool) { return uint16(bx+bz) & 3, (bx*bz)%5 != 0 }, learned},
		{func(bx, bz int32) (uint16, bool) { return 0, true }, learned},
	}
	keeps := []func(id int) bool{
		func(int) bool { return false },
		func(int) bool { return true },
		func(id int) bool { return id%2 == 0 },
	}
	fx, fz := p.FootPrintX, p.FootPrintZ
	saved := layer.mapping
	defer func() { layer.mapping = saved }()
	closed, open, rereadOpen := 0, 0, 0
	for vi, view := range views {
		layer.mapping = view.mapping
		for oi, own := range owns {
			for player := uint8(0); player < 2; player++ {
				for z := int32(-2); z < layer.H+2; z++ {
					for x := int32(-2); x < layer.W+2; x++ {
						want := layer.passableOwn(x, z, fx, fz, player, own) != LayerBlocked
						if got := layer.rayOpenLearned(x, z, fx, fz, player, nil, own); got != want {
							t.Fatalf("view %d, own %d, player %d: anchor (%d,%d): ray reads open=%v, passableOwn open=%v", vi, oi, player, x, z, got, want)
						}
						want = layer.passableLearned(x, z, fx, fz, player, view.learned, own) != LayerBlocked
						if got := layer.rayOpenLearned(x, z, fx, fz, player, view.learned, own); got != want {
							t.Fatalf("view %d, own %d, player %d: anchor (%d,%d): ray reads open=%v, passableLearned open=%v", vi, oi, player, x, z, got, want)
						}
						if want {
							open++
						} else {
							closed++
						}
					}
				}
				for ki, keep := range keeps {
					var cells rayCells
					for z := int32(-2); z < layer.H+2; z++ {
						for x := int32(-2); x < layer.W+2; x++ {
							want := layer.passableThrough(x, z, fx, fz, player, view.learned, keep, own) != LayerBlocked
							if got := layer.rayOpenThrough(x, z, fx, fz, player, view.learned, keep, own, &cells); got != want {
								t.Fatalf("view %d, own %d, player %d, keep %d: anchor (%d,%d): ray reads open=%v, passableThrough open=%v", vi, oi, player, ki, x, z, got, want)
							}
							if want && layer.passableOwn(x, z, fx, fz, player, own) == LayerBlocked {
								rereadOpen++
							}
						}
					}
				}
			}
		}
	}
	// The sweeps must meet closed and open anchors, and anchors only the
	// re-read through friends opens, or they prove little.
	if closed == 0 || open == 0 || rereadOpen == 0 {
		t.Fatalf("%d closed, %d open and %d re-read open anchors: the fixture does not exercise the readers", closed, open, rereadOpen)
	}
}
