package combat

import (
	"math/rand"
	"slices"
	"testing"

	"github.com/nanolathe-gg/nanolathe/internal/content"
	"github.com/nanolathe-gg/nanolathe/internal/economy"
	"github.com/nanolathe-gg/nanolathe/internal/pool"
	"github.com/nanolathe-gg/nanolathe/internal/sim/numeric"
	"github.com/nanolathe-gg/nanolathe/internal/units"
	"github.com/nanolathe-gg/nanolathe/internal/visibility"
	"github.com/nanolathe-gg/nanolathe/internal/world"
)

// referenceRegistryLists is the rebuild's classification as it stood before
// the walk prepared one visibility query per owner: every hostile candidate
// asks directlyVisibleAtRebuild, which reads the perspective status and calls
// the service predicate, and the secondary test reads the status again.
func referenceRegistryLists(owner uint8, w *units.World, vis *visibility.Service, econ *economy.Service) (gate bool, pri, sec []pool.Handle) {
	for _, u := range w.AppendLive(nil) {
		if u == nil || !u.Alive || u.Dying {
			continue
		}
		if u.Owner == owner {
			if unitOpensTargetingUpgradeGate(u, owner) {
				gate = true
			}
			continue
		}
		if registryOwnerDeclaresAllianceWithCandidate(owner, u.Owner, econ) {
			continue
		}
		if u.Flags&units.ImmunityStatus == 0 && directlyVisibleAtRebuild(owner, u, vis) {
			pri = append(pri, u.Handle)
		}
		if perspectiveStatus(vis, owner, u)&visibility.SeenBit != 0 {
			sec = append(sec, u.Handle)
		}
	}
	return gate, pri, sec
}

// TestRegistryRebuildMatchesPerCandidatePredicate locks the rebuild's
// prepared query to the per-candidate predicate over random worlds: owners,
// alliances, cloak, immunity, seen and underwater status bits, flying and
// ground units on and off the map, heights about sea level, hull sizes,
// coverage grids, both grid modes, owner perspectives and every visibility
// rule binding, the Community off-map substitute included.
func TestRegistryRebuildMatchesPerCandidatePredicate(t *testing.T) {
	rng := rand.New(rand.NewSource(0x7e9))
	rules := []visibility.Rules{nil, visibility.StrictRules{}, visibility.CommunityRules{}, visibility.ModernRules{}, &visibility.ModernRules{}}
	modes := []visibility.Mode{visibility.ModeHistoryEnabled, visibility.ModeHistoryEnabled | visibility.ModeCurrentEnabled, visibility.ModeCurrentEnabled}
	filed := 0
	for round := 0; round < 60; round++ {
		cells := int32(16 + 2*rng.Intn(40))
		terrain := &world.Terrain{CellW: cells, CellH: cells, SeaLevel: uint8(rng.Intn(30))}
		vis := visibility.New(terrain, modes[rng.Intn(len(modes))])
		vis.SetLocal(visibility.PlayerID(rng.Intn(6)))
		vis.Rules = rules[rng.Intn(len(rules))]
		if rng.Intn(2) == 0 {
			vis.Community.OffMapAircraftMarginTiles = 1 + rng.Intn(3)
			vis.Community.SetOffMap(func(id uint16) bool { return id%3 == 0 })
		}
		if rng.Intn(3) == 0 {
			vis.EnableOwnerPerspectives()
		}
		for i := range vis.WordMask() {
			vis.WordMask()[i] = uint16(rng.Intn(1 << 6))
		}
		for p := visibility.PlayerID(0); p < 10; p++ {
			grid := vis.ByteGrid(p)
			for i := range grid {
				grid[i] = uint8(rng.Intn(4) / 3)
			}
		}

		econ := &economy.Service{}
		for i := 0; i < 10; i++ {
			for j := 0; j < 10; j++ {
				econ.Players[i].Allies[j] = i == j || rng.Intn(6) == 0
			}
		}

		w := newCombatFixtureWorld(400, nil)
		defs := make([]*content.UnitDef, 6)
		for i := range defs {
			defs[i] = &content.UnitDef{
				UnitName: "u", MaxDamage: 100, Limit: -1,
				FootprintX: int32(rng.Intn(5)), FootprintZ: int32(rng.Intn(5)),
				ModelTopFixed:      int32(rng.Intn(40<<16)) - 4<<16,
				IsTargetingUpgrade: i == 0,
			}
		}
		span := int(cells) * 16
		for i := 0; i < 150; i++ {
			x := numeric.FixedFromInt(int64(rng.Intn(span+80) - 40))
			z := numeric.FixedFromInt(int64(rng.Intn(span+80) - 40))
			y := numeric.FixedFromInt(int64(rng.Intn(80) - 10))
			h, err := w.Create(defs[rng.Intn(len(defs))], uint8(rng.Intn(6)), x, y, z)
			if err != nil {
				continue
			}
			u := w.Unit(h)
			u.Hidden = rng.Intn(6) == 0
			u.Dying = rng.Intn(20) == 0
			u.Activated = rng.Intn(2) == 0
			u.Flags = uint32(rng.Intn(1<<16)) & (units.ImmunityStatus | visibility.SeenBit | 0x200 | visibility.SonarBit | 0x1)
			if rng.Intn(4) == 0 {
				u.Move.ModeMirror = 2
			}
			u.CachedOccupancyX = int16(rng.Intn(int(cells)+8) - 4)
			u.CachedOccupancyZ = int16(rng.Intn(int(cells)+8) - 4)
			u.FootprintSizeX = int16(1 + rng.Intn(3))
			u.FootprintSizeZ = int16(1 + rng.Intn(3))
		}

		s := &Service{}
		for owner := uint8(0); owner < 6; owner++ {
			s.rebuildTargetRegistry(targetRegistryPeriod, owner, w, vis, terrain, econ)
			gate, pri, sec := referenceRegistryLists(owner, w, vis, econ)
			if s.targets.gate[owner] != gate || !slices.Equal(s.targets.primary[owner], pri) || !slices.Equal(s.targets.secondary[owner], sec) {
				t.Fatalf("round %d owner %d rules %T: rebuilt gate %v primary %v secondary %v, want %v %v %v",
					round, owner, vis.Rules, s.targets.gate[owner], s.targets.primary[owner], s.targets.secondary[owner], gate, pri, sec)
			}
			filed += len(pri)
		}
	}
	if filed < 500 {
		t.Fatalf("fixture filed only %d primary entries; it no longer exercises the predicate", filed)
	}
}
