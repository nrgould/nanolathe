package ai

import (
	"math/rand"
	"reflect"
	"testing"

	"github.com/nanolathe-gg/nanolathe/internal/content"
	"github.com/nanolathe-gg/nanolathe/internal/economy"
	"github.com/nanolathe-gg/nanolathe/internal/pool"
	"github.com/nanolathe-gg/nanolathe/internal/sim/numeric"
	"github.com/nanolathe-gg/nanolathe/internal/units"
)

// referenceRefreshCountsAndCenter is the per-unit census and weighted centre
// as the refresh computed them before the per-definition tally, kept here as
// the oracle the tally must reproduce exactly [08 R-P0-05 §10].
func referenceRefreshCountsAndCenter(s *Strategic, player uint8, w *units.World) {
	if s.Counts == nil {
		s.Counts = make(map[string]int32)
	}
	for k := range s.Counts {
		s.Counts[k] = 0
	}
	for k := range s.ClassVectors {
		if _, ok := s.Counts[k]; !ok {
			s.Counts[k] = 0
		}
	}
	s.BuildCapable = 0
	s.liveUnitCount = 0
	if w != nil {
		s.liveUnitCount = uint16(w.LiveCountForPlayer(int(player)))
	}
	var weight, accX, accY, accZ float32
	if w != nil {
		for _, u := range w.AppendLive(nil) {
			if u == nil || !u.Alive || u.Dying {
				continue
			}
			if u.Owner != player {
				continue
			}
			if u.Remaining != 0 {
				continue
			}
			if u.Def == nil {
				continue
			}
			ck := u.Def.CanonicalKey
			if ck == "" {
				ck = canonicalKey(u.Def.UnitName)
			} else {
				ck = canonicalKey(ck)
			}
			if ck == "" {
				continue
			}
			if _, ok := s.Counts[ck]; !ok {
				s.Counts[ck] = 0
			}
			if _, ok := s.ClassVectors[ck]; !ok {
				if s.ClassVectors == nil {
					s.ClassVectors = make(map[string]ClassVector)
				}
				s.ClassVectors[ck] = ClassVector{}
			}
			if _, ok := s.InitVectors[ck]; !ok {
				if s.InitVectors == nil {
					s.InitVectors = make(map[string]int8)
				}
				s.InitVectors[ck] = 0
			}
			if _, ok := s.SingleVectors[ck]; !ok {
				if s.SingleVectors == nil {
					s.SingleVectors = make(map[string]int8)
				}
				s.SingleVectors[ck] = 0
			}
			s.Counts[ck]++
			if s.hasBuildOptions(ck) {
				s.BuildCapable++
			}
			cw := float32(s.InitVectors[ck])
			weight += cw
			accX += float32(u.X) * cw * invFixedOne
			accY += float32(u.Y) * cw * invFixedOne
			accZ += float32(u.Z) * cw * invFixedOne
		}
	}
	if weight != 0 {
		accX /= weight
		accY /= weight
		accZ /= weight
	}
	s.CenterX = centreWord(accX)
	s.CenterY = centreWord(accY)
	s.CenterZ = centreWord(accZ)
}

func cloneStrategicMaps(s *Strategic) *Strategic {
	c := &Strategic{Catalog: s.Catalog, BuildCapable: s.BuildCapable}
	if s.Counts != nil {
		c.Counts = make(map[string]int32, len(s.Counts))
		for k, v := range s.Counts {
			c.Counts[k] = v
		}
	}
	if s.ClassVectors != nil {
		c.ClassVectors = make(map[string]ClassVector, len(s.ClassVectors))
		for k, v := range s.ClassVectors {
			c.ClassVectors[k] = v
		}
	}
	if s.InitVectors != nil {
		c.InitVectors = make(map[string]int8, len(s.InitVectors))
		for k, v := range s.InitVectors {
			c.InitVectors[k] = v
		}
	}
	if s.SingleVectors != nil {
		c.SingleVectors = make(map[string]int8, len(s.SingleVectors))
		for k, v := range s.SingleVectors {
			c.SingleVectors[k] = v
		}
	}
	return c
}

// tallyFixtureDefs builds definitions that exercise every branch of the
// tally: catalog identities, a zero identity, two definitions sharing one
// identity, two identities folding to one key, a key that folds to nothing,
// a key reached only through UnitName, builders and buildings.
func tallyFixtureDefs(rnd *rand.Rand) ([]*content.UnitDef, *content.Catalog) {
	names := []string{"armcom", "ARMCK", "armck", "corlab", "armsolar", "corak", "armmex", "corgator"}
	cat := &content.Catalog{Units: map[string]*content.UnitDef{}}
	var defs []*content.UnitDef
	for i, n := range names {
		d := &content.UnitDef{DefinitionHeader: content.DefinitionHeader{CanonicalKey: n}, UnitName: n,
			UnitDefID: uint32(i + 1), Builder: rnd.Intn(2) == 0, BMCode: uint8(rnd.Intn(2))}
		defs = append(defs, d)
		if _, ok := cat.Units[canonicalKey(n)]; !ok {
			cat.Units[canonicalKey(n)] = d
		}
	}
	defs = append(defs,
		&content.UnitDef{DefinitionHeader: content.DefinitionHeader{CanonicalKey: "zeroid"}, UnitName: "zeroid", Builder: true},
		&content.UnitDef{DefinitionHeader: content.DefinitionHeader{CanonicalKey: "shareid"}, UnitName: "shareid", UnitDefID: 3},
		&content.UnitDef{UnitName: "NameOnly", UnitDefID: 20, BMCode: 0},
		&content.UnitDef{DefinitionHeader: content.DefinitionHeader{CanonicalKey: " \t"}, UnitDefID: 21},
		&content.UnitDef{UnitDefID: 22},
		&content.UnitDef{DefinitionHeader: content.DefinitionHeader{CanonicalKey: "huge"}, UnitName: "huge", UnitDefID: countsDefLimit + 5},
	)
	cat.Units["zeroid"] = defs[len(defs)-6]
	cat.Units["nameonly"] = defs[len(defs)-4]
	return defs, cat
}

// The per-definition tally must leave the census maps, the build-capable
// count and the centre words exactly as the per-unit walk did, refresh after
// refresh, over randomized worlds.
func TestRefreshTallyMatchesPerUnitWalk(t *testing.T) {
	for seed := int64(1); seed <= 40; seed++ {
		rnd := rand.New(rand.NewSource(seed))
		defs, cat := tallyFixtureDefs(rnd)
		w := newAIFixtureWorld(64, cat)
		var handles []pool.Handle
		spawn := func() {
			d := defs[rnd.Intn(len(defs))]
			h, err := w.Create(d, uint8(rnd.Intn(4)),
				numeric.Fixed(rnd.Int31n(4000<<16)), numeric.Fixed(rnd.Int31n(200<<16)), numeric.Fixed(rnd.Int31n(4000<<16)))
			if err == nil {
				handles = append(handles, h)
			}
		}
		for i := 0; i < 60+rnd.Intn(120); i++ {
			spawn()
		}
		player := uint8(rnd.Intn(3))
		s := &Strategic{Catalog: cat}
		// Initialize only part of the catalog so the walk's lazy entries run.
		var some []string
		for k := range cat.Units {
			if rnd.Intn(2) == 0 {
				some = append(some, k)
			}
		}
		s.Init(some)
		for k := range s.InitVectors {
			s.InitVectors[k] = int8(rnd.Intn(61))
		}
		ref := cloneStrategicMaps(s)
		for round := 0; round < 6; round++ {
			for _, h := range handles {
				u := w.Unit(h)
				if u == nil {
					continue
				}
				switch rnd.Intn(10) {
				case 0:
					u.Remaining = 0.5
				case 1:
					u.Remaining = 0
				case 2:
					u.Dying = !u.Dying
				case 3:
					u.Owner = uint8(rnd.Intn(4)) // in-place capture keeps the slot
				case 4:
					u.X = numeric.Fixed(rnd.Int31n(4000 << 16))
				}
			}
			for i := rnd.Intn(10); i > 0; i-- {
				spawn()
			}
			s.refreshCountsAndCenter(player, w)
			referenceRefreshCountsAndCenter(ref, player, w)
			if !reflect.DeepEqual(s.Counts, ref.Counts) || !reflect.DeepEqual(s.ClassVectors, ref.ClassVectors) ||
				!reflect.DeepEqual(s.InitVectors, ref.InitVectors) || !reflect.DeepEqual(s.SingleVectors, ref.SingleVectors) {
				t.Fatalf("seed %d round %d: census maps differ\n got %v\nwant %v", seed, round, s.Counts, ref.Counts)
			}
			if s.BuildCapable != ref.BuildCapable || s.liveUnitCount != ref.liveUnitCount {
				t.Fatalf("seed %d round %d: build-capable %d/%d live %d/%d", seed, round, s.BuildCapable, ref.BuildCapable, s.liveUnitCount, ref.liveUnitCount)
			}
			if s.CenterX != ref.CenterX || s.CenterY != ref.CenterY || s.CenterZ != ref.CenterZ {
				t.Fatalf("seed %d round %d: centre (%d,%d,%d) want (%d,%d,%d)", seed, round, s.CenterX, s.CenterY, s.CenterZ, ref.CenterX, ref.CenterY, ref.CenterZ)
			}
			if len(s.countsSeen) != 0 {
				t.Fatalf("seed %d round %d: scratch outlived the refresh", seed, round)
			}
		}
	}
}

type rallyCall struct {
	viewer uint8
	handle pool.Handle
}

// referenceRefreshRallyTargets is the rally vector rebuild as it asked
// hostileOwner once per walked unit.
func referenceRefreshRallyTargets(m *Manager, w *units.World, econ *economy.Service) []pool.Handle {
	var out []pool.Handle
	if w == nil || econ == nil || m.RallyVisibleHook() == nil {
		return out
	}
	for _, u := range w.AppendLiveSliced(nil) {
		if u == nil || !u.Alive || u.Dying || !m.hostileOwner(u.Owner, econ) {
			continue
		}
		if u.Flags&units.ImmunityStatus != 0 {
			continue
		}
		if !m.RallyVisibleHook()(m.Player, u) {
			continue
		}
		out = append(out, u.Handle)
	}
	return out
}

// Asking hostileOwner once per owner must give the same rally vector and
// the same visibility calls, in the same order, as asking per unit.
func TestRallyHostileMemoMatchesPerUnitWalk(t *testing.T) {
	def := &content.UnitDef{DefinitionHeader: content.DefinitionHeader{CanonicalKey: "u"}, UnitName: "u"}
	cat := &content.Catalog{Units: map[string]*content.UnitDef{"u": def}}
	for seed := int64(1); seed <= 40; seed++ {
		rnd := rand.New(rand.NewSource(seed))
		w := newAIFixtureWorld(4, cat)
		for i := 0; i < 50+rnd.Intn(150); i++ {
			h, err := w.Create(def, uint8(rnd.Intn(6)), 0, 0, 0)
			if err != nil {
				continue
			}
			u := w.Unit(h)
			if rnd.Intn(8) == 0 {
				u.Owner = uint8(rnd.Intn(12)) // in-place capture, some beyond the player table
			}
			if rnd.Intn(8) == 0 {
				u.Dying = true
			}
			if rnd.Intn(8) == 0 {
				u.Flags |= units.ImmunityStatus
			}
		}
		var e economy.Service
		for p := range e.Players {
			e.Players[p].Exists = rnd.Intn(4) != 0
			e.Players[p].ControllerState = uint8(rnd.Intn(5))
		}
		var allied [16][16]bool
		for a := range allied {
			for b := range allied[a] {
				allied[a][b] = rnd.Intn(3) == 0
			}
		}
		var calls []rallyCall
		m := NewManager(ManagerConfig{
			Player:     uint8(rnd.Intn(4)),
			IsAlliance: func(a, b uint8) bool { return allied[a][b] },
			RallyVisible: func(v uint8, u *units.Unit) bool {
				calls = append(calls, rallyCall{v, u.Handle})
				return (uint32(u.Handle)*2654435761)>>29 != 0
			},
		})
		want := referenceRefreshRallyTargets(m, w, &e)
		wantCalls := calls
		calls = nil
		m.refreshRallyTargets(w, &e)
		if !reflect.DeepEqual(append([]pool.Handle(nil), m.rallyTargets...), want) {
			t.Fatalf("seed %d: rally vector %v want %v", seed, m.rallyTargets, want)
		}
		if !reflect.DeepEqual(calls, wantCalls) {
			t.Fatalf("seed %d: visibility calls differ (%d vs %d)", seed, len(calls), len(wantCalls))
		}
	}
}

// The completeness memo must answer exactly what strategicMapsComplete
// answers, through every way the maps and the catalog change: refresh
// inserts, Init, whole-map replacement, catalog growth and replacement.
func TestStrategicCompleteMemoMatchesFullCheck(t *testing.T) {
	for seed := int64(1); seed <= 40; seed++ {
		rnd := rand.New(rand.NewSource(seed))
		newCat := func(n int) *content.Catalog {
			cat := &content.Catalog{Units: map[string]*content.UnitDef{}}
			for i := 0; i < n; i++ {
				k := string(rune('a'+i%26)) + string(rune('a'+i/26))
				cat.Units[k] = &content.UnitDef{DefinitionHeader: content.DefinitionHeader{CanonicalKey: k}, UnitName: k}
			}
			return cat
		}
		m := NewManager(ManagerConfig{Player: 0})
		m.SetCatalog(newCat(3 + rnd.Intn(20)))
		for step := 0; step < 200; step++ {
			switch rnd.Intn(11) {
			case 0: // a refresh meets a unit whose key the catalog lacks
				if m.Strategic.Counts != nil {
					m.Strategic.countsEnsure(&content.UnitDef{UnitName: "stray"})
				}
			case 1:
				m.Strategic.Counts = map[string]int32{}
			case 2:
				m.Strategic.InitVectors = cloneStrategicMaps(&m.Strategic).InitVectors
			case 3:
				m.Strategic.Init([]string{"zz"})
			case 4:
				m.Catalog.Units["new"+string(rune('a'+rnd.Intn(26)))] = &content.UnitDef{UnitName: "n"}
			case 5:
				m.SetCatalog(newCat(3 + rnd.Intn(20)))
			case 6:
				m.Strategic.SingleVectors = nil
			case 7: // a key in one map only
				if m.Strategic.Counts != nil {
					m.Strategic.Counts["solo"] = 0
				}
			case 8: // a different map of the same size
				if c := m.Strategic.Counts; c != nil {
					swapped := make(map[string]int32, len(c))
					for k, v := range c {
						swapped["x"+k] = v
					}
					m.Strategic.Counts = swapped
				}
			}
			cat := m.Catalog
			if cat == nil {
				cat = m.Strategic.Catalog
			}
			// What the full check says about the state the tick is about to
			// see, using the same key list the tick will use.
			types := m.strategicTypes
			if m.strategicTypesFor != cat || len(types) != len(cat.Units) {
				types = nil
			}
			memo := types != nil && m.strategicComplete.still(&m.Strategic, types)
			if memo && !strategicMapsComplete(&m.Strategic, types) {
				t.Fatalf("seed %d step %d: memo accepted incomplete maps", seed, step)
			}
			before := cloneStrategicMaps(&m.Strategic)
			m.EnsureStrategicInitialized()
			if !strategicMapsComplete(&m.Strategic, m.strategicTypes) {
				t.Fatalf("seed %d step %d: maps incomplete after the tick's check", seed, step)
			}
			if memo && (!reflect.DeepEqual(before.Counts, m.Strategic.Counts) || !reflect.DeepEqual(before.ClassVectors, m.Strategic.ClassVectors)) {
				t.Fatalf("seed %d step %d: memo hit rewrote the maps", seed, step)
			}
		}
	}
}
