package visibility

import (
	"cmp"
	"slices"
)

// footprintTable holds each observer's stored footprint by id: what the
// refresh throttle compares against and what retirement removes [03 §3.2] C6.
//
// Observer ids are unit pool slots, so the table is a row per slot. The
// throttle reads one footprint for every live unit on every tick and writes one
// on every refresh, which made the hashing of a map a measurable share of the
// tick. Presence is explicit: an absent id and a stored zero footprint differ,
// exactly as an absent and a present map key did. The only walk is ascending
// id order (I1), the order the checkpoint always sorted the keys into.
//
// An id at or past denseObserverLimit cannot be a pool slot; it lives in a
// short list kept sorted by id, so the exported uint32 id keeps its full range
// without a row per possible id. Every such id is larger than any row's index,
// so walking the rows and then the list stays ascending.
type footprintTable struct {
	rows []footprintRow
	over []overflowFootprint
	n    int
}

type footprintRow struct {
	f  footprint
	ok bool
}

type overflowFootprint struct {
	id ObserverID
	f  footprint
}

// denseObserverLimit is one past the largest pool slot: pool handles are
// sixteen bits wide.
const denseObserverLimit = 1 << 16

func (t *footprintTable) findOver(id ObserverID) (int, bool) {
	return slices.BinarySearchFunc(t.over, id, func(o overflowFootprint, id ObserverID) int {
		return cmp.Compare(o.id, id)
	})
}

// get returns the stored footprint and whether one is stored.
func (t *footprintTable) get(id ObserverID) (footprint, bool) {
	if id < denseObserverLimit {
		if int(id) < len(t.rows) {
			r := &t.rows[id]
			return r.f, r.ok
		}
		return footprint{}, false
	}
	if i, ok := t.findOver(id); ok {
		return t.over[i].f, true
	}
	return footprint{}, false
}

// set stores f for id, inserting the id when absent.
func (t *footprintTable) set(id ObserverID, f footprint) {
	if id >= denseObserverLimit {
		i, ok := t.findOver(id)
		if ok {
			t.over[i].f = f
			return
		}
		t.over = slices.Insert(t.over, i, overflowFootprint{id: id, f: f})
		t.n++
		return
	}
	if int(id) >= len(t.rows) {
		t.grow(int(id) + 1)
	}
	r := &t.rows[id]
	if !r.ok {
		r.ok = true
		t.n++
	}
	r.f = f
}

// grow extends rows to n. Every row past len is zero: rows only ever come from
// make, and del and reset zero what they drop.
func (t *footprintTable) grow(n int) {
	if n <= cap(t.rows) {
		t.rows = t.rows[:n]
		return
	}
	c := max(n, 2*cap(t.rows), 64)
	rows := make([]footprintRow, n, c)
	copy(rows, t.rows)
	t.rows = rows
}

// del removes id; removing an absent id does nothing.
func (t *footprintTable) del(id ObserverID) {
	if id >= denseObserverLimit {
		if i, ok := t.findOver(id); ok {
			t.over = slices.Delete(t.over, i, i+1)
			t.n--
		}
		return
	}
	if int(id) < len(t.rows) && t.rows[id].ok {
		t.rows[id] = footprintRow{}
		t.n--
	}
}

// len is the number of stored ids.
func (t *footprintTable) len() int { return t.n }

// reset removes every id.
func (t *footprintTable) reset() {
	clear(t.rows)
	t.rows = t.rows[:0]
	t.over = nil
	t.n = 0
}

// appendIDs appends every stored id to dst in ascending order.
func (t *footprintTable) appendIDs(dst []ObserverID) []ObserverID {
	for i := range t.rows {
		if t.rows[i].ok {
			dst = append(dst, ObserverID(i))
		}
	}
	for _, o := range t.over {
		dst = append(dst, o.id)
	}
	return dst
}
