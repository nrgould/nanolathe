package session

import (
	"bytes"
	"math/rand"
	"testing"

	"github.com/nanolathe-gg/nanolathe/internal/frame"
	"github.com/nanolathe-gg/nanolathe/internal/sim/checkpoint"
	"github.com/nanolathe-gg/nanolathe/internal/sim/numeric"
	"github.com/nanolathe-gg/nanolathe/internal/sim/rng"
)

// advanceNanoParticles is the eager nano update the sweep ran before it
// deferred the advance (sweepNano): advance every sub-record, then drop those
// whose deadline has passed, in one walk. It is kept as the reference the
// lazy sweep is locked to.
func (o *stripObject) advanceNanoParticles(tick uint32) {
	ps := o.particles
	write := 0
	for read := range ps {
		p := &ps[read]
		p.advanceNano()
		if p.expiry != 0 && tick > p.expiry {
			continue
		}
		if write != read {
			ps[write] = *p
		}
		write++
	}
	if write != len(ps) {
		clear(ps[write:])
		o.particles = ps[:write]
	}
}

// eagerSweepNano is sweepStrip for strip 6 with the eager nano update.
func (t *stripTable) eagerSweepNano(tick uint32, crt *rng.CRT) {
	objs := t.strips[6]
	write := 0
	for read := range objs {
		o := &objs[read]
		if o.removalVerdict(tick) {
			t.releaseSlot()
			t.recycleParticles(o.particles)
			continue
		}
		o.advanceNanoParticles(tick)
		o.spawnGate(tick, crt)
		if write != read {
			objs[write] = *o
		}
		write++
	}
	for i := write; i < len(objs); i++ {
		objs[i] = stripObject{}
	}
	t.strips[6] = objs[:write]
}

// settledCopy is a deep copy of t with every nano container brought up to date.
func settledCopy(t *stripTable) *stripTable {
	c := *t
	c.particleFree = nil
	for i := range c.strips {
		c.strips[i] = append([]stripObject(nil), t.strips[i]...)
		for j := range c.strips[i] {
			o := &c.strips[i][j]
			o.particles = append([]stripParticle(nil), o.particles...)
			o.settleNano()
		}
	}
	return &c
}

// TestLazyNanoSweepMatchesEagerWalk runs one table with the eager nano walk
// and one with the deferred one through thousands of randomized sweeps:
// spawns from boxes of random size (so random lifetimes), repeated and
// backward tick values, ticks across the unsigned wrap, steady-cap eviction
// and emptied containers removed. After every sweep the published views, the
// CRT stream and the settled state must be the eager table's.
func TestLazyNanoSweepMatchesEagerWalk(t *testing.T) {
	r := rand.New(rand.NewSource(11))
	eager, lazy := newStripTableWithSfxLimit(24), newStripTableWithSfxLimit(24)
	eCRT, lCRT := rng.NewCRT(5), rng.NewCRT(5)
	coord := func() numeric.Fixed { return numeric.Fixed(r.Int63n(400<<16) - 200<<16) }
	tick := uint32(100)
	for sweep := 0; sweep < 4000; sweep++ {
		switch d := r.Intn(20); {
		case d == 0:
			tick -= uint32(r.Intn(40)) // backwards
		case d == 1:
			tick = ^uint32(0) - uint32(r.Intn(60)) // near the wrap
		case d < 5:
			// repeated tick
		default:
			tick += uint32(1 + r.Intn(3))
		}
		for n := r.Intn(4); n > 0 && !eager.poolFull(); n-- {
			src := [3]numeric.Fixed{coord(), coord(), coord()}
			dst := [3]numeric.Fixed{coord(), coord(), coord()}
			if r.Intn(3) == 0 {
				dst = src // short hops: lifetimes of a few ticks
				dst[0] += numeric.Fixed(r.Int63n(40 << 16))
			}
			ext := numeric.Fixed(r.Int63n(30 << 16))
			o := stripObject{
				family: stripFamilyNano, nanoExpiryKnown: true,
				windowEnd: tick + uint32(r.Intn(5)), nextSpawn: tick + 1, spawnInterval: int32(1 + r.Intn(2)),
				src: src, dst: dst, dstExtent: [3]numeric.Fixed{ext, ext, ext},
			}
			oe, ol := o, o
			oe.spawnOnce(tick, &eCRT)
			ol.particles = lazy.takeParticles()
			ol.spawnOnce(tick, &lCRT)
			eager.append(6, oe)
			lazy.append(6, ol)
		}
		eager.eagerSweepNano(tick, &eCRT)
		lazy.sweepStrip(6, tick, &lCRT, nil, 0, nil)

		if eCRT != lCRT {
			t.Fatalf("sweep %d: CRT stream diverged", sweep)
		}
		want := eager.views(tick)
		got := lazy.views(tick)
		if len(got) != len(want) {
			t.Fatalf("sweep %d: %d views, want %d", sweep, len(got), len(want))
		}
		for i := range want {
			if got[i] != want[i] {
				t.Fatalf("sweep %d view %d:\n got %+v\nwant %+v", sweep, i, got[i], want[i])
			}
		}
		// The capture applies the lag itself; settling must change nothing it
		// writes, and the cheap summary must agree too.
		wantBytes := checkpointStripBytes(t, eager)
		if !bytes.Equal(checkpointStripBytes(t, lazy), wantBytes) {
			t.Fatalf("sweep %d: checkpoint bytes differ from the eager walk", sweep)
		}
		var ws, ls checkpoint.Summary
		if eager.appendCheckpointSummary(&ws) != nil || lazy.appendCheckpointSummary(&ls) != nil || ws != ls {
			t.Fatalf("sweep %d: checkpoint summary differs from the eager walk", sweep)
		}
		if sweep%7 == 0 {
			if !bytes.Equal(checkpointStripBytes(t, settledCopy(lazy)), wantBytes) {
				t.Fatalf("sweep %d: settled lazy state differs from the eager walk", sweep)
			}
		}
	}
}

func (t *stripTable) views(tick uint32) []frame.StripView {
	n := 0
	for i := range t.strips[6] {
		n += len(t.strips[6][i].particles)
	}
	out := make([]frame.StripView, n)
	return out[:writeStripViews(t.strips[6], 6, tick, out)]
}
