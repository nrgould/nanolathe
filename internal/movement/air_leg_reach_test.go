package movement

import (
	"math/rand"
	"testing"
)

// airSegmentExposure and airTransit skip a circle whose box lies outside the
// leg's reach before their arithmetic (airLegReach). The two functions below
// are those sums with no skip. This locks the skip as changing no answer,
// circle by circle, for circles laid at and around the edge of the reach on
// every side of the leg: beside it, behind its start and past its end, and
// for legs of every length down to nothing. It is this build's own
// arithmetic contract, not a retail claim.
func TestAirLegReachSkipsOnlyCirclesThatAddNothing(t *testing.T) {
	rnd := rand.New(rand.NewSource(11))
	span := func(n int64) int64 { return rnd.Int63n(2*n+1) - n }
	for trial := 0; trial < 400000; trial++ {
		ax, az := span(9000), span(9000)
		var bx, bz int64
		switch trial % 4 {
		case 0:
			bx, bz = ax+span(6), az+span(6)
		case 1:
			bx, bz = ax+span(300), az+span(300)
		case 2:
			bx, bz = ax+span(9000), az
		default:
			bx, bz = ax+span(9000), az+span(9000)
		}
		r := rnd.Int63n(900)
		if trial%17 == 0 {
			r = rnd.Int63n(4)
		}
		// A point on or just off the leg's line, then out from it by about
		// the radius, so the circle sits at the edge of reaching the leg.
		k := rnd.Int63n(141) - 20 // -20%..120% of the way along
		fx, fz := ax+(bx-ax)*k/100, az+(bz-az)*k/100
		off := r + span(40)
		var cx, cz int64
		switch rnd.Intn(4) {
		case 0:
			cx, cz = fx+off, fz+span(3)
		case 1:
			cx, cz = fx-off, fz+span(3)
		case 2:
			cx, cz = fx+span(3), fz+off
		default:
			cx, cz = fx+span(3), fz-off
		}
		if trial%5 == 0 {
			// Out along the leg's own normal instead.
			nx, nz := -(bz - az), bx-ax
			if n := isqrt64(nx*nx + nz*nz); n > 0 {
				cx, cz = fx+nx*off/n, fz+nz*off/n
			}
		}
		th := []airThreat{{x: cx, z: cz, r: r, w: 1 + rnd.Int63n(50)}}
		if trial%3 == 0 {
			th[0].missile = 1 + rnd.Int63n(8<<16)
		}
		v := rnd.Int63n(12 << 16)
		if got, want := airSegmentExposure(ax, az, bx, bz, v, th), airSegmentExposureEveryCircle(ax, az, bx, bz, v, th); got != want {
			t.Fatalf("exposure of leg (%d,%d)→(%d,%d) to circle (%d,%d) r %d: %d, every circle summed %d", ax, az, bx, bz, cx, cz, r, got, want)
		}
		ge, gx := airTransit(ax, az, bx, bz, th)
		we, wx := airTransitEveryCircle(ax, az, bx, bz, th)
		if ge != we || gx != wx {
			t.Fatalf("transit of leg (%d,%d)→(%d,%d) past circle (%d,%d) r %d: %d, %d; every circle summed %d, %d", ax, az, bx, bz, cx, cz, r, ge, gx, we, wx)
		}
	}
}

func airSegmentExposureEveryCircle(ax, az, bx, bz, v int64, threats []airThreat) int64 {
	dx, dz := bx-ax, bz-az
	l := isqrt64(dx*dx + dz*dz)
	var sum int64
	for i := range threats {
		t := &threats[i]
		cx, cz := t.x-ax, t.z-az
		r2 := t.r * t.r
		if l == 0 {
			continue
		}
		proj := (cx*dx + cz*dz) / l
		d2 := cx*cx + cz*cz - proj*proj
		if d2 < 0 {
			d2 = 0
		}
		if d2 >= r2 {
			continue
		}
		h := isqrt64(r2 - d2)
		s0, s1 := max(proj-h, 0), min(proj+h, l)
		if s1 <= s0 {
			continue
		}
		d := isqrt64(d2)
		if t.missile == 0 || 2*v < t.missile {
			// A leg passing close over the turret is worth more than one
			// grazing the edge of its reach: up to double at the centre.
			sum += (s1 - s0) * t.w * (2*t.r - d) / t.r
			continue
		}
		// A tracking missile pursues the aircraft's current position after a
		// leading launch [06 §6.7], so against an aircraft flying at least
		// half its speed how often it hits depends on where the launcher sits
		// off the nose. Nanolathe's aircraft lab measured Hawks at full speed
		// hit about four times as often with the launcher 45 to 90 degrees
		// off the nose as head-on, about half as often 90 to 135 degrees off,
		// and almost never once it is behind: a leg straight over a launcher
		// is safer than one passing it at a few hundred units. Slower
		// aircraft were hit about as often from every side. The weights are
		// sixteenths of the crossing rate, which counts double, as a pass
		// over the turret does under the plain rule.
		marks := [4]int64{proj - d, proj, proj + d, l}
		weights := [4]int64{4, 16, 7, 1}
		from := s0
		var w16 int64
		for k, m := range marks {
			to := min(max(m, s0), s1)
			if to > from {
				w16 += (to - from) * weights[k]
				from = to
			}
		}
		sum += w16 * t.w / 8
	}
	return sum
}

func airTransitEveryCircle(ax, az, bx, bz int64, threats []airThreat) (extra, expo int64) {
	dx, dz := bx-ax, bz-az
	l := isqrt64(dx*dx + dz*dz)
	if l == 0 {
		return 0, 0
	}
	for i := range threats {
		t := &threats[i]
		cx, cz := t.x-ax, t.z-az
		r2 := t.r * t.r
		proj := (cx*dx + cz*dz) / l
		d2 := max(cx*cx+cz*cz-proj*proj, 0)
		if d2 >= r2 {
			continue
		}
		h := isqrt64(r2 - d2)
		s0, s1 := max(proj-h, 0), min(proj+h, l)
		if s1 <= s0 {
			continue
		}
		inA := cx*cx+cz*cz <= r2
		ex, ez := t.x-bx, t.z-bz
		inB := ex*ex+ez*ez <= r2
		if inA || inB {
			expo += (s1 - s0) * t.w
		} else {
			// Round the circle: about half its circumference for a central
			// crossing, less for a glancing one.
			extra += (s1 - s0) * 3 / 5
		}
	}
	return extra, expo
}
