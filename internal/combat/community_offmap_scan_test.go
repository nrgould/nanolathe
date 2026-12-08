package combat

import (
	"math/rand"
	"testing"

	"github.com/nanolathe-gg/nanolathe/internal/community"
	"github.com/nanolathe-gg/nanolathe/internal/content"
	"github.com/nanolathe-gg/nanolathe/internal/pool"
	"github.com/nanolathe-gg/nanolathe/internal/sim/numeric"
	"github.com/nanolathe-gg/nanolathe/internal/units"
	"github.com/nanolathe-gg/nanolathe/internal/world"
)

// referenceOnMapOffMapVictim is the over-the-map second chance's scan as it
// stood before the victim-only walk: the shared visitor, which also computes
// whether any reachable aircraft exists, with its tests in their original
// order. Kept here, frozen, as the oracle for communityScanOffMapVictim.
func referenceOnMapOffMapVictim(s *Service, p *Projectile, w *units.World, terrain *world.Terrain, margin int32) pool.Handle {
	if s == nil || p == nil || w == nil || terrain == nil || s.VisitOffMapFiledHook() == nil {
		return 0
	}
	if margin <= 0 {
		return 0
	}
	var victim pool.Handle
	any := false
	projectileX, projectileZ := world.WorldToCell(p.Pos.X), world.WorldToCell(p.Pos.Z)
	projectileY := int32(p.Pos.Y.Raw())
	scanned := 0
	s.VisitOffMapFiledHook()(func(h pool.Handle, _ uint64) bool {
		if scanned >= communityOffMapWalkLimit {
			return false
		}
		scanned++
		u := w.Unit(h)
		if u == nil || u.Def == nil || !u.Alive || u.Dying || u.Move.ModeMirror != 2 || u.Owner == p.ShooterSide || !communityUnitWithinMargin(u, terrain, margin) {
			return true
		}
		any = true
		x0, z0 := int32(u.CachedOccupancyX), int32(u.CachedOccupancyZ)
		fx, fz := int32(u.FootprintSizeX), int32(u.FootprintSizeZ)
		if projectileX < x0 || projectileX >= x0+fx || projectileZ < z0 || projectileZ >= z0+fz {
			return true
		}
		boundsMin, boundsMax := u.Def.BoundingExtents()
		lo := int32(u.Y.Raw()) + boundsMin[1]
		hi := int32(u.Y.Raw()) + boundsMax[1]
		if projectileY < lo || projectileY > hi {
			return true
		}
		victim = h
		return false
	})
	_ = any
	return victim
}

// TestCommunityOffMapVictimScanMatchesReference locks the victim-only walk to
// the original shared visitor over randomized records, visit sequences
// (repeats, stale and null handles, walks past the limit), projectile points
// and margins [CP-ENV-1].
func TestCommunityOffMapVictimScanMatchesReference(t *testing.T) {
	rng := rand.New(rand.NewSource(7))
	w := newCombatFixtureWorld(32, nil)
	terrain := &world.Terrain{CellW: 8, CellH: 8, Plot: make([]world.PlotCell, 64)}
	defs := []*content.UnitDef{
		{UnitName: "a", MaxDamage: 100, Limit: -1, FootprintX: 1, FootprintZ: 1, ModelTopFixed: int32(numeric.FixedFromInt(16))},
		{UnitName: "b", MaxDamage: 100, Limit: -1, FootprintX: 3, FootprintZ: 2, ModelTopFixed: int32(numeric.FixedFromInt(4))},
		{UnitName: "c", MaxDamage: 100, Limit: -1, FootprintX: 2, FootprintZ: 2, ModelTopFixed: -5},
	}
	var handles []pool.Handle
	for i := 0; i < 48; i++ {
		u := splashUnit(t, w, defs[i%len(defs)], uint8(i%4), int64(rng.Intn(200)-60), 0, int64(rng.Intn(200)-60))
		handles = append(handles, u.Handle)
	}
	randomize := func() {
		for _, h := range handles {
			u := w.RawUnitRecord(h)
			if u == nil {
				continue
			}
			u.Alive = rng.Intn(12) != 0
			u.Dying = rng.Intn(10) == 0
			u.Owner = uint8(rng.Intn(4))
			u.Move.ModeMirror = uint8(rng.Intn(4))
			if rng.Intn(3) != 0 {
				u.Move.ModeMirror = 2
			}
			u.CachedOccupancyX = int16(rng.Intn(18) - 5)
			u.CachedOccupancyZ = int16(rng.Intn(18) - 5)
			u.FootprintSizeX = int16(rng.Intn(6) - 1)
			u.FootprintSizeZ = int16(rng.Intn(6) - 1)
			u.Y = numeric.FixedFromInt(int64(rng.Intn(24) - 6))
			u.Def = defs[rng.Intn(len(defs))]
			if rng.Intn(25) == 0 {
				u.Def = nil
			}
		}
	}
	s := NewServiceWithProjectileCapacity(300)
	s.Rules = CommunityRules{}
	s.Community = community.Features{OffMapAircraftMarginTiles: 1}
	var sequence []pool.Handle
	s.SetVisitOffMapFiled(func(yield func(pool.Handle, uint64) bool) {
		for i, h := range sequence {
			if !yield(h, uint64(i)) {
				return
			}
		}
	})
	hits := 0
	for trial := 0; trial < 40000; trial++ {
		if trial%50 == 0 {
			randomize()
		}
		n := rng.Intn(64)
		if rng.Intn(20) == 0 {
			n = communityOffMapWalkLimit - 8 + rng.Intn(16)
		}
		sequence = sequence[:0]
		for i := 0; i < n; i++ {
			switch rng.Intn(30) {
			case 0:
				sequence = append(sequence, 0)
			case 1:
				sequence = append(sequence, pool.Handle(len(handles)+5))
			default:
				sequence = append(sequence, handles[rng.Intn(len(handles))])
			}
		}
		if n > 64 {
			// Put a qualifying record, if any, only beyond the walk limit.
			for i := 0; i < communityOffMapWalkLimit-1 && i < len(sequence); i++ {
				sequence[i] = 0
			}
		}
		p := &Projectile{
			Pos: Vec3{
				X: numeric.Fixed(int64(rng.Intn(16*16)-4*16) << 16),
				Y: numeric.Fixed(int64(rng.Intn(30*65536) - 5*65536)),
				Z: numeric.Fixed(int64(rng.Intn(16*16)-4*16) << 16),
			},
			ShooterSide: uint8(rng.Intn(4)),
		}
		margin := int32(rng.Intn(6))
		if rng.Intn(8) == 0 {
			margin = -1
		}
		want := referenceOnMapOffMapVictim(s, p, w, terrain, margin)
		got := s.communityScanOffMapVictim(p, w, terrain, margin)
		if got != want {
			t.Fatalf("trial %d: victim %d, reference %d (margin %d, side %d, pos %v, walk %d)", trial, got, want, margin, p.ShooterSide, p.Pos, n)
		}
		if _, shared := s.communityScanOffMapAircraft(p, w, terrain, margin); shared != want {
			t.Fatalf("trial %d: shared scan victim %d, reference %d", trial, shared, want)
		}
		if want != 0 {
			hits++
		}
	}
	if hits < 200 {
		t.Fatalf("only %d trials found a victim; the fixture does not exercise the accepting path", hits)
	}
}
