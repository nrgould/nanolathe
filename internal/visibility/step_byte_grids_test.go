package visibility

import (
	"slices"
	"testing"
)

// The batched grid step must leave exactly what stepping each cell through
// incByteGrid or decByteGrid leaves: the byte rows, the wide rows (including
// when one is seeded and when a retail step retires it), the fog marks and
// the answer. Cells repeat, as a terrain ray's do [03 §3.2], and some fall
// outside the grid.
func TestStepByteGridsMatchesCellByCell(t *testing.T) {
	const cellCount = 48
	build := func(team bool, local PlayerID) *Service {
		s := &Service{W: 8, H: 6, local: local, fogTracked: true, fogDirty: make([]uint64, 1)}
		for p := range 4 {
			s.byteGrids[p] = make([]uint8, cellCount)
		}
		// Rows already near both ends of the byte, so steps cross zero, wrap
		// and saturate.
		for i := range cellCount {
			s.byteGrids[0][i] = uint8(i % 3)
			s.byteGrids[1][i] = uint8(253 + i%3)
			s.byteGrids[2][i] = uint8(i)
		}
		if team {
			s.SetVisionTeam([]PlayerID{0, 1, 3})
			s.fogTracked = true
			clear(s.fogDirty)
		}
		return s
	}
	cells := []int32{5, 5, 0, 47, 12, -1, 48, 12, 30, 5, 1, 1, 1, 2}
	type step struct{ saturates, up bool }
	scripts := [][]step{
		{{true, true}, {true, true}, {true, false}, {true, false}, {true, false}},
		{{false, true}, {false, false}, {false, false}, {false, false}},
		// A rule switch: saturating, then retail, then saturating again.
		{{true, true}, {false, false}, {true, true}, {false, true}, {true, false}},
	}
	for _, team := range []bool{false, true} {
		for _, local := range []PlayerID{0, 1, 2} {
			for _, owner := range []PlayerID{0, 1, 2, 9} {
				for n, script := range scripts {
					batched, single := build(team, local), build(team, local)
					for i, st := range script {
						got := batched.stepByteGrids(cells, owner, st.saturates, st.up)
						want := false
						for _, c := range cells {
							if st.up {
								want = single.incByteGrid(int(c), owner, st.saturates) || want
							} else {
								want = single.decByteGrid(int(c), owner, st.saturates) || want
							}
						}
						if got != want {
							t.Fatalf("team %v local %d owner %d script %d step %d: answered %v, cell by cell %v", team, local, owner, n, i, got, want)
						}
						for p := range 10 {
							if !slices.Equal(batched.byteGrids[p], single.byteGrids[p]) {
								t.Fatalf("team %v local %d owner %d script %d step %d: player %d byte row differs", team, local, owner, n, i, p)
							}
							if (batched.wide[p] == nil) != (single.wide[p] == nil) || !slices.Equal(batched.wide[p], single.wide[p]) {
								t.Fatalf("team %v local %d owner %d script %d step %d: player %d wide row differs", team, local, owner, n, i, p)
							}
						}
						if !slices.Equal(batched.fogDirty, single.fogDirty) {
							t.Fatalf("team %v local %d owner %d script %d step %d: fog marks differ", team, local, owner, n, i)
						}
					}
				}
			}
		}
	}
}

// The batched history write must leave what setting each cell's bit through
// setWordBit leaves: the words, the fog marks and the answer.
func TestSetWordBitsMatchesCellByCell(t *testing.T) {
	const cellCount = 48
	cells := []int32{5, 5, 0, 47, 12, -1, 48, 12, 30, 5, 1, 1, 1, 2}
	for _, team := range []bool{false, true} {
		for _, local := range []PlayerID{0, 1, 2} {
			build := func() *Service {
				s := &Service{W: 8, H: 6, local: local, fogDirty: make([]uint64, 1), wordMask: make([]uint16, cellCount)}
				for i := range cellCount {
					s.wordMask[i] = uint16(i % 5) // some cells already hold some of the bits
				}
				if team {
					s.SetVisionTeam([]PlayerID{0, 1, 3})
				}
				s.fogTracked = true
				clear(s.fogDirty)
				return s
			}
			for _, owner := range []PlayerID{0, 1, 2, 3, 9, 10} {
				batched, single := build(), build()
				for pass := range 2 {
					got := batched.setWordBits(cells, owner)
					want := false
					for _, c := range cells {
						want = single.setWordBit(int(c), owner) || want
					}
					if got != want {
						t.Fatalf("team %v local %d owner %d pass %d: answered %v, cell by cell %v", team, local, owner, pass, got, want)
					}
					if !slices.Equal(batched.wordMask, single.wordMask) {
						t.Fatalf("team %v local %d owner %d pass %d: words differ", team, local, owner, pass)
					}
					if !slices.Equal(batched.fogDirty, single.fogDirty) {
						t.Fatalf("team %v local %d owner %d pass %d: fog marks differ", team, local, owner, pass)
					}
				}
			}
		}
	}
}
