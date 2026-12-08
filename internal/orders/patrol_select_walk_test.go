package orders

import (
	"math/rand"
	"testing"

	"github.com/nanolathe-gg/nanolathe/internal/pool"
	"github.com/nanolathe-gg/nanolathe/internal/units"
)

// modernPatrolBestOneWalk is the selection as it ran before the claim walk
// was split from the candidate walk: one unit-pool walk observed every claim
// and gathered every candidate.
func modernPatrolBestOneWalk(b *QueueBinding, q *Queue, u *units.Unit, n *Node, unitWork, featureWork bool, resources ResourceView, hasResources bool) modernPatrolPick {
	repairEnergy := hasResources && patrolResourceAtLeastTwenty(resources.Stock[1], resources.Capacity[1])
	s := newModernPatrolScore(q, u, n)
	var candidates []*units.Unit
	var claims modernPatrolClaims
	b.ForEachUnit(func(h pool.Handle, other *units.Unit) bool {
		if other == nil || !other.Alive {
			return scanNext
		}
		claims.observe(b, u, other, unitWork, featureWork)
		if unitWork && s.admitsUnit(b, h, other, repairEnergy) {
			candidates = append(candidates, other)
		}
		return scanNext
	})
	var best modernPatrolPick
	for _, candidate := range candidates {
		pick := s.unitPick(candidate, 0)
		if !pick.before(best) {
			continue
		}
		if helpers := claims.helpers(candidate.Handle); helpers != 0 {
			if pick.score += helpers * s.quarter; !pick.before(best) {
				continue
			}
		}
		if pick.id = Resolve(8, u, candidate, nil); pick.id != 0 {
			best = pick
		}
	}
	if featureWork {
		if feature := modernPatrolFeature(b, &s, resources, claims.features, true); feature.before(best) {
			best = feature
		}
	}
	return best
}

// TestModernPatrolClaimWalkMatchesOneWalk locks the split walk to the single
// walk over random patients, claimers (friendly and hostile, on units and
// on features), features and work options.
func TestModernPatrolClaimWalkMatchesOneWalk(t *testing.T) {
	r := rand.New(rand.NewSource(11))
	claimRows := []ID{rowHelpBuild, rowVTOLHelpBuild, rowRepairUnit, rowMobileBuild, rowBuildingBuild, rowReclaim, rowVTOLReclaim, rowResurrect, rowMoveGround}
	skippedClaims, picked := 0, 0
	for trial := 0; trial < 3000; trial++ {
		f := newModernWorkFixture(r.Intn(2) == 0)
		f.u.Def.SightDistance = int32(100 + r.Intn(400))
		f.resources.Stock = [2]float32{float32(r.Intn(101)), float32(r.Intn(101))}
		f.u.Def.CanReclamate = r.Intn(4) != 0
		patients := r.Intn(4)
		f.units = nil
		for i := 0; i < patients; i++ {
			f.units = append(f.units, modernPatient(pool.Handle(2+i), int32(r.Intn(1200)-300), int32(r.Intn(800)-400), r.Intn(2) == 0))
		}
		f.features = nil
		for i, nf := 0, r.Intn(4); i < nf; i++ {
			f.features = append(f.features, modernFeature(uint16(1+i), int32(r.Intn(1200)-300), int32(r.Intn(800)-400), int32(r.Intn(2)*10), int32(r.Intn(2)*10)))
		}
		for i, nc := 0, r.Intn(5); i < nc; i++ {
			var target pool.Handle
			var x, z int32
			if patients > 0 && r.Intn(2) == 0 {
				target = pool.Handle(2 + r.Intn(patients))
			}
			if len(f.features) > 0 && r.Intn(2) == 0 {
				feature := f.features[r.Intn(len(f.features))]
				x, z = int32(feature.X>>16), int32(feature.Z>>16)
			}
			f.units = append(f.units, modernClaimer(pool.Handle(20+i), uint8(r.Intn(3)/2), claimRows[r.Intn(len(claimRows))], target, x, z))
		}
		for _, unitWork := range []bool{false, true} {
			for _, featureWork := range []bool{false, true} {
				if !unitWork && !featureWork {
					continue
				}
				want := modernPatrolBestOneWalk(f.q.binding, f.q, f.u, f.patrol, unitWork, featureWork, f.resources, true)
				before := f.scans
				got := modernPatrolBest(f.q.binding, f.q, f.u, f.patrol, unitWork, featureWork, f.resources, true)
				if got != want {
					t.Fatalf("trial %d unit=%v feature=%v: split walk picked %+v, one walk %+v", trial, unitWork, featureWork, got, want)
				}
				if unitWork && !featureWork && f.scans-before == 1 {
					skippedClaims++
				}
				if got.found {
					picked++
				}
			}
		}
	}
	if skippedClaims == 0 || picked == 0 {
		t.Fatalf("the random worlds never skipped the claim walk (%d) or never picked (%d)", skippedClaims, picked)
	}
}
