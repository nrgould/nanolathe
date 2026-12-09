package movement

import (
	"math/rand"
	"testing"

	"github.com/nanolathe-gg/nanolathe/internal/cob"
	"github.com/nanolathe-gg/nanolathe/internal/content"
	"github.com/nanolathe-gg/nanolathe/internal/orders"
	"github.com/nanolathe-gg/nanolathe/internal/pool"
	"github.com/nanolathe-gg/nanolathe/internal/units"
	"github.com/nanolathe-gg/nanolathe/internal/world"
)

// refReservedByOther is the reservation test as it stood before the placing
// pass kept its answers: every question reads the reserving unit's row, the
// unit and its queue afresh.
func refReservedByOther(st *arriveState, s *System, x, z int32, self pool.Handle) bool {
	h := st.resv[z*s.Terrain.CellW+x]
	if h == 0 || h == self {
		return false
	}
	r := handleRow(st.rows, h)
	if r.node == nil || x < r.place.X || z < r.place.Z || x >= r.place.X+r.fx || z >= r.place.Z+r.fz {
		return false
	}
	u := s.world.Unit(h)
	if u == nil || !u.Alive {
		return false
	}
	q := orders.QueueOfUnit(u)
	return q != nil && q.Head() == r.node
}

// refNearestFree is the ring search as it stood, over refReservedByOther.
func refNearestFree(s *System, st *arriveState, u *units.Unit, ax, az, fx, fz int32, learned *LearnedTerrain) (int32, int32, bool) {
	profile := s.ProfileFor(u.Handle)
	layer := s.existingLayer(u.Handle)
	mapping := s.slotMappingWord(u)
	w, hgt := s.Terrain.CellW, s.Terrain.CellH
	free := func(x0, z0 int32) bool {
		if x0 < 0 || z0 < 0 || x0+fx > w || z0+fz > hgt {
			return false
		}
		for z := z0; z < z0+fz; z++ {
			for x := x0; x < x0+fx; x++ {
				if st.claim[z*w+x] == st.gen || refReservedByOther(st, s, x, z, u.Handle) {
					return false
				}
			}
		}
		if !s.slotPassable(layer, mapping, learned, profile, u.Owner, x0, z0, fx, fz) {
			return false
		}
		if s.Grid == nil {
			return true
		}
		for z := z0; z < z0+fz; z++ {
			for x := x0; x < x0+fx; x++ {
				occ, held := s.Grid.OccupantAt(Cell{X: x, Z: z})
				if !held || occ <= 0 || occ == int(u.Handle) {
					continue
				}
				if handleRow(st.rows, pool.Handle(occ)).member == st.gen {
					continue
				}
				if st.parked(s, occ) {
					return false
				}
			}
		}
		return true
	}
	for r := int32(0); r <= arriveSearchRadius; r++ {
		best, bx, bz := int64(-1), int32(0), int32(0)
		for z := az - r; z <= az+r; z++ {
			for x := ax - r; x <= ax+r; x++ {
				if max(absInt32(x-ax), absInt32(z-az)) != r {
					continue
				}
				ddx, ddz := int64(x-ax), int64(z-az)
				d := ddx*ddx + ddz*ddz
				if (best < 0 || d < best) && free(x, z) {
					best, bx, bz = d, x, z
				}
			}
		}
		if best >= 0 {
			return bx, bz, true
		}
	}
	return 0, 0, false
}

// arriveOwnersFixture is a 24x24 world with void cells scattered through it
// and units of three footprints, some with a plain move at the head of their
// queue, some with none, some dead, and reservations live, stale and foreign.
func arriveOwnersFixture(t *testing.T, rng *rand.Rand) (*System, *units.World, *arriveState, []pool.Handle) {
	t.Helper()
	const side = 24
	ter := &world.Terrain{CellW: side, CellH: side, Plot: make([]world.PlotCell, side*side)}
	for i := range ter.Plot {
		ter.Plot[i].SetFeature(world.PlotFeatureNone)
		if rng.Intn(8) == 0 {
			ter.Plot[i].SetFeature(world.PlotFeatureVoid)
		}
		ter.Plot[i].SetHeight(10)
		ter.Plot[i].SetMinHeight(10)
		ter.Plot[i].SetMaxHeight(10)
	}
	base := Profile{FootPrintX: 1, FootPrintZ: 1, MaxWaterDepth: 12, MinWaterDepth: -10000, MaxSlope: 255, MaxWaterSlope: 255}
	sys := NewSystem(ter, base, NewOccupancyGrid())
	sys.Rules = &trafficRules{traffic: Traffic{Pilot: ArrivePilot{Places: true}}}
	w := units.NewSliced(64, nil)
	w.SetCOBSource(movementFixtureCOBFS{}, cob.NewCachedLoader())
	var defs []*content.UnitDef
	for f := int16(1); f <= 3; f++ {
		p := base
		p.FootPrintX, p.FootPrintZ = f, f
		defs = append(defs, setScratchMovement(&content.UnitDef{
			UnitName: "arrive-owners", CanMove: true,
			MaxVelocity: 2 << 16, Acceleration: 1 << 15, BrakeRate: 1 << 15, TurnRate: 0x800,
		}, p))
	}
	var hs []pool.Handle
	for i := 0; i < 40; i++ {
		x, z := rng.Int31n(side), rng.Int31n(side)
		h, err := w.Create(defs[rng.Intn(len(defs))], 0, world.CellToWorld(x)+8<<16, 0, world.CellToWorld(z)+8<<16)
		if err != nil {
			t.Fatal(err)
		}
		hs = append(hs, h)
	}
	sys.BindWorld(w)
	for _, h := range hs {
		arriveBind(sys, w, h)
	}
	st := ArrivePilot{Places: true}.state(sys)
	id := orders.Lookup("Move_Ground")
	push := func(h pool.Handle) *orders.Node {
		q := orders.QueueOfUnit(w.Unit(h))
		q.Push(id, orders.NewMoveNode(id, world.CellToWorld(rng.Int31n(side))+8<<16, world.CellToWorld(rng.Int31n(side))+8<<16, 1, h, false))
		return q.Head()
	}
	for _, h := range hs {
		switch rng.Intn(5) {
		case 0: // no order
		case 1: // a move with no place
			push(h)
		case 2: // a stale place: the order it belonged to has ended
			ArrivePilot{}.adopt(sys, st, h, push(h))
			orders.QueueOfUnit(w.Unit(h)).RemoveHead()
			push(h)
		default: // a live place
			ArrivePilot{}.adopt(sys, st, h, push(h))
		}
	}
	// Foreign marks: cells naming a unit whose place lies elsewhere, a handle
	// no unit holds, or nobody.
	for i := 0; i < 60; i++ {
		c := rng.Intn(side * side)
		switch rng.Intn(3) {
		case 0:
			st.resv[c] = hs[rng.Intn(len(hs))]
		case 1:
			st.resv[c] = 61
		default:
			st.resv[c] = 0
		}
	}
	// Some reserving units die before the pass.
	for i := 0; i < 4; i++ {
		if u := w.Unit(hs[rng.Intn(len(hs))]); u != nil {
			u.Alive = false
		}
	}
	return sys, w, st, hs
}

// Within one placing pass the kept answers of reservedByOther, and the ring
// search over them, match the uncached search at every step, through the
// claims and adopts the pass makes; outside a pass the test is uncached.
func TestArriveOwnersMatchUncached(t *testing.T) {
	for seed := int64(1); seed <= 60; seed++ {
		rng := rand.New(rand.NewSource(seed))
		sys, w, st, hs := arriveOwnersFixture(t, rng)
		side := sys.Terrain.CellW
		for pass := 0; pass < 4; pass++ {
			if seed%3 == 0 && pass == 1 {
				st.pass = 0xffff // the next pass wraps the stamp
			}
			st.beginOwners()
			for op := 0; op < 600; op++ {
				switch k := rng.Intn(10); {
				case k < 5:
					x, z, self := rng.Int31n(side), rng.Int31n(side), hs[rng.Intn(len(hs))]
					if got, want := st.reservedByOther(sys, x, z, self), refReservedByOther(st, sys, x, z, self); got != want {
						t.Fatalf("seed %d pass %d op %d: reservedByOther(%d,%d,%d) = %v, want %v", seed, pass, op, x, z, self, got, want)
					}
				case k < 8:
					u := w.Unit(hs[rng.Intn(len(hs))])
					if u == nil {
						continue
					}
					if rng.Intn(3) == 0 {
						st.nextGen()
					}
					fx, fz := sys.footOf(u.Handle)
					ax, az := rng.Int31n(side), rng.Int31n(side)
					wx, wz, wok := refNearestFree(sys, st, u, ax, az, fx, fz, nil)
					gx, gz, gok := ArrivePilot{}.nearestFree(sys, st, u, ax, az, fx, fz, nil, nil)
					if gx != wx || gz != wz || gok != wok {
						t.Fatalf("seed %d pass %d op %d: nearestFree from (%d,%d) = (%d,%d,%v), want (%d,%d,%v)", seed, pass, op, ax, az, gx, gz, gok, wx, wz, wok)
					}
					if gok {
						st.claimRect(sys, gx, gz, fx, fz)
					}
				default:
					// An adopt, as a placed member's or a single's: a new goal
					// written into the order at the head of the queue.
					h := hs[rng.Intn(len(hs))]
					u := w.Unit(h)
					if u == nil {
						continue
					}
					n := orders.QueueOfUnit(u).Head()
					if n == nil {
						continue
					}
					fx, fz := sys.footOf(h)
					setGoal(n, rng.Int31n(side), rng.Int31n(side), fx, fz)
					ArrivePilot{}.adopt(sys, st, h, n)
				}
			}
			st.ownersOn = false
			for z := int32(0); z < side; z++ {
				for x := int32(0); x < side; x++ {
					for _, self := range hs[:4] {
						if got, want := st.reservedByOther(sys, x, z, self), refReservedByOther(st, sys, x, z, self); got != want {
							t.Fatalf("seed %d after the pass: reservedByOther(%d,%d,%d) = %v, want %v", seed, x, z, self, got, want)
						}
					}
				}
			}
			// Between passes units die, orders end and new ones head their
			// queues, and places are taken outside any pass.
			for i := 0; i < 6; i++ {
				u := w.Unit(hs[rng.Intn(len(hs))])
				if u == nil {
					continue
				}
				q := orders.QueueOfUnit(u)
				switch rng.Intn(4) {
				case 0:
					u.Alive = false
				case 1:
					q.RemoveHead()
				case 2:
					id := orders.Lookup("Move_Ground")
					q.Push(id, orders.NewMoveNode(id, world.CellToWorld(rng.Int31n(side))+8<<16, world.CellToWorld(rng.Int31n(side))+8<<16, 1, u.Handle, false))
				default:
					if n := q.Head(); n != nil {
						ArrivePilot{}.adopt(sys, st, u.Handle, n)
					}
				}
			}
		}
	}
}

// Placing a block of 64 units sent to a point round which 400 earlier units
// still hold their places.
func BenchmarkArrivePlaceBlockCrowded(b *testing.B) {
	sys, w, hs := arriveBenchFixture(b, ArrivePilot{Places: true}, 464)
	pilot := ArrivePilot{Places: true}
	held, block := hs[:400], hs[400:]
	ns := arriveOrder(w, held, 100, 60, 1)
	pilot.BeginTick(sys, 1)
	for _, n := range ns {
		n.Phase = 1
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		tick := uint32(10 + 2*i)
		for _, h := range block {
			orders.QueueOfUnit(w.Unit(h)).PurgeUnprotected()
		}
		arriveOrder(w, block, 100, 60, tick)
		pilot.BeginTick(sys, tick)
	}
}
