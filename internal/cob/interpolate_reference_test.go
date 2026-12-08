package cob

// interpolateReference is the piece pass as it stood before the idle-piece
// skip and the per-piece cache-counter batching. The equivalence test drives
// it beside the live pass to prove both compute the same tick [04 §4.6].
func (v *VM) interpolateReference(delta int) {
	if delta == 0 || !v.dirty || len(v.anims) == 0 {
		return
	}
	v.dirty = false
	// Deterministic iteration: pieces ascending (I1) [04 §4.2]; axis 0..2.
	for p := range v.anims {
		if p >= len(v.Pieces) {
			continue
		}
		if p < len(v.pieceBusy) {
			v.pieceBusy[p] = false
		}
		for axis := 0; axis < 3; axis++ {
			anim := &v.anims[p].axes[axis]
			// Move block, first of the three per-axis blocks [04 §4.6].
			// The per-tick step was already divided by the tick denominator
			// when the move was issued (speed/30, truncated); no remainder
			// carries between ticks [04 §4.6].
			if anim.moveBusy {
				// A zero speed lets the wait guard resume on its next interpreter entry [04 §4.6].
				if anim.moveSpeed == 0 {
					// Zero per-tick step: no motion, clear busy so wait wakes; dirty still implied for one tick via the issuing handler [04 §4.6].
					anim.moveBusy = false
				} else {
					// Translation arithmetic wraps before the signed arrival test;
					// stored speed selects its direction even for negative script
					// speeds [04 §4.6].
					next := int32(v.Pieces[p].Trans[axis].Raw()) + anim.moveSpeed*int32(delta)
					if (anim.moveSpeed > 0 && next >= anim.moveTarget) ||
						(anim.moveSpeed < 0 && next <= anim.moveTarget) {
						next = anim.moveTarget
						anim.moveBusy = false
						anim.moveSpeed = 0
					}
					v.setPieceTrans(p, axis, fixedFromRaw(int64(next)))
				}
			}
			// Acceleration-ramp block, second of the three, then rotation/spin
			// third [04 §4.6], with inclusive clamping on reaching or crossing
			// the target.
			// The signed acceleration is added directly. Its sign selects the
			// inclusive clamp direction; it is not an approach magnitude [04 §4.6].
			if anim.spinAccel != 0 {
				// Ramp adds one signed stored-word acceleration per pass. The
				// word narrows before its signed inclusive clamp [04 §4.6].
				next := anim.turnSpeed + anim.spinAccel
				if (anim.spinAccel < 0 && next <= anim.spinTarget) || (anim.spinAccel > 0 && next >= anim.spinTarget) {
					anim.turnSpeed = anim.spinTarget
					anim.spinAccel = 0
				} else {
					anim.turnSpeed = next
				}
			}
			anim.turnBusy = !anim.spinActive && anim.turnSpeed != 0
			if anim.spinActive {
				// The angle increment is already perTick * delta [04 §4.6]; zero speed still dirties the piece, and the wait guard resumes on its next entry.
				if anim.turnSpeed != 0 {
					step := int64(anim.turnSpeed) * int64(delta) // already trunc(speed/30) [04 §4.6]
					if step != 0 {
						v.setPieceAngle(p, axis, v.Pieces[p].GetAngle(axis)+uint16(step)) // wraps [03 §2.4] C22 (I2)
					}
				}
				// The spin marker survives stop-spin; only turn or turn-now replaces it [04 §4.6].
				// A zero-speed spin has no motion; the per-piece reduction clears dirty and a later wait guard observes the zero speed [04 §4.6].
			} else if anim.turnBusy {
				// Turn uses the already-divided per-tick speed [04 §4.6]; a shortest-arc tie at exactly the half-circle boundary keeps the script's sign rather than flipping it [04 §4.6].
				if anim.turnSpeed == 0 {
					anim.turnBusy = false
				} else {
					cur := v.Pieces[p].GetAngle(axis) // [03 §2.4] C21 uint16
					target := anim.turnTarget
					if cur == target {
						anim.turnBusy = false
						anim.turnSpeed = 0
					} else {
						step := int64(anim.turnSpeed) * int64(delta) // already perTick [04 §4.6]
						mag := step
						if mag < 0 {
							mag = -mag
						}
						// The issued signed step selects the arc. In particular, a
						// 0x8000 tie retains script direction instead of becoming the
						// negative int16 difference [04 §4.6].
						var remaining int64
						if anim.turnSpeed > 0 {
							remaining = int64(uint16(target - cur))
						} else {
							remaining = int64(uint16(cur - target))
						}
						if remaining <= mag {
							v.setPieceAngle(p, axis, target) // snap on inclusive arrival [04 §4.6]
							anim.turnBusy = false
							anim.turnSpeed = 0
						} else if anim.turnSpeed > 0 {
							v.setPieceAngle(p, axis, uint16(int64(cur)+mag))
						} else {
							v.setPieceAngle(p, axis, uint16(int64(cur)-mag))
						}
					}
				}
			}
		}
		if p < len(v.pieceBusy) {
			for axis := 0; axis < 3; axis++ {
				anim := &v.anims[p].axes[axis]
				if anim.moveBusy || anim.turnSpeed != 0 || anim.spinAccel != 0 {
					v.pieceBusy[p] = true
					v.dirty = true
					break
				}
			}
		}
	}
}
