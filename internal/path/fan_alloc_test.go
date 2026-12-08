package path

import "testing"

// BenchmarkNeighborsForDir locks the expansion fan at zero allocations. It is
// called once per expanded node, so two slices per call dominated a search
// [04 §7.1].
func BenchmarkNeighborsForDir(b *testing.B) {
	cur := Cell{X: 64, Z: 64}
	b.ReportAllocs()
	b.ResetTimer()
	var sink int32
	for i := 0; i < b.N; i++ {
		fan := NeighborsForDir(cur, uint8(i&7), i%16 == 0)
		for j := 0; j < fan.Len; j++ {
			sink += fan.Cells[j].X
		}
	}
	_ = sink
}

// TestFanDirsMatchFillFan locks the expansion's fan table to fillFan for
// every heading byte, first fan and later: the same directions in the same
// order, each stepped to the same cell [04 §7.1]. The expansion order decides
// the route, so a table that differed anywhere would change it.
func TestFanDirsMatchFillFan(t *testing.T) {
	cur := Cell{X: 40, Z: -7}
	for dir := 0; dir < 256; dir++ {
		for _, first := range []bool{false, true} {
			var fan Fan
			fillFan(&fan, cur, uint8(dir), first)
			dirs := fanDirs(uint8(dir), first)
			if len(dirs) != fan.Len {
				t.Fatalf("dir %d first %v: table fan has %d entries, fillFan %d", dir, first, len(dirs), fan.Len)
			}
			for i, d := range dirs {
				c := Cell{cur.X + dirDelta[d].X, cur.Z + dirDelta[d].Z}
				if d != fan.Dirs[i] || c != fan.Cells[i] {
					t.Fatalf("dir %d first %v entry %d: table %d %v, fillFan %d %v", dir, first, i, d, c, fan.Dirs[i], fan.Cells[i])
				}
			}
		}
	}
}
