package movement

import (
	"math/rand/v2"
	"testing"

	"github.com/nanolathe-gg/nanolathe/internal/content"
	"github.com/nanolathe-gg/nanolathe/internal/path"
	"github.com/nanolathe-gg/nanolathe/internal/pool"
	"github.com/nanolathe-gg/nanolathe/internal/world"
)

// A unit's goal-sealed probe is answered from its last one when the goal and
// the map give that probe's answers to that probe's questions. This locks the
// answer to the full probe over the plain static view, probe for probe, while
// the map, the start and the goal change at random between them: blocking
// features written with and without a restamp, occupancy with no mover
// stamped and cleared, and goals of each kind. It also shows that both paths
// ran and both verdicts occurred, and that a probe with no trace to keep is
// still the full probe. It is this build's own storage contract, not a
// retail claim.
func TestSealedProbeTraceMatchesFullProbe(t *testing.T) {
	const size = 48
	terrain := &world.Terrain{CellW: size, CellH: size, Plot: make([]world.PlotCell, size*size)}
	for i := range terrain.Plot {
		terrain.Plot[i].SetFeature(world.PlotFeatureNone)
		terrain.Plot[i].SetHeight(10)
		terrain.Plot[i].SetMinHeight(10)
		terrain.Plot[i].SetMaxHeight(10)
	}
	terrain.FeatureDefs = []*content.FeatureDef{{DefinitionHeader: content.DefinitionHeader{CanonicalKey: "rock"}, Blocking: true, FootprintX: 1, FootprintZ: 1}}
	grid := NewOccupancyGrid()
	sys := NewSystem(terrain, wiringProfile, grid)
	sys.BindWorld(newMovementFixtureWorld(8))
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
	restamp := func() {
		for _, pl := range layers {
			pl.l.RestampRect(0, 0, pl.l.W-1, pl.l.H-1)
		}
	}
	setFeature := func(x, z int32, on bool) {
		if on {
			if err := terrain.StampFeatureRect(x, z, 0, 1, 1); err != nil {
				t.Fatal(err)
			}
			return
		}
		terrain.PlotAt(x, z).SetFeature(world.PlotFeatureNone)
	}
	// A closed box of rock: a goal inside it is sealed until a gap opens.
	for i := int32(28); i <= 40; i++ {
		setFeature(i, 28, true)
		setFeature(i, 40, true)
		setFeature(28, i, true)
		setFeature(40, i, true)
	}
	restamp()

	rng := rand.New(rand.NewPCG(7, 11))
	cell := func() path.Cell { return path.Cell{X: rng.Int32N(size), Z: rng.Int32N(size)} }
	newGoal := func() path.Goal {
		c := cell()
		switch rng.IntN(4) {
		case 0:
			return path.AnnulusGoal(c, 2, 4)
		case 1:
			return path.RectPerimeterGoal(path.Rect{Min: c, Max: path.Cell{X: c.X + 3, Z: c.Z + 2}})
		case 2:
			return path.PointGoal(c, 2)
		default:
			return path.PointGoal(c, 0)
		}
	}
	type asker struct {
		layer int
		start path.Cell
		goal  path.Goal
	}
	askers := make([]asker, 9)
	for i := range askers {
		askers[i] = asker{layer: i % len(layers), start: cell(), goal: newGoal()}
	}
	type stamp struct {
		at Cell
		id int
	}
	var stamps []stamp
	max := path.Cell{X: size - 1, Z: size - 1}
	var reused, walked, sealed, open int
	ask := func(step, i int) {
		t.Helper()
		a := &askers[i]
		pl := layers[a.layer]
		want, _ := path.ProbeGoalSealed(a.start, a.goal, true, path.Rect{Max: max}, func(c path.Cell) uint8 {
			return pl.l.staticPassable(c.X, c.Z, pl.fx, pl.fz, 0, nil)
		}, nil)
		got, kept := sys.sealedProbe(pool.Handle(i+1), sealedKey{layer: pl.l, start: a.start, max: max, footX: pl.fx, footZ: pl.fz}, a.goal)
		if got != want {
			t.Fatalf("step %d, asker %d from %v: probe %+v, full probe %+v", step, i, a.start, got, want)
		}
		if kept {
			reused++
		} else {
			walked++
		}
		if got.Sealed {
			sealed++
		} else {
			open++
		}
	}
	for step := range 8000 {
		switch rng.IntN(14) {
		case 0, 1:
			c := cell()
			setFeature(c.X, c.Z, true)
			if rng.IntN(3) != 0 {
				restamp()
			}
		case 2:
			c := cell()
			setFeature(c.X, c.Z, false)
			if rng.IntN(3) != 0 {
				restamp()
			}
		case 3:
			// Open or close one cell of the box's wall.
			setFeature(28+rng.Int32N(13), 28, rng.IntN(2) == 0)
			restamp()
		case 4:
			s := stamp{at: Cell{X: rng.Int32N(size - 2), Z: rng.Int32N(size - 2)}, id: 500 + len(stamps)}
			if grid.Stamp(s.at, 2, 2, s.id) {
				stamps = append(stamps, s)
				restamp()
			}
		case 5:
			if n := len(stamps); n > 0 {
				k := rng.IntN(n)
				grid.Clear(stamps[k].at, 2, 2, stamps[k].id)
				stamps[k] = stamps[n-1]
				stamps = stamps[:n-1]
				restamp()
			}
		case 6:
			if a := &askers[rng.IntN(len(askers))]; rng.IntN(3) == 0 {
				a.layer = rng.IntN(len(layers))
			} else {
				a.start = cell()
			}
		case 8:
			// The same cells under another heuristic.
			a := &askers[rng.IntN(len(askers))]
			if tilted, ok := a.goal.(tiltedGoal); ok {
				a.goal = tilted.Goal
			} else {
				a.goal = tiltedGoal{Goal: a.goal, west: rng.IntN(2) == 0, here: rng.IntN(4) == 0}
			}
		case 9:
			// Fewer cells under the same heuristic, and back.
			a := &askers[rng.IntN(len(askers))]
			if halved, ok := a.goal.(halvedGoal); ok {
				a.goal = halved.Goal
			} else {
				a.goal = halvedGoal{a.goal}
			}
		case 7:
			a := &askers[rng.IntN(len(askers))]
			a.goal = newGoal()
			if rng.IntN(2) == 0 {
				// Inside the box, from outside it.
				a.goal = path.PointGoal(path.Cell{X: 34, Z: 34}, 0)
				a.start = path.Cell{X: rng.Int32N(20), Z: rng.Int32N(20)}
			}
		}
		for i := range askers {
			if rng.IntN(3) != 0 {
				ask(step, i)
			}
		}
	}
	if reused < 1000 || walked < 1000 || sealed < 100 || open < 1000 {
		t.Fatalf("the run was one-sided: %d probes reused, %d walked, %d sealed, %d open", reused, walked, sealed, open)
	}

	// The count of questions kept is the live traces' own.
	kept := func() int {
		n := 0
		for i := range sys.sealedTraces {
			if tr := &sys.sealedTraces[i]; tr.live {
				n += len(tr.asks)
			}
		}
		return n
	}
	if n := kept(); n != sys.sealedAsksLive || n == 0 {
		t.Fatalf("live traces hold %d questions, the count says %d", n, sys.sealedAsksLive)
	}
	// With no room for a trace every probe is the full one.
	sys.sealedAsksLive += sealedTraceBudget
	reusedBefore := reused
	askers[0].start = path.Cell{X: 2, Z: 3}
	for range 3 {
		ask(-1, 0)
	}
	if reused != reusedBefore {
		t.Fatal("a probe with no room for a trace was answered from one")
	}
	sys.sealedAsksLive -= sealedTraceBudget
	if n := kept(); n != sys.sealedAsksLive {
		t.Fatalf("live traces hold %d questions, the count says %d", n, sys.sealedAsksLive)
	}
	for i := range askers {
		sys.forgetSealedTrace(pool.Handle(i + 1))
	}
	sys.forgetSealedTrace(9999)
	if sys.sealedAsksLive != 0 {
		t.Fatalf("%d questions counted after every trace was dropped", sys.sealedAsksLive)
	}
}

// tiltedGoal is a goal with its heuristic leaning to one side of the map, and
// with here set one that every start satisfies. The cells are the inner
// goal's.
type tiltedGoal struct {
	path.Goal
	west, here bool
}

func (g tiltedGoal) StartSatisfied(c path.Cell) bool { return g.here || g.Goal.StartSatisfied(c) }

func (g tiltedGoal) H(c path.Cell) int32 {
	h := g.Goal.H(c)
	if h == 0 {
		return 0
	}
	if g.west {
		return h + c.X
	}
	return h + 64 - c.X
}

// halvedGoal is a goal that enumerates only the second half of its cells:
// the heuristic and the start test are the inner goal's.
type halvedGoal struct{ path.Goal }

func (g halvedGoal) Enumerate(out []path.Cell) []path.Cell {
	n := len(out)
	out = g.Goal.Enumerate(out)
	cells := out[n:]
	return append(out[:n], cells[len(cells)/2:]...)
}
