package cob

import (
	"math/rand"
	"reflect"
	"testing"
)

// mappedRenderRecord is the shape of a production unit's render binding: a
// model record reached through a script-to-model piece map, with script
// pieces the model lacks reading 0x06 and dropping writes [04 R-COB-01 §4].
type mappedRenderRecord struct {
	model    []uint8
	pieceMap []int
	view     []uint8
}

func (r *mappedRenderRecord) project(dst []uint8) []uint8 {
	for i, m := range r.pieceMap {
		if m >= 0 && m < len(r.model) {
			dst[i] = r.model[m]
		} else {
			dst[i] = 0x06
		}
	}
	return dst
}

func (r *mappedRenderRecord) set(piece int, mask uint8, on bool) bool {
	if piece < 0 || piece >= len(r.pieceMap) || (mask != 0x01 && mask != 0x02 && mask != 0x04) {
		return false
	}
	m := r.pieceMap[piece]
	if m < 0 {
		return true
	}
	if m >= len(r.model) {
		return false
	}
	if on {
		r.model[m] |= mask
	} else {
		r.model[m] &^= mask
	}
	if r.view != nil {
		r.project(r.view)
	}
	return true
}

// TestRenderFlagViewMatchesGetter locks the view binding to the getter it
// stands for. One VM reads a fixed view rewritten in place by its setter; the
// other calls a getter that builds a fresh projection on every call. Random
// looping scripts mix every lane-writing opcode with all six flag opcodes, so
// the piece pass's cache gate and the flag setter's validity test both read
// flags that change between and within ticks [04 §"Piece flag polarity"]
// [03 R-COMP-01 §4].
func TestRenderFlagViewMatchesGetter(t *testing.T) {
	rng := rand.New(rand.NewSource(3))
	pick := func(vals ...int32) int32 { return vals[rng.Intn(len(vals))] }
	speed := func() int32 { return pick(0, 29, -29, 300, -300, 9000, -9000, 1<<16, int32(rng.Uint32())) }
	target := func() int32 { return pick(0, 1, -1, 1<<16, 0x4000, 0x8000, int32(rng.Uint32())) }
	flagOps := []uint32{0x10005000, 0x10006000, 0x10007000, 0x10008000, 0x1000d000, 0x1000e000}
	diverged := 0
	for trial := 0; trial < 800; trial++ {
		n := 1 + rng.Intn(8)
		pieces := make([]string, n)
		for i := range pieces {
			pieces[i] = "p"
		}
		var code []uint32
		push := func(v int32) { code = append(code, 0x10021001, uint32(v)) }
		for k := 4 + rng.Intn(14); k > 0; k-- {
			piece, axis := uint32(rng.Intn(n)), uint32(rng.Intn(3))
			switch rng.Intn(6) {
			case 0:
				push(speed())
				push(target())
				code = append(code, 0x10001000, piece, axis) // move
			case 1:
				push(speed())
				push(target())
				code = append(code, 0x10002000, piece, axis) // turn
			case 2:
				push(speed())
				push(speed())
				code = append(code, 0x10003000, piece, axis) // spin
			case 3:
				push(pick(0, 33, 100))
				code = append(code, 0x10013000) // sleep
			default:
				code = append(code, flagOps[rng.Intn(len(flagOps))], piece)
			}
		}
		push(pick(33, 66))
		code = append(code, 0x10013000, 0x10064000, 0) // sleep, jump to the top
		prog := synthProg(code, pieces, 0, []int{0})

		model := make([]uint8, n)
		for i := range model {
			model[i] = uint8(rng.Intn(8))
		}
		pieceMap := make([]int, n)
		for i := range pieceMap {
			pieceMap[i] = rng.Intn(n+1) - 1 // -1 is a script piece with no model piece
		}
		viewRec := &mappedRenderRecord{model: append([]uint8(nil), model...), pieceMap: pieceMap, view: make([]uint8, n)}
		viewRec.project(viewRec.view)
		getRec := &mappedRenderRecord{model: append([]uint8(nil), model...), pieceMap: pieceMap}

		viewVM, getVM := newTestVM(prog), newTestVM(prog)
		viewVM.BindRenderFlagView(viewRec.view, viewRec.set)
		getVM.BindRenderFlagHandlers(func() []uint8 { return getRec.project(make([]uint8, n)) }, getRec.set)
		for k := 1 + rng.Intn(3); k > 0; k-- {
			viewVM.Start(0, nil)
			getVM.Start(0, nil)
		}
		for tick := 0; tick < 40; tick++ {
			delta := rng.Intn(4)
			viewVM.Drain(delta)
			getVM.Drain(delta)
			if !reflect.DeepEqual(viewVM.Pieces, getVM.Pieces) || viewVM.Threads != getVM.Threads ||
				!reflect.DeepEqual(viewRec.model, getRec.model) ||
				!reflect.DeepEqual(viewVM.renderPieceFlags(), getVM.renderPieceFlags()) ||
				viewVM.cacheRevision != getVM.cacheRevision || viewVM.cacheValidityRevision != getVM.cacheValidityRevision {
				t.Fatalf("trial %d tick %d: view binding diverged from its getter", trial, tick)
			}
		}
		if viewVM.cacheRevision != 0 {
			diverged++
		}
	}
	if diverged == 0 {
		t.Fatal("no trial reached the cache gate; the comparison proves nothing")
	}
}

// TestRenderFlagViewFollowsGetterBinding checks that every other render
// binding drops the view, so a stale view never answers for a newer getter.
func TestRenderFlagViewFollowsGetterBinding(t *testing.T) {
	prog := synthProg([]uint32{0x10065000}, []string{"a", "b"}, 0, []int{0})
	stale, fresh := []uint8{0x01, 0x01}, []uint8{0x07, 0x06}
	rebinds := map[string]func(*VM){
		"handlers": func(v *VM) { v.BindRenderFlagHandlers(func() []uint8 { return fresh }, nil) },
		"slice":    func(v *VM) { v.BindRenderFlags(fresh) },
		"unbind":   func(v *VM) { v.UnbindRenderFlags(); copy(v.pieceFlags, fresh) },
		"program":  func(v *VM) { v.SetProgram(prog); copy(v.pieceFlags, fresh) },
		"view":     func(v *VM) { v.BindRenderFlagView(fresh, nil) },
	}
	for _, name := range []string{"handlers", "slice", "unbind", "program", "view"} {
		vm := newTestVM(prog)
		vm.BindRenderFlagView(stale, nil)
		rebinds[name](vm)
		if got := vm.renderPieceFlags(); !reflect.DeepEqual(got, fresh) {
			t.Fatalf("%s: flags %v after rebinding, want %v", name, got, fresh)
		}
	}
}
