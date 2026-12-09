package movement

import (
	"testing"

	"github.com/nanolathe-gg/nanolathe/internal/content"
	"github.com/nanolathe-gg/nanolathe/internal/orders"
	"github.com/nanolathe-gg/nanolathe/internal/pool"
	"github.com/nanolathe-gg/nanolathe/internal/world"
)

// Nanolathe Modern policy: a held follower waits for its way to change
// (docs/DESIGN_MOVEMENT_PATH.md "Modern prompt re-routing", "Held
// followers").

// heldFollowerFixture is a follower refused by a mobile unit, standing at the
// start of the route a search gave it, and last admitted at tick 110 without
// having changed cells since.
func heldFollowerFixture(t *testing.T) (*System, pool.Handle, pool.Handle) {
	t.Helper()
	terrain := syntheticTerrainForIntegrate()
	sys := NewSystem(terrain, wiringProfile, NewOccupancyGrid())
	w := newMovementFixtureWorld(10)
	sys.BindWorld(w)
	var hs [2]pool.Handle
	for i, x := range []int32{5, 6} {
		wx, wz := world.CellToWorld(x), world.CellToWorld(5)
		h, err := w.Create(wiringDef(), 0, wx, terrain.HeightAt(wx, wz), wz)
		if err != nil {
			t.Fatal(err)
		}
		sys.EnsureUnit(w.Unit(h))
		hs[i] = h
	}
	follower, blocker := hs[0], hs[1]
	coll := handleRow(sys.Collisions, follower)
	coll.Blocked, coll.BlockerID, coll.LastStampTick = true, int(blocker), 100
	a := coll.CachedAnchor
	route := handleRow(sys.Routes, follower)
	route.Points[0] = Point{X: (int32(int16(a.X*2)) + int32(wiringProfile.FootPrintX)) * 8, Z: (int32(int16(a.Z*2)) + int32(wiringProfile.FootPrintZ)) * 8}
	route.Points[1] = Point{X: route.Points[0].X + 64, Z: route.Points[0].Z}
	route.Count, route.Active, route.WantsRepath, route.LastRequestTick = 2, true, true, 110
	return sys, follower, blocker
}

// A held follower is admitted again when the unit that refused its step would
// be walled — thirty-one ticks after that unit's last commit — no earlier than
// fifteen ticks and no later than sixty after its last admission; any
// follower that is not held keeps fifteen, and Strict 3.1 and Community 3.9
// keep sixty.
func TestModernHeldFollowerWaitsForTheUnitInItsWay(t *testing.T) {
	m := &ModernRules{}
	for _, tc := range []struct {
		name   string
		change func(s *System, follower, blocker pool.Handle)
		want   uint32
	}{
		{"walled within fifteen", func(s *System, _, b pool.Handle) { handleRow(s.Collisions, b).LastStampTick = 94 }, 15},
		{"walled at sixteen", func(s *System, _, b pool.Handle) { handleRow(s.Collisions, b).LastStampTick = 95 }, 16},
		{"walled at twenty-one", func(s *System, _, b pool.Handle) { handleRow(s.Collisions, b).LastStampTick = 100 }, 21},
		{"walled beyond sixty", func(s *System, _, b pool.Handle) { handleRow(s.Collisions, b).LastStampTick = 150 }, 60},
		{"moved since its admission", func(s *System, f, b pool.Handle) {
			handleRow(s.Collisions, b).LastStampTick = 150
			handleRow(s.Collisions, f).LastStampTick = 111
		}, 15},
		{"refused by the ground", func(s *System, f, b pool.Handle) {
			handleRow(s.Collisions, b).LastStampTick = 150
			handleRow(s.Collisions, f).BlockerID = -1
		}, 15},
		{"refused by a building", func(s *System, _, b pool.Handle) {
			handleRow(s.Collisions, b).LastStampTick = 150
			handleRow(s.Collisions, b).Building = true
		}, 15},
		{"past its first waypoint", func(s *System, f, b pool.Handle) {
			handleRow(s.Collisions, b).LastStampTick = 150
			r := handleRow(s.Routes, f)
			r.Points[0] = r.Points[1]
		}, 15},
		{"not refused", func(s *System, f, b pool.Handle) {
			handleRow(s.Collisions, b).LastStampTick = 150
			handleRow(s.Collisions, f).Blocked = false
		}, 15},
	} {
		s, f, b := heldFollowerFixture(t)
		tc.change(s, f, b)
		if got := m.RepathDelay(s, int(f), 110); got != tc.want {
			t.Fatalf("%s: Modern delay %d, want %d", tc.name, got, tc.want)
		}
		for _, rules := range []Rules{StrictRules{}, CommunityRules{}} {
			if got := rules.RepathDelay(s, int(f), 110); got != 60 {
				t.Fatalf("%s: %T delay %d, want 60", tc.name, rules, got)
			}
		}
	}

	s, f, b := heldFollowerFixture(t)
	handleRow(s.Collisions, b).LastStampTick = 100
	s.Rules = m
	route := handleRow(s.Routes, f)
	if s.repathDue(route, int(f), 130) || !s.repathDue(route, int(f), 131) {
		t.Fatal("held follower: want refused at last+20 and admitted at last+21")
	}
	if allocs := testing.AllocsPerRun(200, func() { learnedRulesSink = s.repathDue(route, int(f), 125) }); allocs != 0 {
		t.Fatalf("the held due test allocates %v", allocs)
	}
	// The answer is read from committed state, so a switch needs nothing:
	// Strict applies retail's sixty from the next poll, and Modern resumes.
	s.Rules = StrictRules{}
	if s.repathDue(route, int(f), 169) || !s.repathDue(route, int(f), 170) {
		t.Fatal("Strict after Modern: want refused at last+59 and admitted at last+60")
	}
	s.Rules = m
	if !s.repathDue(route, int(f), 131) {
		t.Fatal("Modern after Strict: the held follower is not due when the unit in its way would be walled")
	}
}

// Nanolathe Modern policy: quiet refusal (docs/DESIGN_MOVEMENT_PATH.md
// "Modern quiet refusal").

// quietFixture is heldFollowerFixture under Modern, with the blocker's commit
// old enough that the held wait alone is fifteen.
func quietFixture(t *testing.T) (*System, pool.Handle, pool.Handle) {
	t.Helper()
	s, f, b := heldFollowerFixture(t)
	s.Rules = &ModernRules{}
	s.trafficNow = s.rules().Traffic(s)
	handleRow(s.Collisions, b).LastStampTick = 50
	return s, f, b
}

// admit is the poll's admission of f at tick: the back-off counts it, then
// the stamp is written.
func admit(s *System, f pool.Handle, tick uint32) {
	route := handleRow(s.Routes, f)
	s.noteQuietAdmission(f, route.LastRequestTick, tick)
	route.LastRequestTick = tick
}

// A follower the same unit keeps refusing from the same cell waits fifteen,
// thirty, then sixty ticks between admissions, and sixty after that; moving
// on, another unit refusing it, a new goal and an unrefused admission each
// start the run again. Strict 3.1 and Community 3.9 keep sixty and write no
// traffic state.
func TestModernQuietRepathBacksOff(t *testing.T) {
	s, f, b := quietFixture(t)
	route := handleRow(s.Routes, f)
	route.LastRequestTick = 0
	m := &ModernRules{}
	for i, want := range []uint32{15, 30, 60, 60, 60} {
		tick := uint32(110 + 60*i)
		admit(s, f, tick)
		if got := m.RepathDelay(s, int(f), tick); got != want {
			t.Fatalf("admission %d: delay %d, want %d", i, got, want)
		}
		if s.repathDue(route, int(f), tick+want-1) || !s.repathDue(route, int(f), tick+want) {
			t.Fatalf("admission %d: want refused at +%d and admitted at +%d", i, want-1, want)
		}
	}
	if allocs := testing.AllocsPerRun(200, func() { learnedRulesSink = s.repathDue(route, int(f), 400) }); allocs != 0 {
		t.Fatalf("the quiet due test allocates %v", allocs)
	}
	last := route.LastRequestTick
	for _, tc := range []struct {
		name   string
		change func(s *System)
	}{
		{"moved on", func(s *System) { handleRow(s.Collisions, f).LastStampTick = last + 1 }},
		{"another unit", func(s *System) { handleRow(s.Collisions, f).BlockerID = int(f) }},
		{"not refused", func(s *System) { handleRow(s.Collisions, f).Blocked = false }},
		{"a new goal", func(s *System) { s.clearQuiet(f) }},
		{"another admission stamp", func(s *System) { s.traffic[f].quietAt = last - 1 }},
	} {
		saved, savedColl := s.traffic[f], *handleRow(s.Collisions, f)
		tc.change(s)
		if got := m.RepathDelay(s, int(f), last); got != 15 {
			t.Fatalf("%s: delay %d, want 15", tc.name, got)
		}
		s.traffic[f], *handleRow(s.Collisions, f) = saved, savedColl
	}
	_ = b
	// A run broken by a cell change starts again at fifteen.
	handleRow(s.Collisions, f).LastStampTick = last + 5
	admit(s, f, last+60)
	if got := m.RepathDelay(s, int(f), last+60); got != 15 {
		t.Fatalf("after moving: delay %d, want 15", got)
	}

	for _, rules := range []Rules{StrictRules{}, CommunityRules{}} {
		s, f, _ := heldFollowerFixture(t)
		s.Rules = rules
		s.trafficNow = s.rules().Traffic(s)
		handleRow(s.Routes, f).LastRequestTick = 0
		for i := 0; i < 4; i++ {
			tick := uint32(110 + 60*i)
			admit(s, f, tick)
			if got := rules.RepathDelay(s, int(f), tick); got != 60 {
				t.Fatalf("%T admission %d: delay %d, want 60", rules, i, got)
			}
		}
		if !trafficStateless(s) {
			t.Fatalf("%T wrote quiet state", rules)
		}
	}
	// An unbound System answers Strict.
	u, uf, _ := heldFollowerFixture(t)
	u.trafficNow = u.rules().Traffic(u)
	if u.trafficNow.Quiet != 0 {
		t.Fatal("an unbound System answers a quiet cap")
	}
	admit(u, uf, 110)
	if !trafficStateless(u) {
		t.Fatal("an unbound System wrote quiet state")
	}
}

// A refused unit is not handed its bound order's unchanged goal again: its
// route, pending search and throttle stamp stay as they were and the bound
// object is kept, with the reinstall's pending clear. Another goal cell, a
// unit no one refuses and Strict 3.1 install as before.
func TestModernQuietKeepsARefusedUnitsGoal(t *testing.T) {
	setup := func(rules Rules) (*System, pool.Handle, *orders.Node) {
		s, f, _ := heldFollowerFixture(t)
		s.Rules = rules
		s.trafficNow = s.rules().Traffic(s)
		n := &orders.Node{Owner: f}
		x, z := world.CellToWorld(12), world.CellToWorld(5)
		if !s.InstallPointGoal(orders.PointGoalRequest{Owner: f, Node: n, X: x, Z: z, Radius: 32}) {
			t.Fatal("first install refused")
		}
		route := handleRow(s.Routes, f)
		route.Points[0], route.Points[1] = Point{X: 1, Z: 2}, Point{X: 3, Z: 4}
		route.Count, route.Active, route.WantsRepath, route.LastRequestTick = 2, true, true, 300
		return s, f, n
	}
	reinstall := func(s *System, f pool.Handle, n *orders.Node, cell int32) (kept bool) {
		before := handleRow(s.moveGoals, f)
		n.Satisfied |= 0x20
		x, z := world.CellToWorld(cell)+3<<16, world.CellToWorld(5)
		if !s.InstallPointGoal(orders.PointGoalRequest{Owner: f, Node: n, X: x, Z: z, Radius: 32}) {
			t.Fatal("reinstall refused")
		}
		if n.Satisfied&goalPendingMask != 0 {
			t.Fatal("pending bits survive the reinstall")
		}
		route := handleRow(s.Routes, f)
		kept = handleRow(s.moveGoals, f) == before
		unchanged := route.Points[0] == (Point{X: 1, Z: 2}) && route.LastRequestTick == 300 && route.Active
		if kept != unchanged {
			t.Fatalf("goal kept %v but route unchanged %v", kept, unchanged)
		}
		if kept && handleRow(s.moveGoals, f).x != x {
			t.Fatal("the kept goal's steering point was not refreshed")
		}
		return kept
	}
	s, f, n := setup(&ModernRules{})
	if !reinstall(s, f, n, 12) {
		t.Fatal("Modern reinstalled a refused unit's unchanged goal")
	}
	if reinstall(s, f, n, 14) {
		t.Fatal("Modern kept a goal whose cell changed")
	}
	s, f, n = setup(&ModernRules{})
	handleRow(s.Collisions, f).Blocked = false
	if reinstall(s, f, n, 12) {
		t.Fatal("Modern kept the goal of a unit no one refuses")
	}
	s, f, n = setup(&ModernRules{})
	handleRow(s.Collisions, handleRow(s.Collisions, f).BlockerID).Building = true
	if reinstall(s, f, n, 12) {
		t.Fatal("Modern kept the goal of a unit a building refuses")
	}
	for _, rules := range []Rules{StrictRules{}, CommunityRules{}} {
		s, f, n := setup(rules)
		if reinstall(s, f, n, 12) {
			t.Fatalf("%T kept a refused unit's unchanged goal", rules)
		}
	}
}

// The walk hold, both ways. A ground unit refused at tier zero keeps tier
// zero, and starts no script, on its first moving visit; on the second it
// moves and its scripts get StartMoving. A unit that stops gets StopMoving at
// once, and one that stopped without being refused starts at once. Strict
// 3.1 starts the refused unit at once and keeps no state.
func TestModernQuietWalkHold(t *testing.T) {
	cell := int32(worldUnitsPerCell)
	run := func(rules Rules) (tiers []uint8, threads []int, s *System) {
		s = NewSystem(syntheticTerrainForIntegrate(), Profile{FootPrintX: 1, FootPrintZ: 1, MinWaterDepth: -10000, MaxSlope: 255}, NewOccupancyGrid())
		w := newMovementFixtureWorld(4)
		def := &content.UnitDef{UnitName: "walk-hold", FootprintX: 1, FootprintZ: 1, BMCode: 1,
			MaxVelocity: cell / 4, MoveRate1: cell, MoveRate2: 2 * cell, Script: moveRateProbeProgram()}
		x, z := world.CellToWorld(5), world.CellToWorld(5)
		h, err := w.Create(def, 0, x, s.Terrain.HeightAt(x, z), z)
		if err != nil {
			t.Fatal(err)
		}
		s.BindWorld(w)
		s.EnsureUnit(w.Unit(h))
		s.Rules = rules
		s.trafficNow = s.rules().Traffic(s)
		u := w.Unit(h)
		coll := handleRow(s.Collisions, h)
		// refused, released one visit, refused, released two visits, stopped
		// unrefused, moving.
		for _, v := range []struct {
			blocked bool
			speed   int32
		}{{true, 0}, {false, cell / 16}, {true, 0}, {false, cell / 16}, {false, cell / 16}, {false, 0}, {false, cell / 16}} {
			coll.Blocked = v.blocked
			s.emitMovementCallbacks(u, v.speed)
			tiers = append(tiers, u.MoveTier)
			threads = append(threads, int(u.GetScript().ActiveThreadCount()))
		}
		return tiers, threads, s
	}
	tiers, threads, _ := run(&ModernRules{})
	if want := []uint8{0, 0, 0, 0, 1, 0, 1}; string(tiers) != string(want) {
		t.Fatalf("Modern tiers %v, want %v", tiers, want)
	}
	// StartMoving and MoveRate1 at the fifth visit, StopMoving at the sixth,
	// StartMoving and MoveRate1 at the seventh.
	if want := []int{0, 0, 0, 0, 2, 3, 5}; !equalInts(threads, want) {
		t.Fatalf("Modern script starts %v, want %v", threads, want)
	}
	for _, rules := range []Rules{StrictRules{}, CommunityRules{}} {
		tiers, threads, s := run(rules)
		if want := []uint8{0, 1, 0, 1, 1, 0, 1}; string(tiers) != string(want) {
			t.Fatalf("%T tiers %v, want %v", rules, tiers, want)
		}
		if want := []int{0, 2, 3, 5, 5, 6, 8}; !equalInts(threads, want) {
			t.Fatalf("%T script starts %v, want %v", rules, threads, want)
		}
		if !trafficStateless(s) {
			t.Fatalf("%T kept walk state", rules)
		}
	}
}

func equalInts(a, b []int) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
