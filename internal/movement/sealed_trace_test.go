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
// stamped and cleared, mapping words and learned blocks gained and lost
// under two owners, and goals of each kind. It also shows that both paths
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
	// A mapping view the run edits: each tile's word, and whether the grid
	// answers for it at all.
	const tiles = size / 2
	words := make([]uint16, tiles*tiles)
	answers := make([]bool, tiles*tiles)
	mapping := func(bx, bz int32) (uint16, bool) {
		if bx < 0 || bz < 0 || bx >= tiles || bz >= tiles {
			return 0, false
		}
		return words[bz*tiles+bx], answers[bz*tiles+bx]
	}
	learned := &LearnedTerrain{w: tiles, h: tiles, words: make([]uint16, tiles*tiles)}
	rng := rand.New(rand.NewPCG(7, 11))
	for i := range words {
		for owner := range 2 {
			if rng.IntN(4) != 0 {
				words[i] |= 1 << owner
			}
			if rng.IntN(3) == 0 {
				learned.words[i] |= 1 << owner
			}
		}
		answers[i] = rng.IntN(10) != 0
	}
	type probedLayer struct {
		l      *ClassLayer
		fx, fz int16
	}
	layers := []probedLayer{
		{reg.For("", wiringProfile), wiringProfile.FootPrintX, wiringProfile.FootPrintZ},
		{reg.For("kbot2", kbotsSS2), kbotsSS2.FootPrintX, kbotsSS2.FootPrintZ},
		{reg.For("spid3", spid3), spid3.FootPrintX, spid3.FootPrintZ},
		// A footprint of 256 cells, which the re-read reads with no
		// remembered cell.
		{reg.For("huge16", huge16), huge16.FootPrintX, huge16.FootPrintZ},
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
		layer   int
		start   path.Cell
		goal    path.Goal
		owner   uint8
		learned *LearnedTerrain
	}
	askers := make([]asker, 9)
	for i := range askers {
		askers[i] = asker{layer: i % len(layers), start: cell(), goal: newGoal(), owner: uint8(i % 2)}
		if i%3 == 0 {
			askers[i].learned = learned
		}
	}
	type stamp struct {
		at Cell
		id int
	}
	var stamps []stamp
	max := path.Cell{X: size - 1, Z: size - 1}
	var reused, walked, sealed, open, held, broken int
	var unstamped []path.Cell
	ask := func(step, i int) {
		t.Helper()
		a := &askers[i]
		pl := layers[a.layer]
		want, _ := path.ProbeGoalSealed(a.start, a.goal, true, path.Rect{Max: max}, func(c path.Cell) uint8 {
			return pl.l.staticPassable(c.X, c.Z, pl.fx, pl.fz, a.owner, a.learned)
		}, nil)
		key := sealedKey{layer: pl.l, learned: a.learned, start: a.start, max: max, footX: pl.fx, footZ: pl.fz, owner: a.owner}
		// The comparison itself, against every kept question asked of the
		// plain static view: a changed answer need not change the verdict.
		if h := i + 1; h < len(sys.sealedTraces) && sys.sealedTraces[h].live && sys.sealedTraces[h].key == key {
			tr := &sys.sealedTraces[h]
			cells := a.goal.Enumerate(nil)
			want := a.goal.StartSatisfied(a.start) == tr.satisfied && len(cells) == len(tr.cells)
			for j := 0; want && j < len(cells); j++ {
				want = cells[j] == tr.cells[j]
			}
			for _, q := range tr.asks {
				c := path.Cell{X: int32(q.x), Z: int32(q.z)}
				open := pl.l.staticPassable(c.X, c.Z, pl.fx, pl.fz, a.owner, a.learned) != LayerBlocked
				if open != q.open || open && a.goal.H(c) != q.h {
					want = false
				}
			}
			if got := sys.sealedTraceHolds(tr, a.goal); got != want {
				t.Fatalf("step %d, asker %d from %v: kept probe holds=%v, its questions asked of the static view hold=%v", step, i, a.start, got, want)
			}
			if want {
				held++
			} else {
				broken++
			}
		}
		got, kept := sys.sealedProbe(pool.Handle(i+1), key, a.goal)
		if got != want {
			t.Fatalf("step %d, asker %d from %v: probe %+v, full probe %+v", step, i, a.start, got, want)
		}
		if kept {
			reused++
		} else {
			walked++
			if tr := &sys.sealedTraces[i+1]; tr.live {
				footprintCells(t, pl.l, tr)
			}
		}
		if got.Sealed {
			sealed++
		} else {
			open++
		}
	}
	for step := range 8000 {
		// The mapping view is bound for most of the run and unbound for a
		// stretch of it.
		if step%2000 == 0 {
			reg.BindMappingWord(mapping)
		} else if step%2000 == 1500 {
			for _, pl := range layers {
				pl.l.mapping = nil
			}
		}
		switch rng.IntN(20) {
		case 14:
			// Owners gain or lose tiles' mapping bits, half the time over
			// the box.
			for range 1 + rng.IntN(8) {
				i := rng.IntN(len(words))
				if rng.IntN(2) == 0 {
					i = (13+rng.IntN(9))*tiles + 13 + rng.IntN(9)
				}
				words[i] ^= 1 << rng.IntN(2)
			}
		case 15:
			// The grid stops or starts answering for a tile.
			i := rng.IntN(len(answers))
			answers[i] = !answers[i]
		case 16:
			// Owners learn tiles, or forget learned ones.
			for range 1 + rng.IntN(8) {
				learned.words[rng.IntN(len(learned.words))] ^= 1 << rng.IntN(2)
			}
		case 17:
			// A rock beside the box's wall or in it, or by the map's far
			// edges, written or cleared with no restamp: the stamped
			// values say nothing of it.
			c := path.Cell{X: 26 + rng.Int32N(17), Z: 26 + rng.Int32N(17)}
			if rng.IntN(2) == 0 {
				c.X = size - 1 - rng.Int32N(4)
			}
			on := terrain.PlotAt(c.X, c.Z).Feature() == world.PlotFeatureNone
			setFeature(c.X, c.Z, on)
			if !on {
				unstamped = append(unstamped, c)
			}
		case 19:
			// A rock cleared with no restamp comes back with none, after
			// probes that read the ground under it open while it stayed
			// stamped blocked.
			if n := len(unstamped); n > 0 {
				c := unstamped[n-1]
				unstamped = unstamped[:n-1]
				setFeature(c.X, c.Z, true)
			}
		case 18:
			// A wall rock cleared with a restamp and written back with
			// none: its anchors are stamped open over a blocked footprint.
			c := path.Cell{X: 28 + rng.Int32N(13), Z: 28}
			if rng.IntN(2) == 0 {
				c.X, c.Z = 28, c.X
			}
			setFeature(c.X, c.Z, false)
			restamp()
			setFeature(c.X, c.Z, true)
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
	if reused < 1000 || walked < 1000 || sealed < 100 || open < 1000 || held < 1000 || broken < 1000 {
		t.Fatalf("the run was one-sided: %d probes reused, %d walked, %d sealed, %d open; kept questions held %d times, broke %d", reused, walked, sealed, open, held, broken)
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

// footprintCells checks what a freshly written trace keeps for its anchors:
// each blocked one inside the restamp bound has a kept cell under its
// footprint, every kept cell blocks now and every clear cell does not, as
// when the probe read them, and an anchor marked clear has its whole
// footprint on the clear list.
func footprintCells(t *testing.T, l *ClassLayer, tr *sealedTrace) {
	t.Helper()
	kept := make(map[uint32]bool, len(tr.blocks))
	for _, c := range tr.blocks {
		kept[c] = true
		if !l.staticCellBlocked(int32(c&0xffff), int32(c>>16), nil) {
			t.Fatalf("kept cell (%d,%d) does not block", c&0xffff, c>>16)
		}
	}
	clear := make(map[uint32]bool, len(tr.clear))
	for _, c := range tr.clear {
		clear[c] = true
		if l.staticCellBlocked(int32(c&0xffff), int32(c>>16), nil) {
			t.Fatalf("clear cell (%d,%d) blocks", c&0xffff, c>>16)
		}
	}
	fx, fz := l.footprintSize()
	for _, a := range tr.asks {
		x, z := int32(a.x), int32(a.z)
		if a.clear {
			if !a.open || x+fx >= l.W || z+fz >= l.H {
				t.Fatalf("anchor (%d,%d) open=%v has clear cells", x, z, a.open)
			}
			for i := int32(0); i < fx*fz; i++ {
				if !clear[uint32(z+i/fx)<<16|uint32(x+i%fx)] {
					t.Fatalf("clear anchor (%d,%d) has a footprint cell off the clear list", x, z)
				}
			}
		}
		if a.open || x+fx >= l.W || z+fz >= l.H {
			continue
		}
		under := false
		for i := int32(0); i < fx*fz && !under; i++ {
			under = kept[uint32(z+i/fx)<<16|uint32(x+i%fx)]
		}
		if !under {
			t.Fatalf("blocked anchor (%d,%d) has no kept cell under its %dx%d footprint", x, z, fx, fz)
		}
	}
}

// huge16 is a class whose footprint is sixteen cells square.
var huge16 = Profile{FootPrintX: 16, FootPrintZ: 16, MaxWaterDepth: 12, MinWaterDepth: -10000, MaxSlope: 50, BadSlope: 25, MaxWaterSlope: 30, BadWaterSlope: 15}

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

// BenchmarkSealedTraceHolds re-asks kept goal-sealed probes over a field of
// rock walls and buildings with a mapping view bound, and reports the cost
// of one question.
func BenchmarkSealedTraceHolds(b *testing.B) {
	const size = 128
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
	words := make([]uint16, (size/2)*(size/2))
	for i := range words {
		if i%7 != 0 {
			words[i] = 1
		}
	}
	reg.BindMappingWord(func(bx, bz int32) (uint16, bool) {
		i := bz*(size/2) + bx
		if bx < 0 || bz < 0 || int(i) >= len(words) {
			return 0, false
		}
		return words[i], true
	})
	rng := rand.New(rand.NewPCG(3, 5))
	for range 60 {
		x, z := rng.Int32N(size-12), rng.Int32N(size-12)
		n := 4 + rng.Int32N(8)
		for i := int32(0); i < n; i++ {
			if err := terrain.StampFeatureRect(x+i, z, 0, 1, 1); err != nil {
				b.Fatal(err)
			}
			if err := terrain.StampFeatureRect(x, z+i, 0, 1, 1); err != nil {
				b.Fatal(err)
			}
		}
	}
	for i := range 40 {
		grid.Stamp(Cell{X: rng.Int32N(size - 4), Z: rng.Int32N(size - 4)}, 3, 3, 500+i)
	}
	layers := []*ClassLayer{reg.For("", wiringProfile), reg.For("kbot2", kbotsSS2), reg.For("spid3", spid3)}
	for _, l := range layers {
		l.RestampRect(0, 0, l.W-1, l.H-1)
	}
	type asker struct {
		key  sealedKey
		goal path.Goal
	}
	var askers []asker
	max := path.Cell{X: size - 1, Z: size - 1}
	for i := range 64 {
		l := layers[i%len(layers)]
		start := path.Cell{X: rng.Int32N(size), Z: rng.Int32N(size)}
		goal := path.AnnulusGoal(path.Cell{X: rng.Int32N(size), Z: rng.Int32N(size)}, 2, 4)
		askers = append(askers, asker{sealedKey{layer: l, start: start, max: max, footX: l.FootPrintX, footZ: l.FootPrintZ}, goal})
	}
	asks := 0
	for i, a := range askers {
		sys.sealedProbe(pool.Handle(i+1), a.key, a.goal)
		if _, kept := sys.sealedProbe(pool.Handle(i+1), a.key, a.goal); !kept {
			b.Fatalf("asker %d: the kept probe was not reused", i)
		}
		asks += len(sys.sealedTraces[i+1].asks)
	}
	b.ResetTimer()
	for b.Loop() {
		for i, a := range askers {
			sys.sealedProbe(pool.Handle(i+1), a.key, a.goal)
		}
	}
	b.ReportMetric(float64(b.Elapsed().Nanoseconds())/float64(b.N)/float64(asks), "ns/ask")
	b.ReportMetric(float64(asks)/float64(len(askers)), "asks/probe")
}
