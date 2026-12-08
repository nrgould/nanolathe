package session

import (
	"fmt"
	"math/rand/v2"
	"reflect"
	"sort"
	"testing"

	"github.com/nanolathe-gg/nanolathe/internal/content"
	"github.com/nanolathe-gg/nanolathe/internal/frame"
	"github.com/nanolathe-gg/nanolathe/internal/movement"
	"github.com/nanolathe-gg/nanolathe/internal/orders"
	"github.com/nanolathe-gg/nanolathe/internal/pool"
	"github.com/nanolathe-gg/nanolathe/internal/sim/numeric"
	"github.com/nanolathe-gg/nanolathe/internal/units"
)

// TestParallelUnitChannelMatchesSerialPublication locks the unit channel's
// worker build to the inline one (INVARIANTS I1 "Parallel simulation
// exception"). The same committed state is published on the calling goroutine
// alone and then with workers, and every exported field of the two frames —
// not only the unit channel — must agree.
func TestParallelUnitChannelMatchesSerialPublication(t *testing.T) {
	def := &content.UnitDef{DefinitionHeader: content.DefinitionHeader{CanonicalKey: "parallel-fixture"}, MaxDamage: 100}
	const count = publishParallelMinUnits + 3*publishChunkUnits + 5 // a ragged last chunk
	w := newSessionFixtureWorld(count+16, nil)
	handles := make([]pool.Handle, 0, count)
	for i := 0; i < count; i++ {
		h, err := w.Create(def, uint8(i%2), numeric.Fixed(int32(i%32)<<16), 0, numeric.Fixed(int32(i/32)<<16))
		if err != nil {
			t.Fatalf("create %d: %v", i, err)
		}
		handles = append(handles, h)
	}
	// Queues in several chunks, including two in one chunk and one in the
	// ragged tail, so the per-chunk queue offsets are exercised.
	for _, i := range []int{0, 1, publishChunkUnits + 3, 2*publishChunkUnits - 1, count - 1} {
		q := orders.QueueForUnit(w.Unit(handles[i]))
		q.Push(orders.Lookup("Move_Ground"), orders.Node{Owner: handles[i], GoalX: numeric.Fixed(int32(i) << 16)})
	}

	s := &Session{Snapshot: frame.NewBuffer(), Units: w, LocalOwner: 0}
	s.publishWorkerLimit = -1
	s.publishSnapshot(1)
	serial := flattenFrame(s.Snapshot.Current())
	if got := len(s.Snapshot.Current().OrderQueues); got != 5 {
		t.Fatalf("serial publication carries %d order queues, want 5", got)
	}

	s.publishWorkerLimit = 0
	s.publishPausedSnapshot(1)
	parallel := flattenFrame(s.Snapshot.Current())
	compareFlatFrames(t, serial, parallel)
}

// TestPublicationIdenticalAcrossWorkerCounts locks the committed frame to the
// inline build for every worker count, over frame slots that still hold an
// earlier, larger publication (INVARIANTS I1 "Parallel simulation exception").
// Frame.Reset leaves the bulk channels' element bodies and nested storage in
// place, so each writer must assign every field and reslice what it appends
// to; a stale queue, order or piece would show here as a difference.
func TestPublicationIdenticalAcrossWorkerCounts(t *testing.T) {
	def := &content.UnitDef{DefinitionHeader: content.DefinitionHeader{CanonicalKey: "parallel-fixture"}, MaxDamage: 100}
	build := func(count int, queued func(i int) int) *units.World {
		w := newSessionFixtureWorld(count+16, nil)
		for i := 0; i < count; i++ {
			h, err := w.Create(def, uint8(i%3), numeric.Fixed(int32(i%40)<<16), 0, numeric.Fixed(int32(i/40)<<16))
			if err != nil {
				t.Fatalf("create %d: %v", i, err)
			}
			q := orders.QueueForUnit(w.Unit(h))
			for k := 0; k < queued(i); k++ {
				q.Push(orders.Lookup("Move_Ground"), orders.Node{Owner: h, GoalX: numeric.Fixed(int32(i+k) << 16), GoalZ: numeric.Fixed(int32(k) << 16)})
			}
		}
		return w
	}
	// The earlier battle: more units, and a queue of up to three orders on
	// most of them.
	large := build(9*publishChunkUnits+7, func(i int) int { return i % 4 })
	// The battle compared: fewer units, sparser and shorter queues, so every
	// channel shrinks over storage the earlier one filled.
	small := build(6*publishChunkUnits+13, func(i int) int {
		if i%5 == 0 || i == 6*publishChunkUnits+12 {
			return 1 + i%2
		}
		return 0
	})

	s := &Session{Snapshot: frame.NewBuffer(), Units: large, LocalOwner: 0}
	// Inline, then one to five workers (0 is the default, publishWorkers).
	limits := []int{-1, 1, 2, 3, 0}
	tick := uint32(1)
	for _, limit := range limits {
		s.publishWorkerLimit = limit
		s.publishSnapshot(tick)
		tick++
	}
	s.Units = small
	var want []string
	for round := 0; round < 2; round++ {
		for _, limit := range limits {
			s.publishWorkerLimit = limit
			s.publishPausedSnapshot(tick)
			got := flattenFrame(s.Snapshot.Current())
			if want == nil {
				want = got
				if n := len(s.Snapshot.Current().OrderQueues); n == 0 || n >= len(s.Snapshot.Current().Units) {
					t.Fatalf("compared battle publishes %d order queues for %d units; the test needs a sparse set", n, len(s.Snapshot.Current().Units))
				}
				continue
			}
			t.Run(fmt.Sprintf("round%d-limit%d", round, limit), func(t *testing.T) { compareFlatFrames(t, want, got) })
		}
	}
}

// flattenFrame lists every exported value of f as "path=value" lines, slices
// element by element, so two frames compare field by field and a difference
// names its field.
func flattenFrame(f *frame.Frame) []string {
	var out []string
	flattenValue(&out, "frame", reflect.ValueOf(f).Elem())
	return out
}

func flattenValue(out *[]string, path string, v reflect.Value) {
	switch v.Kind() {
	case reflect.Pointer, reflect.Interface:
		if v.IsNil() {
			*out = append(*out, path+"=nil")
			return
		}
		flattenValue(out, path, v.Elem())
	case reflect.Struct:
		t := v.Type()
		for i := 0; i < v.NumField(); i++ {
			if !t.Field(i).IsExported() {
				continue
			}
			flattenValue(out, path+"."+t.Field(i).Name, v.Field(i))
		}
	case reflect.Slice, reflect.Array:
		*out = append(*out, fmt.Sprintf("%s.len=%d", path, v.Len()))
		for i := 0; i < v.Len(); i++ {
			flattenValue(out, fmt.Sprintf("%s[%d]", path, i), v.Index(i))
		}
	case reflect.Map:
		keys := make([]string, 0, v.Len())
		for _, k := range v.MapKeys() {
			keys = append(keys, fmt.Sprint(k.Interface()))
		}
		sort.Strings(keys)
		*out = append(*out, fmt.Sprintf("%s.keys=%v", path, keys))
	case reflect.Func, reflect.Chan:
		*out = append(*out, fmt.Sprintf("%s.nil=%v", path, v.IsNil()))
	default:
		*out = append(*out, fmt.Sprintf("%s=%v", path, v.Interface()))
	}
}

func compareFlatFrames(t *testing.T, serial, parallel []string) {
	t.Helper()
	for i := 0; i < len(serial) && i < len(parallel); i++ {
		if serial[i] != parallel[i] {
			t.Fatalf("frames differ at line %d:\nserial   %s\nparallel %s", i, serial[i], parallel[i])
		}
	}
	if len(serial) != len(parallel) {
		t.Fatalf("frames differ in length: serial %d lines, parallel %d", len(serial), len(parallel))
	}
}

// appendOrderQueueView appends src's queue view to dst through the unit
// channel's own writer, for tests that build one view outside a publication.
func appendOrderQueueView(dst []frame.OrderQueueView, src orders.SnapshotQueue, cat *content.Catalog) []frame.OrderQueueView {
	dst = extendKeep(dst, len(dst)+1)
	setOrderQueueView(dst, len(dst)-1, src, cat)
	return dst
}

// setOrderQueueView is the two-step queue view the unit channel used to
// publish: the frame view of a queue snapshot. It is the oracle that
// TestOrderQueueViewMatchesSnapshotComposition holds writeOrderQueueView to.
func setOrderQueueView(dst []frame.OrderQueueView, i int, src orders.SnapshotQueue, cat *content.Catalog) {
	primary, secondary := dst[i].Primary, dst[i].Secondary
	dst[i] = frame.OrderQueueView{
		Unit: src.Unit, PrimaryTruncated: src.PrimaryTruncated, SecondaryTruncated: src.SecondaryTruncated,
		Primary:   snapshotOrderViewsInto(primary, src.Primary, cat),
		Secondary: snapshotOrderViewsInto(secondary, src.Secondary, cat),
	}
}

// snapshotWithActiveRoute is the queue snapshot with the active-route
// provider the publication supplied before it wrote order views directly.
func snapshotWithActiveRoute(s *Session, u *units.Unit) orders.SnapshotQueue {
	q := orders.QueueOfUnit(u)
	activeHead := q.Head()
	return orders.SnapshotQueueOf(q, u.Handle, func(n *orders.Node) []orders.SnapshotRoutePoint {
		if n == nil || n != activeHead || s.Movement == nil {
			return nil
		}
		r := s.Movement.Routes[u.Handle]
		if r == nil || !r.Active || r.Count == 0 {
			return nil
		}
		points := make([]orders.SnapshotRoutePoint, int(r.Count))
		for i := range points {
			p := r.Points[i]
			points[i] = orders.SnapshotRoutePoint{X: numeric.Fixed(p.X) << 16, Z: numeric.Fixed(p.Z) << 16}
		}
		return points
	})
}

// TestOrderQueueViewMatchesSnapshotComposition locks the unit channel's direct
// queue writer to the composition it replaced, the queue snapshot followed by
// its frame conversion, over randomized queues, routes and build products,
// with both writers reusing their element storage from one case to the next.
func TestOrderQueueViewMatchesSnapshotComposition(t *testing.T) {
	product := &content.UnitDef{DefinitionHeader: content.DefinitionHeader{CanonicalKey: "testproduct"}, FootprintX: 3, FootprintZ: 2}
	cat := &content.Catalog{Units: map[string]*content.UnitDef{product.CanonicalKey: product}}
	const handle = pool.Handle(5)
	s := &Session{Catalog: cat, Movement: &movement.System{Routes: make([]*movement.Route, int(handle)+1)}}
	rng := rand.New(rand.NewPCG(7, 11))
	keys := []string{"", product.CanonicalKey, "missing"}
	node := func() *orders.Node {
		if rng.IntN(8) == 0 {
			return nil
		}
		return &orders.Node{
			ID: orders.ID(rng.IntN(80)), Phase: uint8(rng.Uint32()), DynamicGate: rng.Uint32(),
			Deadline: int32(rng.Uint32()), Owner: pool.Handle(rng.IntN(64)), Target: pool.Handle(rng.IntN(64)),
			GoalX: numeric.Fixed(rng.Uint32()), GoalY: numeric.Fixed(rng.Uint32()), GoalZ: numeric.Fixed(rng.Uint32()),
			Param1: rng.Uint32(), Param2: rng.Uint32(), Param3: rng.Uint32(),
			CreationTick: rng.Uint32(), Satisfied: rng.Uint32(), Flags: rng.Uint32(),
			MoveState: uint8(rng.IntN(4)), PathStatus: rng.Uint32(),
			BuildDefKey: keys[rng.IntN(len(keys))], BuildFacing: units.StructureFacing(rng.IntN(4)),
		}
	}
	segment := func(max int) []*orders.Node {
		out := make([]*orders.Node, rng.IntN(max+1))
		for i := range out {
			out[i] = node()
		}
		return out
	}
	var direct, oracle []frame.OrderQueueView
	direct, oracle = extendKeep(direct, 1), extendKeep(oracle, 1)
	for c := 0; c < 2000; c++ {
		primary, secondary := segment(6), segment(4)
		// The active head may also stand in the rear segment.
		if len(primary) > 0 && len(secondary) > 0 && rng.IntN(4) == 0 {
			secondary[rng.IntN(len(secondary))] = primary[0]
		}
		u := &units.Unit{Handle: handle}
		orders.BindQueue(u, orders.NewQueueWith(primary, secondary))
		s.Movement = &movement.System{Routes: make([]*movement.Route, int(handle)+1)}
		switch rng.IntN(4) {
		case 0:
			s.Movement.Routes[handle] = nil
		default:
			r := &movement.Route{Active: rng.IntN(5) != 0, Count: uint8(rng.IntN(21))}
			for i := range r.Points {
				r.Points[i] = movement.Point{X: int32(rng.Uint32()), Z: int32(rng.Uint32())}
			}
			s.Movement.Routes[handle] = r
		}
		if c%97 == 0 {
			s.Movement = nil
		}
		setOrderQueueView(oracle, 0, snapshotWithActiveRoute(s, u), cat)
		s.writeOrderQueueView(&direct[0], u)
		if !reflect.DeepEqual(direct[0], oracle[0]) {
			t.Fatalf("case %d: direct view\n%+v\nwant\n%+v", c, direct[0], oracle[0])
		}
	}
}

// unitChannelLive is a test probe of how many live units the unit channel
// last published, so a test can show its scene took the worker path.
func unitChannelLive(s *Session) int { return len(s.unitChannel.live) }
