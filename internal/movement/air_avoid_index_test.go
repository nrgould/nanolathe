package movement

import (
	"math/rand"
	"testing"
)

// airAvoidScanPictureOrder is airAvoid's scan of one heading as it read
// every circle in picture order before the centre grid.
func airAvoidScanPictureOrder(px, pz, vx, vz, dist, dx, dz int64, threats []airThreat) int {
	hit, nearest := -1, int64(1)<<62
	for i := range threats {
		t := &threats[i]
		cx, cz := t.x-px, t.z-pz
		proj := (cx*vx + cz*vz) / 8192
		if proj <= 0 || proj > dist+t.r {
			continue
		}
		if abs64((cx*vz-cz*vx)/8192) >= t.r {
			continue
		}
		if cx*cx+cz*cz <= t.r*t.r {
			continue
		}
		ex, ez := t.x-dx, t.z-dz
		if ex*ex+ez*ez <= t.r*t.r {
			continue
		}
		if proj < nearest {
			hit, nearest = i, proj
		}
	}
	return hit
}

// The centre grid's sweep (avoidScan) must pick exactly the circle the
// picture-order scan picks, for every heading. Circles are laid at and just
// beyond the edges of what a heading can reach: ahead by about dist plus the
// radius, abeam by about the radius, just behind the aircraft, holding the
// aircraft or the destination, sharing a distance ahead with another circle,
// and outside the grid's domain. This is this build's own arithmetic
// contract, not a retail claim.
func TestAirAvoidScanMatchesPictureOrder(t *testing.T) {
	rnd := rand.New(rand.NewSource(23))
	span := func(n int64) int64 { return rnd.Int63n(2*n+1) - n }
	var idx airPointIndex
	for trial := 0; trial < 3000; trial++ {
		px, pz := span(6000), span(6000)
		h := uint16(rnd.Intn(65536))
		vx, vz := airDir(h)
		n := vx*vx + vz*vz
		dist := rnd.Int63n(3000)
		if trial%9 == 0 {
			dist = rnd.Int63n(4)
		}
		dx, dz := airAlong(px, pz, h+uint16(span(0x800)), dist)
		count := 33 + rnd.Intn(300)
		if trial%7 == 0 {
			count = rnd.Intn(32) // too few for an index: the plain scan
		}
		ts := make([]airThreat, 0, count+8)
		for len(ts) < count {
			r := 48 + rnd.Int63n(900)
			if rnd.Intn(13) == 0 {
				r = rnd.Int63n(3)
			}
			var x, z int64
			switch rnd.Intn(6) {
			case 0, 1:
				// At the edge of the swept band: a, b are the distance ahead
				// and abeam in 8192ths, near their bounds.
				a := (dist+r+span(2))*8192 + span(9000)
				if rnd.Intn(4) == 0 {
					a = span(9000) // about level with the aircraft
				}
				b := (r+span(1))*8192 + span(9000)
				if rnd.Intn(2) == 0 {
					b = -b
				}
				if rnd.Intn(3) == 0 {
					b = span(r * 8192)
				}
				x, z = px+(a*vx+b*vz)/n, pz+(a*vz-b*vx)/n
			case 2:
				x, z = px+span(r), pz+span(r) // round the aircraft
			case 3:
				x, z = dx+span(r), dz+span(r) // round the destination
			case 4:
				if len(ts) > 0 {
					c := ts[rnd.Intn(len(ts))]
					x, z, r = c.x, c.z, c.r // an equal distance ahead
					if rnd.Intn(2) == 0 {
						r += span(3)
					}
					break
				}
				fallthrough
			default:
				x, z = px+span(5000), pz+span(5000)
			}
			ts = append(ts, airThreat{x: x, z: z, r: r, w: 1 + rnd.Int63n(40)})
		}
		switch trial % 11 {
		case 3:
			// Outside the grid's domain, or with no radius: tested apart.
			ts = append(ts, airThreat{x: airCentreSafe + 1 + rnd.Int63n(5), z: pz, r: airCentreSafe + 5000, w: 3})
			ts = append(ts, airThreat{x: px + span(400), z: pz + span(400), r: -1 - rnd.Int63n(400), w: 3})
		case 5:
			// A centre far enough off that the rectangle is too big for a grid.
			ts = append(ts, airThreat{x: px + 900000, z: pz - 900000, r: 300, w: 3})
		}
		rnd.Shuffle(len(ts), func(i, j int) { ts[i], ts[j] = ts[j], ts[i] })
		idx.rebuild(ts)
		for k := 0; k < 24; k++ {
			hk := h + uint16(span(0x1800))
			if k%6 == 5 {
				hk = uint16(rnd.Intn(65536))
			}
			kx, kz := airDir(hk)
			if got, want := idx.avoidScan(px, pz, kx, kz, dist, dx, dz, ts), airAvoidScanPictureOrder(px, pz, kx, kz, dist, dx, dz, ts); got != want {
				t.Fatalf("trial %d heading %#x from (%d,%d) dist %d: grid chose %d, picture order %d", trial, hk, px, pz, dist, got, want)
			}
			if got, want := (*airPointIndex)(nil).avoidScan(px, pz, kx, kz, dist, dx, dz, ts), airAvoidScanPictureOrder(px, pz, kx, kz, dist, dx, dz, ts); got != want {
				t.Fatalf("trial %d heading %#x: unindexed scan chose %d, picture order %d", trial, hk, got, want)
			}
		}
		var a, b airPilot
		if got, want := airAvoid(&a, px, pz, h, dist, dx, dz, ts, &idx), airAvoid(&b, px, pz, h, dist, dx, dz, ts, nil); got != want || a != b {
			t.Fatalf("trial %d: airAvoid through the grid %#x side %d, plain %#x side %d", trial, got, a.avoidSide, want, b.avoidSide)
		}
	}
}

// airPointExposure skips a circle by its squared distance before taking the
// root. Locked against the root-first sum for points at and around the rim.
func TestAirPointExposureSquareSkip(t *testing.T) {
	rnd := rand.New(rand.NewSource(29))
	span := func(n int64) int64 { return rnd.Int63n(2*n+1) - n }
	rootFirst := func(x, z int64, ts []airThreat) int64 {
		var sum int64
		for i := range ts {
			t := &ts[i]
			dx, dz := t.x-x, t.z-z
			d := isqrt64(dx*dx + dz*dz)
			if d >= t.r {
				continue
			}
			sum += t.w * (64 + (t.r-d)*64/t.r)
		}
		return sum
	}
	for trial := 0; trial < 200000; trial++ {
		r := rnd.Int63n(1200) - 2
		x, z := span(8000), span(8000)
		// A point at about the radius from the centre, on a random bearing.
		vx, vz := airDir(uint16(rnd.Intn(65536)))
		off := r + span(2)
		px, pz := x+vx*off/8192+span(1), z+vz*off/8192+span(1)
		ts := []airThreat{{x: x, z: z, r: r, w: 1 + rnd.Int63n(50)}}
		if trial%97 == 0 {
			ts[0].r = 1<<31 + rnd.Int63n(4) - 2
			ts[0].x = x + 1<<31
		}
		if got, want := airPointExposure(px, pz, ts), rootFirst(px, pz, ts); got != want {
			t.Fatalf("point (%d,%d) circle (%d,%d) r %d: %d, root first %d", px, pz, x, z, ts[0].r, got, want)
		}
	}
}

// The cover-exit walk asks the circle that covered the previous step first.
// Locked against the plain walk from random points and bearings, with
// circles that carry no rate and, in some pictures, rates below zero.
func TestAirCoverExitAsksLastCircleFirst(t *testing.T) {
	rnd := rand.New(rand.NewSource(31))
	span := func(n int64) int64 { return rnd.Int63n(2*n+1) - n }
	var idx airPointIndex
	for trial := 0; trial < 400; trial++ {
		ts := make([]airThreat, 40+rnd.Intn(400))
		for i := range ts {
			ts[i] = airThreat{x: span(4000), z: span(4000), r: rnd.Int63n(700), w: rnd.Int63n(30)}
			if trial%5 == 0 && rnd.Intn(9) == 0 {
				ts[i].w = -ts[i].w
			}
		}
		if trial%5 == 0 {
			// Rates that cancel: points inside both circles are not covered.
			for i := 0; i < 20; i++ {
				c := ts[rnd.Intn(len(ts))]
				c.w = -c.w
				ts = append(ts, c)
			}
		}
		if trial%13 == 0 {
			ts = append(ts, airThreat{x: 1 << 60, z: 3, r: 1 << 61, w: 5})
		}
		idx.rebuild(ts)
		for k := 0; k < 40; k++ {
			x, z, b, limit := span(4500), span(4500), uint16(rnd.Intn(65536)), rnd.Int63n(3000)
			if got, want := airCoverExitIndexed(x, z, b, ts, limit, &idx), airCoverExit(x, z, b, ts, limit); got != want {
				t.Fatalf("trial %d from (%d,%d) bearing %#x limit %d: %d, plain walk %d", trial, x, z, b, limit, got, want)
			}
		}
	}
}

// The sweep's bounds hold circle by circle, without the slack of a grid
// cell: every circle the picture-order scan can choose meets airAvoidBounds
// at its own radius. Circles are laid about the bounds.
func TestAirSweepBoundsHoldPerCircle(t *testing.T) {
	rnd := rand.New(rand.NewSource(41))
	span := func(n int64) int64 { return rnd.Int63n(2*n+1) - n }
	for trial := 0; trial < 400000; trial++ {
		r := rnd.Int63n(900)
		if trial%7 == 0 {
			r = rnd.Int63n(4)
		}
		vx, vz := airDir(uint16(rnd.Intn(65536)))
		n := vx*vx + vz*vz
		dist := rnd.Int63n(3000)
		a := (dist+r+span(1))*8192 + span(8192)
		if trial%3 == 0 {
			a = span(9000)
		}
		b := (r+span(1))*8192 + span(8192)
		if rnd.Intn(2) == 0 {
			b = -b
		}
		px, pz := span(5000), span(5000)
		c := airThreat{x: px + (a*vx+b*vz)/n, z: pz + (a*vz-b*vx)/n, r: r, w: 1}
		if airAvoidScanPictureOrder(px, pz, vx, vz, dist, px+9000, pz+9000, []airThreat{c}) == 0 {
			cx, cz := c.x-px, c.z-pz
			am, bm := airAvoidBounds(dist, r)
			if A, B := cx*vx+cz*vz, cx*vz-cz*vx; A <= 0 || A >= am || abs64(B) >= bm {
				t.Fatalf("avoid: circle (%d,%d) r %d passes at A %d B %d, outside (0, %d) and ±%d", cx, cz, r, A, B, am, bm)
			}
		}
	}
}
