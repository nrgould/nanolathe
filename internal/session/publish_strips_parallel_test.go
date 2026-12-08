package session

import (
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
