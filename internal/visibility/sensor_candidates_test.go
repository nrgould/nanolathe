package visibility

import (
	"math/rand"
	"reflect"
	"sort"
	"testing"

	"github.com/nanolathe-gg/nanolathe/internal/sim/numeric"
)

// TestSensorCandidatesMatchSortedUnion locks the bitset merge in
// candidatesFor to the comparison-sorted union it replaced. Callers walk the
// result in order with side effects, so its contents, order and nil versus
// empty versus whole-order outcome are all compared over random populations,
// map spans and radii [R-VIS-01 §5].
func TestSensorCandidatesMatchSortedUnion(t *testing.T) {
	rng := rand.New(rand.NewSource(7))
	var index sensorCandidateIndex
	partial := 0
	for round := 0; round < 400; round++ {
		n := 1 + rng.Intn(600)
		span := int64(64 + rng.Intn(16384))
		units := make([]SensorUnit, n)
		for i := range units {
			units[i].X = numeric.FixedFromRaw(rng.Int63n(span<<16) - int64(rng.Intn(2))*(span<<15))
			units[i].Z = numeric.FixedFromRaw(rng.Int63n(span<<16) - int64(rng.Intn(2))*(span<<15))
		}
		index.rebuild(units)
		for q := 0; q < 40; q++ {
			source := units[rng.Intn(n)]
			if q%4 == 0 {
				source.X = numeric.FixedFromRaw(rng.Int63n(3*span<<16) - span<<16)
				source.Z = numeric.FixedFromRaw(rng.Int63n(3*span<<16) - span<<16)
			}
			radius := int32(rng.Intn(1200)) - 5
			if q%9 == 0 {
				radius = int32(rng.Intn(40000))
			}
			want := append([]int(nil), index.sortedCandidatesFor(&source, radius)...)
			wantNil := index.sortedCandidatesFor(&source, radius) == nil
			got := index.candidatesFor(&source, radius)
			if (got == nil) != wantNil || len(got) != len(want) || (len(want) > 0 && !reflect.DeepEqual(got, want)) {
				t.Fatalf("round %d query %d radius %d: candidates %v, want %v", round, q, radius, got, want)
			}
			if got != nil && len(got) > 0 && len(got) < n {
				partial++
			}
		}
		for i, w := range index.marks {
			if w != 0 {
				t.Fatalf("round %d left mark word %d set", round, i)
			}
		}
	}
	if partial < 1000 {
		t.Fatalf("only %d partial merged queries exercised", partial)
	}
}

// sortedCandidatesFor is the previous candidatesFor, which gathered the
// covered cells and sorted them, kept as the reference for the test above.
func (x *sensorCandidateIndex) sortedCandidatesFor(source *SensorUnit, radius int32) []int {
	if !x.enabled || radius < 0 || radius > 32767 {
		return nil
	}
	// For an admitted point, floor(rawDelta² / 2³²) <= radius². Therefore
	// abs(rawDelta) is strictly less than (radius+1) raw world units. The
	// expanded square may include extras, but cannot exclude an admitted point.
	extent := (int64(radius) + 1) << 16
	const minInt64 = -1 << 63
	const maxInt64 = 1<<63 - 1
	if source.X.Raw() < minInt64+extent || source.X.Raw() > maxInt64-extent ||
		source.Z.Raw() < minInt64+extent || source.Z.Raw() > maxInt64-extent {
		return nil
	}
	minX, maxX := source.X.Raw()-extent, source.X.Raw()+extent
	minZ, maxZ := source.Z.Raw()-extent, source.Z.Raw()+extent
	minCellX := int((minX - x.minX) / sensorIndexCellRaw)
	maxCellX := int((maxX - x.minX) / sensorIndexCellRaw)
	minCellZ := int((minZ - x.minZ) / sensorIndexCellRaw)
	maxCellZ := int((maxZ - x.minZ) / sensorIndexCellRaw)
	// Go divides negative integers toward zero. Correct it here because index
	// cells are floor buckets and a query can extend below the snapshot bound.
	if minX < x.minX && (minX-x.minX)%sensorIndexCellRaw != 0 {
		minCellX--
	}
	if minZ < x.minZ && (minZ-x.minZ)%sensorIndexCellRaw != 0 {
		minCellZ--
	}
	if maxX < x.minX && (maxX-x.minX)%sensorIndexCellRaw != 0 {
		maxCellX--
	}
	if maxZ < x.minZ && (maxZ-x.minZ)%sensorIndexCellRaw != 0 {
		maxCellZ--
	}
	if maxCellX < 0 || maxCellZ < 0 || minCellX >= x.width || minCellZ >= x.height {
		return x.candidates[:0]
	}
	if minCellX < 0 {
		minCellX = 0
	}
	if minCellZ < 0 {
		minCellZ = 0
	}
	if maxCellX >= x.width {
		maxCellX = x.width - 1
	}
	if maxCellZ >= x.height {
		maxCellZ = x.height - 1
	}
	if minCellX == 0 && maxCellX == x.width-1 && minCellZ == 0 && maxCellZ == x.height-1 {
		return x.order
	}
	candidateCount := 0
	for z := minCellZ; z <= maxCellZ; z++ {
		for cell := z*x.width + minCellX; cell <= z*x.width+maxCellX; cell++ {
			candidateCount += x.counts[cell]
		}
	}
	// Sorting a large merged set costs more than preserving the original full
	// scan. Returning every input remains a conservative ordered candidate set
	// and keeps compact formations out of the broad phase's worst case.
	if candidateCount*4 >= len(x.order) {
		return x.order
	}
	ref := []int{}
	for z := minCellZ; z <= maxCellZ; z++ {
		for cell := z*x.width + minCellX; cell <= z*x.width+maxCellX; cell++ {
			for i := x.heads[cell]; i >= 0; i = x.next[i] {
				ref = append(ref, i)
			}
		}
	}
	sort.Ints(ref)
	return ref
}
