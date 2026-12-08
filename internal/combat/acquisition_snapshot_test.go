package combat

import (
	"math/rand/v2"
	"reflect"
	"slices"
	"testing"

	"github.com/nanolathe-gg/nanolathe/internal/content"
	"github.com/nanolathe-gg/nanolathe/internal/model"
	"github.com/nanolathe-gg/nanolathe/internal/pool"
	"github.com/nanolathe-gg/nanolathe/internal/sim/numeric"
	"github.com/nanolathe-gg/nanolathe/internal/units"
)

// shortcutWorld fills a world with units of four owners at random positions,
// frees some, latches some as dying, and files a random subsequence of every
// handle ever allocated (freed ones included, as a stale registry holds them)
// as each owner's primary list.
func shortcutWorld(t *testing.T, r *rand.Rand) (*units.World, *Service, []pool.Handle) {
	t.Helper()
	w := newCombatFixtureWorld(60, nil)
	ground := &content.UnitDef{UnitName: "ground", MaxDamage: 100, Limit: -1, FootprintX: 1, FootprintZ: 1}
	air := &content.UnitDef{UnitName: "air", MaxDamage: 100, Limit: -1, FootprintX: 1, FootprintZ: 1, CanFly: true}
	var all []pool.Handle
	for i := 0; i < 160; i++ {
		def := ground
		if r.IntN(3) == 0 {
			def = air
		}
		// Whole units plus a raw fraction, so the range test's truncation of
		// the squared deltas is exercised.
		x := numeric.FixedFromInt(int64(r.IntN(4000)-2000)) + numeric.Fixed(r.IntN(1<<16))
		z := numeric.FixedFromInt(int64(r.IntN(4000)-2000)) + numeric.Fixed(r.IntN(1<<16))
		h, err := w.Create(def, uint8(r.IntN(4)), x, 0, z)
		if err != nil {
			continue
		}
		all = append(all, h)
	}
	for _, h := range all {
		switch r.IntN(10) {
		case 0:
			w.FreeImmediate(h)
		case 1:
			if u := w.Unit(h); u != nil {
				u.Dying = true
			}
		}
	}
	s := &Service{}
	for owner := 0; owner < 4; owner++ {
		var list []pool.Handle
		for _, h := range all {
			if r.IntN(4) != 0 {
				list = append(list, h)
			}
		}
		s.targets.primary[owner] = list
	}
	return w, s, all
}

func shortcutRange(r *rand.Rand) int32 {
	switch r.IntN(6) {
	case 0:
		return -1
	case 1:
		return 0
	default:
		return int32(r.IntN(2500))
	}
}

// TestScanSnapshotMatchesUncachedFilter locks the autonomous scan's filed
// copy of the primary list to the uncached per-attempt filter: for many
// shooters and radii within one call, the same candidates in the same order
// [06 §3.1][06 §3.2].
func TestScanSnapshotMatchesUncachedFilter(t *testing.T) {
	accepted := 0
	for seed := uint64(1); seed <= 20; seed++ {
		r := rand.New(rand.NewPCG(seed, 99))
		w, s, all := shortcutWorld(t, r)
		for call := 0; call < 4; call++ {
			s.scanSnap.begin()
			for k := 0; k < 40; k++ {
				u := w.Unit(all[r.IntN(len(all))])
				if u == nil {
					continue
				}
				rangeLimit := shortcutRange(r)
				want := slices.Clone(s.materializeCandidatesInRange(u, w, s.targets.primaryList(u.Owner), 0, nil, nil, nil, rangeLimit, nil))
				got, _ := s.primaryCandidates(u, w, 0, nil, nil, nil, rangeLimit)
				accepted += len(got)
				if !reflect.DeepEqual(got, want) {
					t.Fatalf("seed %d: snapshot filter for shooter %d range %d = %d candidates, uncached %d", seed, u.Handle, rangeLimit, len(got), len(want))
				}
			}
			s.scanSnap.end()
			// Between calls the world moves on; the next call files afresh.
			for _, h := range all {
				if u := w.Unit(h); u != nil && r.IntN(3) == 0 {
					u.X += numeric.FixedFromInt(int64(r.IntN(400) - 200))
				}
			}
		}
	}
	if accepted < 1000 {
		t.Fatalf("fixture accepted only %d candidates; the comparison is too thin", accepted)
	}
}

// TestAirNearFilesAirThreatReachEntries locks the acquisition pass's filed
// entries to airThreatReach's own entry clauses over the whole primary list:
// every handle that could pass them, in list order, and nothing that could
// not. The candidates themselves are unchanged by the filing.
func TestAirNearFilesAirThreatReachEntries(t *testing.T) {
	filedTotal := 0
	for seed := uint64(1); seed <= 20; seed++ {
		r := rand.New(rand.NewPCG(seed, 7))
		w, s, all := shortcutWorld(t, r)
		for k := 0; k < 60; k++ {
			u := w.Unit(all[r.IntN(len(all))])
			if u == nil {
				continue
			}
			rangeLimit := shortcutRange(r)
			list := s.targets.primaryList(u.Owner)
			want := slices.Clone(s.materializeCandidatesInRange(u, w, list, 0, nil, nil, nil, rangeLimit, nil))
			got, filed := s.primaryCandidates(u, w, 0, nil, nil, nil, rangeLimit)
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("seed %d: filing changed the candidates", seed)
			}
			if filed != u.Def.CanFly {
				t.Fatalf("seed %d: filed=%v for CanFly=%v", seed, filed, u.Def.CanFly)
			}
			if !filed {
				continue
			}
			var wantNear []pool.Handle
			for _, h := range list {
				tu := w.Unit(h)
				if tu == nil || tu == u || !tu.Alive || tu.Dying ||
					WithinRange(u.X, u.Z, tu.X, tu.Z, rangeLimit) || !WithinRange(u.X, u.Z, tu.X, tu.Z, modernAirReach) {
					continue
				}
				wantNear = append(wantNear, h)
			}
			filedTotal += len(wantNear)
			if !slices.Equal(s.airNearScratch, wantNear) {
				t.Fatalf("seed %d: filed %v, want %v", seed, s.airNearScratch, wantNear)
			}
		}
	}
	if filedTotal < 200 {
		t.Fatalf("fixture filed only %d entries; the comparison is too thin", filedTotal)
	}
}

// TestUnitBoxCentreFrontMatchesDefinition locks the per-handle front of the
// box-centre memo to UnitTargetPoint while handle slots are reused by targets
// of other models and scripts answer other pieces [06 R-WPN-04 §1].
func TestUnitBoxCentreFrontMatchesDefinition(t *testing.T) {
	r := rand.New(rand.NewPCG(3, 3))
	randomPiece := func(name string, parent int) model.Piece {
		p := model.Piece{Name: name, Parent: parent}
		for v := 0; v < 1+r.IntN(4); v++ {
			p.Vertices = append(p.Vertices, [3]numeric.Fixed{
				numeric.Fixed(r.Int64N(40<<16) - 20<<16), numeric.Fixed(r.Int64N(40<<16) - 20<<16), numeric.Fixed(r.Int64N(40<<16) - 20<<16),
			})
		}
		return p
	}
	var shared []*model.Model
	for m := 0; m < 5; m++ {
		shared = append(shared, &model.Model{Root: 0, Pieces: []model.Piece{randomPiece("base", -1), randomPiece("a", 0), randomPiece("b", 0)}})
	}
	target := func() *units.Unit {
		m := shared[r.IntN(len(shared))]
		// Piece 3 is outside the map: the unit-position answer.
		u := sweetSpotFixture(int32(r.IntN(4)), m.Pieces)
		if r.IntN(3) != 0 {
			// Most targets share one loaded model object, as content does.
			u.ScriptState.Binding.Model = m
		}
		return u
	}
	s := &Service{}
	slots := make([]*units.Unit, 12)
	for step := 0; step < 2000; step++ {
		h := 1 + r.IntN(len(slots)-1)
		if slots[h] == nil || r.IntN(5) == 0 {
			slots[h] = target()
			slots[h].Handle = pool.Handle(h)
		}
		u := slots[h]
		u.X = numeric.FixedFromInt(int64(r.IntN(200)))
		if got, want := s.unitTargetPoint(u), UnitTargetPoint(u); got != want {
			t.Fatalf("step %d slot %d: memo point %v, definition %v", step, h, got, want)
		}
	}
}
