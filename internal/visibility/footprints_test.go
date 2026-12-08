package visibility

import (
	"maps"
	"math/rand/v2"
	"reflect"
	"slices"
	"testing"
)

// footprintsOf builds a table holding m's entries.
func footprintsOf(m map[ObserverID]footprint) footprintTable {
	var t footprintTable
	for _, id := range slices.Sorted(maps.Keys(m)) {
		t.set(id, m[id])
	}
	return t
}

// asMap is the table's content as the map it replaced.
func (t *footprintTable) asMap() map[ObserverID]footprint {
	out := make(map[ObserverID]footprint, t.len())
	for _, id := range t.appendIDs(nil) {
		out[id], _ = t.get(id)
	}
	return out
}

// clone is a detached copy whose writes cannot reach t.
func (t *footprintTable) clone() footprintTable {
	return footprintTable{rows: slices.Clone(t.rows), over: slices.Clone(t.over), n: t.n}
}

// The table replaced a map[ObserverID]footprint that the refresh throttle,
// retirement, the mode refreshes and the checkpoint read. A random operation
// stream is applied to both; after every step the table must answer every
// lookup the map answers, hold the same count, and walk exactly the map's
// sorted keys, which is the order the checkpoint wrote them in. Ids straddle
// the dense limit so the overflow path is held to the same contract.
func TestFootprintTableMatchesMap(t *testing.T) {
	r := rand.New(rand.NewPCG(7, 11))
	draw := func() ObserverID {
		switch r.IntN(8) {
		case 0:
			return ObserverID(denseObserverLimit - 1 - r.IntN(3))
		case 1:
			return ObserverID(denseObserverLimit + r.IntN(3))
		case 2:
			return ObserverID(r.Uint32())
		default:
			return ObserverID(r.IntN(300))
		}
	}
	var table footprintTable
	ref := map[ObserverID]footprint{}
	var probes []ObserverID
	for step := 0; step < 20000; step++ {
		id := draw()
		probes = append(probes, id)
		switch op := r.IntN(20); {
		case op == 0:
			table.reset()
			clear(ref)
		case op < 7:
			table.del(id)
			delete(ref, id)
		default:
			f := footprint{
				owner: PlayerID(r.IntN(10)), cx: r.Int32N(64) - 8, cz: r.Int32N(64) - 8,
				heightByte: uint8(r.IntN(256)), radius: r.Int32N(900), quantized: r.Int32N(20),
				live: r.IntN(2) == 0, storedCX: r.Int32N(64), storedCZ: r.Int32N(64), storedByte: uint8(r.IntN(256)),
			}
			if r.IntN(10) == 0 {
				f = footprint{} // A stored zero footprint is still present.
			}
			table.set(id, f)
			ref[id] = f
		}
		if table.len() != len(ref) {
			t.Fatalf("step %d: len %d, map %d", step, table.len(), len(ref))
		}
		for _, p := range probes[max(0, len(probes)-64):] {
			got, ok := table.get(p)
			want, wantOK := ref[p]
			if ok != wantOK || got != want {
				t.Fatalf("step %d: get(%d) = %+v,%v; map %+v,%v", step, p, got, ok, want, wantOK)
			}
		}
		if step%97 == 0 {
			if got, want := table.appendIDs(nil), slices.Sorted(maps.Keys(ref)); !slices.Equal(got, want) {
				t.Fatalf("step %d: ids %v; map %v", step, got, want)
			}
		}
	}
	if got := table.asMap(); !reflect.DeepEqual(got, ref) && !(len(got) == 0 && len(ref) == 0) {
		t.Fatal("final contents differ from the map")
	}
}
