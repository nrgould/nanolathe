package movement

import (
	"testing"

	"github.com/nanolathe-gg/nanolathe/internal/content"
	"github.com/nanolathe-gg/nanolathe/internal/world"
)

// The goal-sealed probe asks about an anchor once and answers it again from
// the probe's own memory. This locks that read to the plain static view for
// every anchor on the layer and a ring off it, asked once and again, and
// shows that nothing is kept from one probe to the next: a map that changes
// between two probes is read afresh by the second, also across a wrap of the
// probe counter. It is this build's own storage contract, not a retail claim.
func TestProbedReadMatchesStaticRead(t *testing.T) {
	terrain := syntheticTerrainFlat()
	grid := NewOccupancyGrid()
	sys := NewSystem(terrain, wiringProfile, grid)
	w := newMovementFixtureWorld(8)
	sys.BindWorld(w)
	reg := sys.ensureLayerRegistry()
	type probedLayer struct {
		l      *ClassLayer
		fx, fz int16
	}
	layers := []probedLayer{
		{reg.For("", wiringProfile), wiringProfile.FootPrintX, wiringProfile.FootPrintZ},
		{reg.For("kbot2", kbotsSS2), kbotsSS2.FootPrintX, kbotsSS2.FootPrintZ},
		{reg.For("spid3", spid3), spid3.FootPrintX, spid3.FootPrintZ},
	}

	check := func(step string) int {
		t.Helper()
		blocked := 0
		for _, pl := range layers {
			l := pl.l
			l.beginProbe()
			for pass := range 2 {
				for z := int32(-2); z < l.H+2; z++ {
					for x := int32(-2); x < l.W+2; x++ {
						want := l.staticPassable(x, z, pl.fx, pl.fz, 0, nil)
						got, first := l.staticPassableProbed(x, z, pl.fx, pl.fz, 0, nil)
						if got != want {
							t.Fatalf("%s, pass %d: anchor (%d,%d): probed read %d, static read %d", step, pass, x, z, got, want)
						}
						onLayer := x >= 0 && z >= 0 && x < l.W && z < l.H
						if first != (pass == 0 || !onLayer) {
							t.Fatalf("%s, pass %d: anchor (%d,%d): first = %v", step, pass, x, z, first)
						}
						if pass == 0 && want == LayerBlocked {
							blocked++
						}
					}
				}
			}
		}
		return blocked
	}
	restamp := func() {
		for _, pl := range layers {
			pl.l.RestampRect(0, 0, pl.l.W-1, pl.l.H-1)
		}
	}
	restamp()
	base := check("allocation")

	sys.BeginTick(41)
	at := world.CellToWorld(12)
	building := &content.UnitDef{UnitName: "stationary", MaxDamage: 100, BMCode: 0, FootprintX: 2, FootprintZ: 2}
	hb, err := w.Create(building, 0, at, terrain.HeightAt(at, at), at)
	if err != nil {
		t.Fatalf("create building: %v", err)
	}
	sys.EnsureUnit(w.Unit(hb))
	restamp()
	withBuilding := check("building stamp")
	if withBuilding <= base {
		t.Fatalf("building stamp blocked %d anchors, no more than the %d before it", withBuilding, base)
	}

	// Within one probe the first answer stands; the next probe reads the map.
	l := layers[0].l
	l.beginProbe()
	anchor := Cell{X: 3, Z: 3}
	before, _ := l.staticPassableProbed(anchor.X, anchor.Z, layers[0].fx, layers[0].fz, 0, nil)
	terrain.FeatureDefs = []*content.FeatureDef{{DefinitionHeader: content.DefinitionHeader{CanonicalKey: "rock"}, Blocking: true, FootprintX: 1, FootprintZ: 1}}
	if err := terrain.StampFeatureRect(3, 3, 0, 1, 1); err != nil {
		t.Fatal(err)
	}
	restamp()
	if l.staticPassable(anchor.X, anchor.Z, layers[0].fx, layers[0].fz, 0, nil) == before {
		t.Fatal("the feature did not change the anchor's static read; the step proves nothing")
	}
	if got, first := l.staticPassableProbed(anchor.X, anchor.Z, layers[0].fx, layers[0].fz, 0, nil); got != before || first {
		t.Fatalf("an anchor asked again in one probe answered %d (first %v), first answer %d", got, first, before)
	}
	withFeature := check("feature stamp")
	if withFeature <= withBuilding {
		t.Fatalf("feature stamp blocked %d anchors, no more than the %d before it", withFeature, withBuilding)
	}

	// A probe counter about to wrap clears the storage first: what was kept
	// under the number the counter restarts at must not answer. The feature
	// is cleared with no restamp, so the layers still say blocked and the
	// re-read has to find the cell free.
	for _, pl := range layers {
		pl.l.probedGen = 0
	}
	check("counter restarted")
	for _, pl := range layers {
		pl.l.probedGen = 1<<24 - 1
	}
	terrain.PlotAt(3, 3).SetFeature(world.PlotFeatureNone)
	if got := check("counter wrapped"); got != withBuilding {
		t.Fatalf("after the wrap %d anchors are blocked, want the %d of the building alone", got, withBuilding)
	}
	if layers[0].l.probedGen != 1 {
		t.Fatalf("probe counter is %d after the wrap, want 1", layers[0].l.probedGen)
	}
	sys.ForgetUnit(hb)
	restamp()
	if got := check("emptied"); got != base {
		t.Fatalf("the emptied map has %d blocked anchors, want %d", got, base)
	}
}
