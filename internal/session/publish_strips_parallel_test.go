package session

import (
	"math/rand"
	"reflect"
	"testing"

	"github.com/nanolathe-gg/nanolathe/internal/content"
	"github.com/nanolathe-gg/nanolathe/internal/frame"
	"github.com/nanolathe-gg/nanolathe/internal/sim/numeric"
)

// TestParallelStripChannelMatchesSerialBuilder locks the strip channel's
// chunked build, inline and with workers, to the serial builder (INVARIANTS I1
// "Parallel simulation exception"): the same views at the same indices, over
// strips that fill several chunks, end on a ragged one, and hold a container
// that is not mirrored.
func TestParallelStripChannelMatchesSerialBuilder(t *testing.T) {
	def := &content.UnitDef{DefinitionHeader: content.DefinitionHeader{CanonicalKey: "strip-fixture"}, MaxDamage: 100}
	const count = publishParallelMinUnits + publishChunkUnits
	w := newSessionFixtureWorld(count+16, nil)
	for i := 0; i < count; i++ {
		if _, err := w.Create(def, 0, numeric.Fixed(int32(i%32)<<16), 0, numeric.Fixed(int32(i/32)<<16)); err != nil {
			t.Fatalf("create %d: %v", i, err)
		}
	}
	s := &Session{Snapshot: frame.NewBuffer(), Units: w, LocalOwner: 0}
	s.strips = newStripTableWithSfxLimit(4000)
	seq := uint32(0)
	fill := func(strip int, family stripFamily, containers, each int) {
		for c := 0; c < containers; c++ {
			o := stripObject{family: family, nanoOwnerColor: uint8(c % 7), nanoOwnerColorKnown: c%2 == 0}
			for k := 0; k < each+c%3; k++ {
				seq++
				o.particles = append(o.particles, stripParticle{
					x: numeric.Fixed(seq), y: numeric.Fixed(seq * 3), z: numeric.Fixed(seq * 5),
					expiry: seq % 9, frame: int32(seq % 11), color: uint8(seq % 4), colorSequence: seq, colorSample: uint8(seq % 7),
				})
			}
			s.strips.append(strip, o)
		}
	}
	fill(2, stripFamilySprinkle, 40, 3)
	fill(6, stripFamilyNano, 900, 9)
	// A family with no draw identity publishes nothing and must not shift
	// the containers after it.
	s.strips.append(6, stripObject{family: stripFamily(200), particles: make([]stripParticle, 17)})
	fill(6, stripFamilyNano, 300, 10)
	fill(9, stripFamilySmoke, 25, 1)

	want := s.appendStripViews(1, nil)
	if len(want) < 4*publishChunkStripViews {
		t.Fatalf("fixture holds %d strip views, want several chunks", len(want))
	}
	for _, limit := range []int{-1, 0} {
		s.publishWorkerLimit = limit
		s.publishPausedSnapshot(1)
		if n := len(s.stripChannel.chunks); n < 5 {
			t.Fatalf("worker limit %d: the strip channel was cut into %d chunks, want several", limit, n)
		}
		if got := s.Snapshot.Current().Strips; !reflect.DeepEqual(got, want) {
			t.Fatalf("worker limit %d: the published strip channel differs from the serial builder's (%d views, want %d)", limit, len(got), len(want))
		}
	}
	// With no unit channel to join, the calling goroutine builds every chunk
	// itself, over slots whose strips the unit channel's publications filled
	// with an earlier tick's views, whose remaining lifetimes differ.
	s.Units = nil
	want = s.appendStripViews(5, nil)
	for round := 0; round < 3; round++ {
		s.publishPausedSnapshot(5)
		if got := s.Snapshot.Current().Strips; !reflect.DeepEqual(got, want) {
			t.Fatalf("no unit channel, round %d: the published strip channel differs from the serial builder's (%d views, want %d)", round, len(got), len(want))
		}
	}
}

// TestNanoSingleWalkMatchesAdvanceThenExpire locks the nano family's one-walk
// update to the advance pass followed by the expiry pass, which every other
// family still runs: same survivors, same order, same state.
func TestNanoSingleWalkMatchesAdvanceThenExpire(t *testing.T) {
	build := func() *stripObject {
		o := &stripObject{family: stripFamilyNano}
		for k := uint32(0); k < 40; k++ {
			o.particles = append(o.particles, stripParticle{
				x: numeric.Fixed(k << 16), vx: numeric.Fixed(k), vy: numeric.Fixed(3), vz: -numeric.Fixed(k),
				expiry: 3 + (k*7)%11, color: 0xa0 | uint8(1+k%7), colorSequence: k,
			})
		}
		// No deadline at all: the sweep never retires it.
		o.particles[5].expiry = 0
		return o
	}
	one, two := build(), build()
	for tick := uint32(1); tick <= 16; tick++ {
		one.advanceNanoParticles(tick)
		two.advanceParticles(tick, nil, nil, 0, nil)
		two.expireParticles(tick)
		if !reflect.DeepEqual(one.particles, two.particles) {
			t.Fatalf("tick %d: the single walk left %d sub-records, the two passes %d, or their state differs", tick, len(one.particles), len(two.particles))
		}
	}
	if len(one.particles) != 1 {
		t.Fatalf("%d sub-records outlived every deadline, want the one with none", len(one.particles))
	}
}

// stripViewFixture is a nanolathe-heavy table of about 40,000 sub-records, the
// size of a late online battle's strips.
func stripViewFixture() *stripTable {
	t := newStripTableWithSfxLimit(4000)
	seq := uint32(0)
	for c := 0; c < 400; c++ {
		o := stripObject{family: stripFamilyNano, nanoOwnerColor: uint8(c % 7), nanoOwnerColorKnown: c%2 == 0}
		for k := 0; k < 100; k++ {
			seq++
			o.particles = append(o.particles, stripParticle{
				x: numeric.Fixed(seq), y: numeric.Fixed(seq * 3), z: numeric.Fixed(seq * 5), vx: 1, vy: 2, vz: 3,
				expiry: 1000 + seq%40, color: 0xa1, colorSequence: seq,
			})
		}
		t.append(6, o)
	}
	return t
}

func BenchmarkWriteStripViews(b *testing.B) {
	t := stripViewFixture()
	objs := t.strips[6]
	out := make([]frame.StripView, 40000)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		writeStripViews(objs, 6, 999, out)
	}
}

// referenceStripViews is writeStripViews written as one whole-value
// assignment per view, which zeroes every field it does not name.
func referenceStripViews(objs []stripObject, strip int, tick uint32) []frame.StripView {
	var out []frame.StripView
	for oi := range objs {
		o := &objs[oi]
		family, bank, entry, fill := o.drawIdentity()
		if entry == "" && fill == 0 {
			continue
		}
		for i := range o.particles {
			p := &o.particles[i]
			view := frame.StripView{
				NanoOwnerColor: o.nanoOwnerColor, NanoOwnerColorKnown: o.nanoOwnerColorKnown, NanoInfected: o.nanoInfected,
				ColorSequence: p.colorSequence, ColorSample: p.colorSample, Strip: int8(strip), Family: family,
				Bank: bank, Entry: entry, Frame: p.frame, X: p.x, Y: p.y, Z: p.z,
			}
			if p.expiry != 0 {
				view.HasRemaining = true
				if p.expiry > tick {
					view.Remaining = p.expiry - tick
				}
			}
			if entry == "" {
				view.Fill = fill
				if p.color != 0 {
					view.Fill = p.color
				}
			}
			out = append(out, view)
		}
	}
	return out
}

// scribble sets every field of v to a nonzero value, so a field the writer
// leaves alone shows up as the slot's stale contents.
func scribble(v *frame.StripView, r *rand.Rand) {
	rv := reflect.ValueOf(v).Elem()
	for i := 0; i < rv.NumField(); i++ {
		f := rv.Field(i)
		switch f.Kind() {
		case reflect.Bool:
			f.SetBool(true)
		case reflect.Int8, reflect.Int32, reflect.Int64:
			f.SetInt(int64(1 + r.Intn(100)))
		case reflect.Uint8, reflect.Uint32:
			f.SetUint(uint64(1 + r.Intn(100)))
		case reflect.String:
			f.SetString("stale")
		default:
			panic("scribble: unhandled StripView field kind " + f.Kind().String())
		}
	}
}

// TestWriteStripViewsWritesEveryField locks the field-by-field writer to the
// whole-value form over random containers of every family, into frame storage
// whose retained views hold stale values in every field: a field the writer
// misses, a new one included, keeps its stale value and fails the compare.
func TestWriteStripViewsWritesEveryField(t *testing.T) {
	r := rand.New(rand.NewSource(7))
	families := []stripFamily{stripFamilyNano, stripFamilySprinkle, stripFamilySmoke, stripFamilyVentSteam, stripFamilyFlame, stripFamilyFlameTrail, stripFamily(200)}
	for round := 0; round < 50; round++ {
		var objs []stripObject
		for c := r.Intn(12); c >= 0; c-- {
			o := stripObject{
				family:         families[r.Intn(len(families))],
				nanoOwnerColor: uint8(r.Intn(256)), nanoOwnerColorKnown: r.Intn(2) == 0, nanoInfected: r.Intn(2) == 0,
				smokeSelector: uint8(r.Intn(2)),
			}
			for k := r.Intn(9); k > 0; k-- {
				o.particles = append(o.particles, stripParticle{
					x: numeric.Fixed(r.Int63() - r.Int63()), y: numeric.Fixed(r.Int63() - r.Int63()), z: numeric.Fixed(r.Int63() - r.Int63()),
					expiry: uint32(r.Intn(4)) * uint32(r.Intn(60)), frame: int32(r.Intn(30) - 5),
					color: uint8(r.Intn(3)) * uint8(r.Intn(256)), colorSequence: r.Uint32(), colorSample: uint8(r.Intn(256)),
				})
			}
			objs = append(objs, o)
		}
		strip, tick := r.Intn(stripCount), uint32(r.Intn(40))
		want := referenceStripViews(objs, strip, tick)
		got := make([]frame.StripView, len(want))
		for i := range got {
			scribble(&got[i], r)
		}
		if n := writeStripViews(objs, strip, tick, got); n != len(want) {
			t.Fatalf("round %d: wrote %d views, want %d", round, n, len(want))
		}
		for i := range want {
			if got[i] != want[i] {
				t.Fatalf("round %d view %d:\n got %+v\nwant %+v", round, i, got[i], want[i])
			}
		}
	}
}
