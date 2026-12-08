package cob

import (
	"math/rand"
	"reflect"
	"testing"

	"github.com/nanolathe-gg/nanolathe/internal/model"
)

// TestInterpolateMatchesReference locks the piece pass's idle-piece skip,
// per-piece cache-counter batching and visiting set to the unbatched pass
// over randomized animation lanes, including lanes in states no opcode
// produces. The live VM starts with no visiting set, which counts every piece
// live; between passes a random write lands on random pieces and marks them,
// as every handler that writes a lane must [04 §4.6] [03 R-COMP-01 §4].
func TestInterpolateMatchesReference(t *testing.T) {
	rng := rand.New(rand.NewSource(1))
	pick := func(vals ...int32) int32 { return vals[rng.Intn(len(vals))] }
	small := func() int32 { return pick(0, 0, 0, 1, -1, 3, -3, 700, -700, 40000, -40000, int32(rng.Uint32())) }
	for trial := 0; trial < 4000; trial++ {
		n := 1 + rng.Intn(12)
		if trial%8 == 0 {
			n = 60 + rng.Intn(12) // straddle the visiting set's word boundary
		}
		live := &VM{
			anims:      make([]pieceAnim, n),
			Pieces:     make([]model.PieceState, n-rng.Intn(2)),
			pieceBusy:  make([]bool, n-rng.Intn(2)),
			pieceFlags: make([]uint8, n-rng.Intn(2)),
			dirty:      rng.Intn(8) != 0,
		}
		randomLane := func() axisAnim {
			return axisAnim{
				moveTarget: small(),
				moveSpeed:  small(),
				moveBusy:   rng.Intn(2) == 0,
				turnTarget: uint16(rng.Intn(1 << 16)),
				turnSpeed:  small(),
				turnBusy:   rng.Intn(2) == 0,
				spinTarget: small(),
				spinAccel:  small(),
				spinActive: rng.Intn(2) == 0,
			}
		}
		for p := range live.anims {
			for axis := range live.anims[p].axes {
				if rng.Intn(3) == 0 {
					continue // left fully at rest
				}
				live.anims[p].axes[axis] = randomLane()
			}
		}
		for p := range live.Pieces {
			live.Pieces[p].RotX = uint16(rng.Intn(1 << 16))
			live.Pieces[p].RotY = uint16(pick(0, 1, 32768, 65535))
			live.Pieces[p].RotZ = uint16(rng.Intn(1 << 16))
			for axis := 0; axis < 3; axis++ {
				live.Pieces[p].Trans[axis] = fixedFromRaw(int64(small()))
			}
		}
		for p := range live.pieceBusy {
			live.pieceBusy[p] = rng.Intn(2) == 0
		}
		for p := range live.pieceFlags {
			live.pieceFlags[p] = uint8(rng.Intn(8))
		}
		ref := cloneInterpolationState(live)
		for pass := 0; pass < 6; pass++ {
			if pass > 0 && rng.Intn(2) == 0 {
				for k := rng.Intn(3); k >= 0; k-- {
					p, axis := rng.Intn(n), rng.Intn(3)
					lane := randomLane()
					live.anims[p].axes[axis], ref.anims[p].axes[axis] = lane, lane
					busy := rng.Intn(2) == 0
					if p < len(live.pieceBusy) {
						live.pieceBusy[p], ref.pieceBusy[p] = busy, busy
					}
					live.dirty, ref.dirty = true, true
					live.markAnimLive(p)
				}
			}
			delta := rng.Intn(6)
			live.interpolate(delta)
			ref.interpolateReference(delta)
			if !reflect.DeepEqual(live.anims, ref.anims) || !reflect.DeepEqual(live.Pieces, ref.Pieces) ||
				!reflect.DeepEqual(live.pieceBusy, ref.pieceBusy) || live.dirty != ref.dirty ||
				live.cacheRevision != ref.cacheRevision || live.cacheValidityRevision != ref.cacheValidityRevision {
				t.Fatalf("trial %d pass %d delta %d: live pass diverged from reference", trial, pass, delta)
			}
		}
	}
}

func cloneInterpolationState(v *VM) *VM {
	c := &VM{
		anims:      make([]pieceAnim, len(v.anims)),
		Pieces:     make([]model.PieceState, len(v.Pieces)),
		pieceBusy:  make([]bool, len(v.pieceBusy)),
		pieceFlags: make([]uint8, len(v.pieceFlags)),
		dirty:      v.dirty,
	}
	copy(c.anims, v.anims)
	copy(c.Pieces, v.Pieces)
	copy(c.pieceBusy, v.pieceBusy)
	copy(c.pieceFlags, v.pieceFlags)
	return c
}

// TestPieceVisitingSetFollowsOpcodes runs random looping scripts of every
// lane-writing opcode — move, turn, spin, stop-spin, move-now, turn-now —
// with sleeps and waits, on two VMs. One keeps its visiting set as the
// handlers maintain it; the other has every piece marked live before each
// drain, which is the pass before the set existed. Every lane, pose, busy
// flag, dirty flag, cache counter and thread must match after every drain,
// so a handler that can take a piece out of rest without marking it fails
// here [04 §4.6].
func TestPieceVisitingSetFollowsOpcodes(t *testing.T) {
	rng := rand.New(rand.NewSource(2))
	pick := func(vals ...int32) int32 { return vals[rng.Intn(len(vals))] }
	speed := func() int32 {
		return pick(0, 0, 29, -29, 30, 300, -300, 9000, -9000, 1<<16, -(1 << 16), int32(rng.Uint32()))
	}
	target := func() int32 { return pick(0, 1, -1, 1<<16, -(1 << 16), 0x4000, 0x8000, 0xc000, int32(rng.Uint32())) }
	for trial := 0; trial < 1500; trial++ {
		n := 1 + rng.Intn(6)
		if trial%5 == 0 {
			n = 62 + rng.Intn(8)
		}
		pieces := make([]string, n)
		for i := range pieces {
			pieces[i] = "p"
		}
		var code []uint32
		push := func(v int32) { code = append(code, 0x10021001, uint32(v)) }
		for k := 4 + rng.Intn(12); k > 0; k-- {
			piece, axis := uint32(rng.Intn(n)), uint32(rng.Intn(3))
			switch rng.Intn(9) {
			case 0: // move: speed, then target on top
				push(speed())
				push(target())
				code = append(code, 0x10001000, piece, axis)
			case 1: // turn
				push(speed())
				push(target())
				code = append(code, 0x10002000, piece, axis)
			case 2: // spin: acceleration, then speed on top
				push(speed())
				push(speed())
				code = append(code, 0x10003000, piece, axis)
			case 3: // stop-spin
				push(speed())
				code = append(code, 0x10004000, piece, axis)
			case 4:
				push(target())
				code = append(code, 0x1000b000, piece, axis) // move-now
			case 5:
				push(target())
				code = append(code, 0x1000c000, piece, axis) // turn-now
			case 6:
				code = append(code, 0x10011000, piece, axis) // wait-for-turn
			case 7:
				code = append(code, 0x10012000, piece, axis) // wait-for-move
			default:
				push(pick(0, 33, 100, 1000))
				code = append(code, 0x10013000) // sleep
			}
		}
		push(pick(33, 100))
		code = append(code, 0x10013000, 0x10064000, 0) // sleep, jump to the top
		prog := synthProg(code, pieces, 0, []int{0})
		live, ref := newTestVM(prog), newTestVM(prog)
		for p := range live.pieceFlags {
			f := uint8(rng.Intn(8))
			live.pieceFlags[p], ref.pieceFlags[p] = f, f
		}
		for k := 1 + rng.Intn(3); k > 0; k-- {
			live.Start(0, nil)
			ref.Start(0, nil)
		}
		for tick := 0; tick < 40; tick++ {
			delta := rng.Intn(4)
			ref.allAnimLive()
			live.Drain(delta)
			ref.Drain(delta)
			if !reflect.DeepEqual(live.anims, ref.anims) || !reflect.DeepEqual(live.Pieces, ref.Pieces) ||
				!reflect.DeepEqual(live.pieceBusy, ref.pieceBusy) || live.dirty != ref.dirty ||
				live.Threads != ref.Threads ||
				live.cacheRevision != ref.cacheRevision || live.cacheValidityRevision != ref.cacheValidityRevision {
				t.Fatalf("trial %d tick %d delta %d: visiting set diverged from the full pass", trial, tick, delta)
			}
		}
	}
}

// TestRetailRestoreMarksEveryPieceLive restores randomized moving lanes into
// a fresh VM, whose visiting set is empty, and requires its first piece pass
// to match the full reference pass: a restore must put every piece back in
// the set [08 R-SAVE-02 §9][04 §4.6].
func TestRetailRestoreMarksEveryPieceLive(t *testing.T) {
	rng := rand.New(rand.NewSource(3))
	small := func() int32 { return []int32{0, 1, -1, 300, -300, 1 << 16}[rng.Intn(6)] }
	for trial := 0; trial < 200; trial++ {
		pieces := make([]string, 1+rng.Intn(70))
		prog := &Program{Pieces: pieces, SourceChecksum: 0xabcd1234}
		src := NewVM(prog)
		for p := range src.anims {
			for axis := range src.anims[p].axes {
				src.anims[p].axes[axis] = axisAnim{moveTarget: small(), moveSpeed: small(), turnSpeed: small(), spinTarget: small(), spinAccel: small()}
			}
		}
		image, err := RetailScriptImage(src)
		if err != nil {
			t.Fatal(err)
		}
		live, ref := NewVM(prog), NewVM(prog)
		if err := RetailScriptRestore(live, image); err != nil {
			t.Fatal(err)
		}
		if err := RetailScriptRestore(ref, image); err != nil {
			t.Fatal(err)
		}
		live.interpolate(1)
		ref.interpolateReference(1)
		if !reflect.DeepEqual(live.anims, ref.anims) || !reflect.DeepEqual(live.Pieces, ref.Pieces) ||
			!reflect.DeepEqual(live.pieceBusy, ref.pieceBusy) || live.dirty != ref.dirty {
			t.Fatalf("trial %d: restored VM's first pass diverged from the full pass", trial)
		}
	}
}
