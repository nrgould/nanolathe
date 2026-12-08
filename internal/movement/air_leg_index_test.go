package movement

import (
	"math/rand"
	"testing"
)

// The planner's legs and the point exposure read only the circles the
// owner's index can put near them (airLegCircles, airPointExposureIndexed),
// summing in cell order instead of picture order. These tests lock each to
// the whole-picture scan it replaced, kept below unchanged, over random
// pictures large enough to be indexed: circles of mixed radii including the
// largest, rates of either sign and zero, tracking missiles, circles left out
// of the index's grids, and legs and points laid at the edge of reach. This
// is this build's own arithmetic contract, not a retail claim.

func airIndexTestPicture(rnd *rand.Rand, n int) []airThreat {
	span := func(v int64) int64 { return rnd.Int63n(2*v+1) - v }
	ts := make([]airThreat, n)
	for i := range ts {
		r := 40 + rnd.Int63n(700)
		switch rnd.Intn(12) {
		case 0:
			r = 1500 + rnd.Int63n(1500) // a few long reaches set the grid's largest radius
		case 1:
			r = rnd.Int63n(3) - 1 // degenerate, including below zero
		}
		ts[i] = airThreat{x: span(6000), z: span(6000), r: r, w: 1 + rnd.Int63n(400)}
		switch rnd.Intn(10) {
		case 0:
			ts[i].w = 0
		case 1:
			ts[i].w = -rnd.Int63n(50)
		case 2, 3:
			ts[i].missile = 1 + rnd.Int63n(10<<16)
		}
		if rnd.Intn(150) == 0 {
			ts[i].x += airCentreSafe + rnd.Int63n(4000) // out of the centre grid's domain
		}
	}
	return ts
}

func TestAirLegCirclesMatchTheWholePictureScan(t *testing.T) {
	rnd := rand.New(rand.NewSource(41))
	span := func(v int64) int64 { return rnd.Int63n(2*v+1) - v }
	swept := 0
	for pic := 0; pic < 300; pic++ {
		ts := airIndexTestPicture(rnd, 32+rnd.Intn(400))
		var idx airPointIndex
		idx.rebuild(ts)
		for trial := 0; trial < 400; trial++ {
			ax, az := span(7000), span(7000)
			var bx, bz int64
			switch trial % 4 {
			case 0:
				bx, bz = ax+span(6), az+span(6)
			case 1:
				bx, bz = ax+span(600), az+span(600)
			default:
				bx, bz = ax+span(6000), az+span(6000)
			}
			if trial%3 == 0 {
				// From the edge of a circle, so the leg starts or ends in it.
				c := &ts[rnd.Intn(len(ts))]
				vx, vz := airDir(uint16(rnd.Intn(65536)))
				off := c.r + span(3)
				ax, az = c.x+vx*off/8192, c.z+vz*off/8192
			}
			if _, ok := airLegCircles(&idx, ax-1, ax+1, az-1, az+1); ok {
				swept++
			}
			v := rnd.Int63n(12 << 16)
			if got, want := airSegmentExposureIndexed(ax, az, bx, bz, v, ts, &idx), airSegmentExposureScan(ax, az, bx, bz, v, ts); got != want {
				t.Fatalf("picture %d: exposure of leg (%d,%d)→(%d,%d): indexed %d, scan %d", pic, ax, az, bx, bz, got, want)
			}
			ge, gx := airTransitIndexed(ax, az, bx, bz, ts, &idx)
			we, wx := airTransitScan(ax, az, bx, bz, ts)
			if ge != we || gx != wx {
				t.Fatalf("picture %d: transit of leg (%d,%d)→(%d,%d): indexed %d, %d; scan %d, %d", pic, ax, az, bx, bz, ge, gx, we, wx)
			}
		}
	}
	if swept == 0 {
		t.Fatal("no leg was read through the centre grid")
	}
}

func TestAirPointExposureIndexedMatchesTheWholePictureScan(t *testing.T) {
	rnd := rand.New(rand.NewSource(43))
	span := func(v int64) int64 { return rnd.Int63n(2*v+1) - v }
	for pic := 0; pic < 300; pic++ {
		ts := airIndexTestPicture(rnd, 32+rnd.Intn(400))
		var idx airPointIndex
		idx.rebuild(ts)
		if !idx.ready {
			t.Fatalf("picture %d of %d circles was not indexed", pic, len(ts))
		}
		for trial := 0; trial < 400; trial++ {
			x, z := span(7000), span(7000)
			if trial%2 == 0 {
				// At about the rim of a circle, on a random bearing.
				c := &ts[rnd.Intn(len(ts))]
				vx, vz := airDir(uint16(rnd.Intn(65536)))
				off := c.r + span(2)
				x, z = c.x+vx*off/8192+span(1), c.z+vz*off/8192+span(1)
			}
			if got, want := airPointExposureIndexed(x, z, ts, &idx), airPointExposureScan(x, z, ts); got != want {
				t.Fatalf("picture %d: exposure at (%d,%d): indexed %d, scan %d", pic, x, z, got, want)
			}
		}
	}
}

// The whole-picture scans the indexed reads replaced, as they stood.

func airSegmentExposureScan(ax, az, bx, bz, v int64, threats []airThreat) int64 {
	dx, dz := bx-ax, bz-az
	l := isqrt64(dx*dx + dz*dz)
	if l == 0 {
		return 0
	}
	x0, x1, z0, z1 := airLegReach(ax, az, bx, bz, l)
	var sum int64
	for i := range threats {
		t := &threats[i]
		if t.r >= 0 && (t.x+t.r <= x0 || t.x-t.r >= x1 || t.z+t.r <= z0 || t.z-t.r >= z1) {
			continue // out of the leg's reach: the terms below would add nothing
		}
		cx, cz := t.x-ax, t.z-az
		r2 := t.r * t.r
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

func airPointExposureScan(x, z int64, threats []airThreat) int64 {
	var sum int64
	for i := range threats {
		t := &threats[i]
		dx, dz := t.x-x, t.z-z
		d2 := dx*dx + dz*dz
		// The root is a whole-number floor, so for a radius above zero it
		// reaches the radius exactly when the square does; the bound keeps the
		// radius's square inside int64.
		if t.r > 0 && t.r <= 1<<31 && d2 >= t.r*t.r {
			continue
		}
		d := isqrt64(d2)
		if d >= t.r {
			continue
		}
		sum += t.w * (64 + (t.r-d)*64/t.r)
	}
	return sum
}

func airTransitScan(ax, az, bx, bz int64, threats []airThreat) (extra, expo int64) {
	dx, dz := bx-ax, bz-az
	l := isqrt64(dx*dx + dz*dz)
	if l == 0 {
		return 0, 0
	}
	x0, x1, z0, z1 := airLegReach(ax, az, bx, bz, l)
	for i := range threats {
		t := &threats[i]
		if t.r >= 0 && (t.x+t.r <= x0 || t.x-t.r >= x1 || t.z+t.r <= z0 || t.z-t.r >= z1) {
			continue // out of the leg's reach: the terms below would add nothing
		}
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
