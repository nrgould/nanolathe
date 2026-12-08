package cob

import (
	"math/rand"
	"reflect"
	"testing"

	"github.com/nanolathe-gg/nanolathe/internal/model"
)

// TestInterpolateMatchesReference locks the piece pass's idle-piece skip and
// per-piece cache-counter batching to the unbatched pass over randomized
// animation lanes, including lanes in states no opcode produces, so the
// shortcut cannot depend on an invariant of the issuing handlers [04 §4.6]
// [03 R-COMP-01 §4].
func TestInterpolateMatchesReference(t *testing.T) {
	rng := rand.New(rand.NewSource(1))
	pick := func(vals ...int32) int32 { return vals[rng.Intn(len(vals))] }
	small := func() int32 { return pick(0, 0, 0, 1, -1, 3, -3, 700, -700, 40000, -40000, int32(rng.Uint32())) }
	for trial := 0; trial < 4000; trial++ {
		n := 1 + rng.Intn(12)
		live := &VM{
			anims:      make([]pieceAnim, n),
			Pieces:     make([]model.PieceState, n-rng.Intn(2)),
			pieceBusy:  make([]bool, n-rng.Intn(2)),
			pieceFlags: make([]uint8, n-rng.Intn(2)),
			dirty:      rng.Intn(8) != 0,
		}
		for p := range live.anims {
			for axis := range live.anims[p].axes {
				if rng.Intn(3) == 0 {
					continue // left fully at rest
				}
				live.anims[p].axes[axis] = axisAnim{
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
