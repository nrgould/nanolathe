package visibility

import (
	"math/rand"
	"testing"

	"github.com/nanolathe-gg/nanolathe/internal/sim/numeric"
	"github.com/nanolathe-gg/nanolathe/internal/world"
)

// referenceVisible is the unit predicate as it stood before UnitQuery and
// gridSampler: the bound rule's Visible, the strict predicate through a
// sampling closure over Service.sample, and the community off-map substitute
// falling back to that strict form.
func referenceVisible(s *Service, viewer PlayerID, t Target) bool {
	if s == nil {
		return false
	}
	strict := func(t Target) bool {
		return t.IsVisible(viewer, s.seaLevelWorld(), func(x, y, z numeric.Fixed) bool {
			return s.sample(viewer, x, y, z)
		})
	}
	community := func(t Target) bool {
		if !validPlayer(viewer) || !validPlayer(t.Owner) {
			return false
		}
		if viewer == t.Owner {
			return true
		}
		if t.Hidden {
			return false
		}
		if t.Flying && t.UnitID != 0 && s.Community.OffMapReader() != nil {
			t.OffMap = s.Community.OffMapReader()(t.UnitID)
		}
		if !t.Flying || (!t.OffMap && !s.originProjectionOutside(t)) || !s.footprintWithinCommunityMargin(t) {
			return strict(t)
		}
		return s.sampleClampedOrigin(viewer, t.OriginX, t.OriginY, t.OriginZ)
	}
	switch s.rules().(type) {
	case StrictRules, *StrictRules:
		return strict(t)
	case CommunityRules, *CommunityRules, ModernRules, *ModernRules:
		if s.Community.OffMapAircraftMarginTiles <= 0 {
			return strict(t)
		}
		return community(t)
	}
	return s.rules().Visible(s, viewer, t)
}

// customVisibilityRules stands for a rule this package does not define; a
// query must keep asking it.
type customVisibilityRules struct{ StrictRules }

func (customVisibilityRules) Visible(_ *Service, viewer PlayerID, t Target) bool {
	return (uint32(viewer)+uint32(t.UnitID))%3 == 0
}

func randomQueryService(rng *rand.Rand) *Service {
	cells := int32(8 + 2*rng.Intn(24))
	terrain := &world.Terrain{CellW: cells, CellH: cells + 2*int32(rng.Intn(4)), SeaLevel: uint8(rng.Intn(40))}
	modes := []Mode{0, ModeHistoryEnabled, ModeCurrentEnabled, ModeHistoryEnabled | ModeCurrentEnabled}
	s := New(terrain, modes[rng.Intn(len(modes))])
	for i := range s.wordMask {
		s.wordMask[i] = uint16(rng.Intn(1 << 10))
	}
	for p := range s.byteGrids {
		if rng.Intn(8) == 0 {
			s.byteGrids[p] = nil
			continue
		}
		for i := range s.byteGrids[p] {
			if rng.Intn(3) == 0 {
				s.byteGrids[p][i] = uint8(1 + rng.Intn(3))
			} else {
				s.byteGrids[p][i] = 0
			}
		}
	}
	s.local = PlayerID(rng.Intn(10))
	if rng.Intn(2) == 0 {
		s.ownerPerspectives = true
		if rng.Intn(2) == 0 {
			s.SetPerspectiveHost(PlayerID(rng.Intn(10)), PlayerID(rng.Intn(10)))
		}
	}
	rules := []Rules{nil, StrictRules{}, &StrictRules{}, CommunityRules{}, &CommunityRules{}, ModernRules{}, &ModernRules{}, customVisibilityRules{}}
	s.Rules = rules[rng.Intn(len(rules))]
	if rng.Intn(3) != 0 {
		s.Community.OffMapAircraftMarginTiles = rng.Intn(4)
	}
	if rng.Intn(2) == 0 {
		s.Community.offMap = func(id uint16) bool { return id%2 == 0 }
	}
	return s
}

func randomQueryTarget(rng *rand.Rand, s *Service) Target {
	span := int64(s.W) * 32 << 16
	coord := func() numeric.Fixed { return numeric.Fixed(rng.Int63n(span+span/2) - span/4) }
	t := Target{
		UnitID:  uint16(rng.Intn(64)),
		Owner:   PlayerID(rng.Intn(12)),
		Flying:  rng.Intn(3) == 0,
		Hidden:  rng.Intn(5) == 0,
		Status:  uint32(rng.Intn(4)) << 8, // includes and omits 0x200
		OriginX: coord(), OriginY: numeric.Fixed(rng.Int63n(200<<16) - 20<<16), OriginZ: coord(),
		FootprintX: int32(rng.Intn(int(s.W*2+8))) - 4, FootprintZ: int32(rng.Intn(int(s.H*2+8))) - 4,
		FootprintSizeX: int32(1 + rng.Intn(4)), FootprintSizeZ: int32(1 + rng.Intn(4)),
	}
	t.X, t.Y, t.Z = t.OriginX, t.OriginY, t.OriginZ
	min := [3]int32{-int32(rng.Intn(64 << 16)), 0, -int32(rng.Intn(64 << 16))}
	max := [3]int32{int32(rng.Intn(64 << 16)), int32(rng.Intn(48 << 16)), int32(rng.Intn(64 << 16))}
	return TargetFromBounds(t, min, max)
}

// TestUnitQueryMatchesReferencePredicate locks both the prepared query and
// the closure-free IsVisible to the predicate they replaced, over random
// grids, modes, local players, perspective hosts, rule bindings, viewers,
// owners, cloak and status bits, heights and hull spans.
func TestUnitQueryMatchesReferencePredicate(t *testing.T) {
	rng := rand.New(rand.NewSource(0x5eed))
	visible, hidden := 0, 0
	for round := 0; round < 400; round++ {
		s := randomQueryService(rng)
		targets := make([]Target, 64)
		for i := range targets {
			targets[i] = randomQueryTarget(rng, s)
		}
		for v := PlayerID(0); v < 12; v++ {
			q := s.UnitQueryFor(v)
			for i := range targets {
				want := referenceVisible(s, v, targets[i])
				if got := q.Visible(&targets[i]); got != want {
					t.Fatalf("round %d viewer %d target %+v rules %T: query %v, reference %v", round, v, targets[i], s.Rules, got, want)
				}
				if got := s.IsVisible(v, targets[i]); got != want {
					t.Fatalf("round %d viewer %d target %+v rules %T: IsVisible %v, reference %v", round, v, targets[i], s.Rules, got, want)
				}
				if want {
					visible++
				} else {
					hidden++
				}
			}
		}
	}
	if visible < 1000 || hidden < 1000 {
		t.Fatalf("fixture did not exercise both answers: %d visible, %d not", visible, hidden)
	}
	var nilService *Service
	q := nilService.UnitQueryFor(0)
	tgt := Target{Owner: 0}
	if q.Visible(&tgt) {
		t.Fatal("a nil service's query admitted a target")
	}
}
