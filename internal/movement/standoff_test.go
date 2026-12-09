package movement

import (
	"testing"

	"github.com/nanolathe-gg/nanolathe/internal/content"
	"github.com/nanolathe-gg/nanolathe/internal/orders"
	"github.com/nanolathe-gg/nanolathe/internal/pool"
	"github.com/nanolathe-gg/nanolathe/internal/sim/numeric"
	"github.com/nanolathe-gg/nanolathe/internal/sim/rng"
	"github.com/nanolathe-gg/nanolathe/internal/units"
	"github.com/nanolathe-gg/nanolathe/internal/world"
)

// standoffFixture is a lane one cell wide along row 10, from cell 1 to cell
// 18, with a bay two cells deep beside cells 7 to 9 of it: too shallow for the
// three-cell look a way round needs. Two units of one owner enter it from
// either end, the first at cell 3 bound east for cell 18 and the second at
// cell 14 bound west for cell 1, so that where they meet the first is the
// farther from its goal. The stepper re-publishes each route from where its
// unit stands, the fixture having no scheduler: straight to the goal from the
// lane, and from the bay by way of the lane two cells on.
func standoffFixture(t *testing.T, rules Rules) (sys *System, w *units.World, east, west pool.Handle, step func(tick uint32)) {
	t.Helper()
	profile := Profile{FootPrintX: 1, FootPrintZ: 1, MaxWaterDepth: 12, MinWaterDepth: -10000, MaxSlope: 255, MaxWaterSlope: 255}
	terrain := syntheticTerrainForIntegrate()
	for z := int32(0); z < 20; z++ {
		for x := int32(0); x < 20; x++ {
			open := z == 10 && x >= 1 && x <= 18 || (z == 11 || z == 12) && x == 8
			if !open {
				terrain.PlotAt(x, z).SetFeature(world.PlotFeatureVoid)
			}
		}
	}
	sys = NewSystem(terrain, profile, NewOccupancyGrid())
	sys.Rules = rules
	w = newMovementFixtureWorld(4)
	def := setScratchMovement(&content.UnitDef{
		UnitName: "standoff-test", FootprintX: 1, FootprintZ: 1, BMCode: 1, CanMove: true,
		MaxVelocity: 2 << 16, Acceleration: 1 << 15, BrakeRate: 1 << 15, TurnRate: 0x800,
	}, profile)
	row := world.CellToWorld(10) + 8<<16
	var err error
	if east, err = w.Create(def, 0, world.CellToWorld(3)+8<<16, 0, row); err != nil {
		t.Fatal(err)
	}
	if west, err = w.Create(def, 0, world.CellToWorld(14)+8<<16, 0, row); err != nil {
		t.Fatal(err)
	}
	sys.BindWorld(w)
	ends := map[pool.Handle]int32{east: 18*16 + 8, west: 1*16 + 8}
	for _, h := range []pool.Handle{east, west} {
		u := w.Unit(h)
		heading := uint16(0xC000) // east
		if h == west {
			heading = 0x4000
		}
		u.Move.Heading = heading
		u.Flags |= 1 << units.StandingMoveShift
		sys.EnsureUnit(u)
		handleRow(sys.Collisions, h).Heading = heading
		handleRow(sys.Steers, h).Heading, handleRow(sys.Steers, h).PendingHeading = heading, heading
		q := orders.QueueForUnit(u)
		q.SetBinding(orders.NewQueueBinding(orders.QueueBindingConfig{Lookup: w.Unit, World: &orders.WorldQueryAdapter{}}))
		q.Push(orders.Lookup("Move_Ground"), orders.Node{Owner: h, GoalX: numeric.Fixed(int64(ends[h]) << 16), GoalZ: row, GoalSupplied: true})
		head := q.Head()
		sys.InstallPointGoal(orders.PointGoalRequest{Owner: h, Node: head, X: head.GoalX, Z: head.GoalZ, Radius: 4})
		setHandleRow(&sys.activeOrders, h, &activeMove{order: head, token: 7})
	}
	rowZ := int32(row.Raw() >> 16)
	step = func(tick uint32) {
		for _, h := range []pool.Handle{east, west} {
			c := handleRow(sys.Collisions, h)
			here := Point{X: c.X >> 16, Z: c.Z >> 16}
			end := Point{X: ends[h], Z: rowZ}
			points := []Point{here, end}
			if c.CachedAnchor.Z != 10 {
				on := here.X + 32
				if h == west {
					on = here.X - 32
				}
				points = []Point{here, {X: on, Z: rowZ}, end}
			}
			handleRow(sys.Routes, h).PublishAtRevision(points, sys.staticObstacleRevision())
		}
		sys.BeginTick(tick)
		sys.StepUnit(east, tick)
		sys.StepUnit(west, tick)
		sys.EndTick(tick)
	}
	return sys, w, east, west, step
}

// Two friends meet head-on in a lane with a bay too shallow to go round by.
// Under Modern they refuse each other for a second, the one farther from its
// goal gives way into the bay, the other goes by, and both come to their
// goals; no tick finds them in one cell and neither random stream is drawn.
// Modern without this part, Strict 3.1, Community 3.9 and an unbound
// System refuse each other for good, as retail does [04 R-COLL-01 §1][04 R-COLL-01 §2], and write no
// standoff state.
func TestModernStandoffOneGivesWayAndStrictStaysPut(t *testing.T) {
	// Modern's other parts alone keep pressing: the bay is too shallow for
	// a way round.
	withoutStandoffs := modernTraffic
	withoutStandoffs.Standoff = 0
	for _, tc := range []struct {
		name  string
		rules Rules
		pass  bool
	}{
		{"unbound", nil, false},
		{"strict", StrictRules{}, false},
		{"community", CommunityRules{}, false},
		{"modern", &ModernRules{}, true},
		{"modern without standoffs", &trafficRules{traffic: withoutStandoffs}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rng.SeedGlobal(1, 1)
			sim, crt := *rng.Global.Sim, *rng.Global.Crt
			sys, w, east, west, step := standoffFixture(t, tc.rules)
			var yielder pool.Handle
			settled := 0
			var until uint32
			for tick := uint32(1); tick <= 600; tick++ {
				step(tick)
				ec, wc := handleRow(sys.Collisions, east), handleRow(sys.Collisions, west)
				if ec.CachedAnchor == wc.CachedAnchor {
					t.Fatalf("tick %d: the two share a cell", tick)
				}
				if ec.standoff.until != until {
					until = ec.standoff.until
					settled++
				}
				if yielder == 0 {
					if ec.standoff.side != 0 {
						yielder = east
					} else if wc.standoff.side != 0 {
						yielder = west
					}
				}
			}
			e, wu := w.Unit(east), w.Unit(west)
			passed := e.X > wu.X
			if passed != tc.pass {
				t.Fatalf("eastbound at x=%d, westbound at x=%d: passed=%v, want %v", e.X>>16, wu.X>>16, passed, tc.pass)
			}
			if tc.pass {
				if yielder != east {
					t.Fatalf("yielder %d, want the eastbound unit %d, the farther from its goal", yielder, east)
				}
				if settled != 1 {
					t.Fatalf("the pair was settled %d times, want once", settled)
				}
				if e.X < world.CellToWorld(16) || wu.X > world.CellToWorld(3) {
					t.Fatalf("eastbound at x=%d, westbound at x=%d: not at their goals", e.X>>16, wu.X>>16)
				}
			} else {
				for _, h := range []pool.Handle{east, west} {
					if handleRow(sys.Collisions, h).standoff != (standoffState{}) {
						t.Fatalf("%T wrote standoff state", tc.rules)
					}
				}
			}
			if *rng.Global.Sim != sim || *rng.Global.Crt != crt {
				t.Fatalf("%T drew randomness", tc.rules)
			}
		})
	}
}

// Strict 3.1, Community 3.9 and an unbound System answer no standoff policy,
// without allocating; Modern answers one second.
func TestStandoffAnswers(t *testing.T) {
	for _, r := range []Rules{nil, StrictRules{}, CommunityRules{}, &OverlapRules{}} {
		s := &System{Rules: r}
		var sink Traffic
		if allocs := testing.AllocsPerRun(100, func() { sink = s.rules().Traffic(s) }); allocs != 0 {
			t.Fatalf("%T: the answer allocated %v times", r, allocs)
		}
		if sink.Standoff != 0 {
			t.Fatalf("%T answers a standoff after %d ticks", r, sink.Standoff)
		}
	}
	if got := (&ModernRules{}).Traffic(nil).Standoff; got != 30 {
		t.Fatalf("Modern answers %d, want 30", got)
	}
}

// The yielder is the member farther from its goal, and of two as far the
// higher handle.
func TestStandoffYielderRule(t *testing.T) {
	sys, w, east, west, _ := standoffFixture(t, &ModernRules{})
	e, wu := w.Unit(east), w.Unit(west)
	// East is 15 cells from its goal and west 13.
	if !sys.standoffYieldsFirst(e, wu) || sys.standoffYieldsFirst(wu, e) {
		t.Fatal("the farther member does not give way")
	}
	wu.X = world.CellToWorld(16) + 8<<16 // 15 cells from cell 1
	hi, lo := e, wu
	if wu.Handle > e.Handle {
		hi, lo = wu, e
	}
	if !sys.standoffYieldsFirst(hi, lo) || sys.standoffYieldsFirst(lo, hi) {
		t.Fatal("of two as far, the higher handle does not give way")
	}
}
