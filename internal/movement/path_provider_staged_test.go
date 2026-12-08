package movement

import (
	"testing"

	"github.com/nanolathe-gg/nanolathe/internal/path"
	"github.com/nanolathe-gg/nanolathe/internal/pool"
)

// Cancel and HasRequest answer a unit with nothing staged from the staged
// index. This locks both to the players' request maps over a random run of
// submissions, replacements under another player, cancels and polled drops.
// It is this build's own storage contract, not a retail claim.
func TestProviderCancelAndHasRequestMatchTheRequestMaps(t *testing.T) {
	p := &pathProvider{}
	in := func(h pool.Handle) bool {
		for player := range p.requests {
			if _, ok := p.requests[player][h]; ok {
				return true
			}
		}
		return false
	}
	seed := uint32(1)
	next := func(n uint32) uint32 {
		seed = seed*1664525 + 1013904223
		return (seed >> 8) % n
	}
	var held, cancelled int
	for step := range 20000 {
		h := pool.Handle(next(300) + 1)
		switch next(3) {
		case 0:
			p.Submit(path.Request{Unit: h, Player: uint8(next(10))})
		case 1:
			want := in(h)
			if got := p.Cancel(h); got != want {
				t.Fatalf("step %d: Cancel(%d) = %v, the maps held it: %v", step, h, got, want)
			}
			if in(h) {
				t.Fatalf("step %d: unit %d is still staged after Cancel", step, h)
			}
			if want {
				cancelled++
			}
		case 2:
			if player := int(next(10)); p.requests[player] != nil {
				if _, ok := p.requests[player][h]; ok {
					p.dropRequest(player, h)
				}
			}
		}
		probe := pool.Handle(next(300) + 1)
		want := in(probe)
		if got := p.HasRequest(probe); got != want {
			t.Fatalf("step %d: HasRequest(%d) = %v, the maps hold it: %v", step, probe, got, want)
		}
		if want {
			held++
		}
	}
	if held < 1000 || cancelled < 1000 {
		t.Fatalf("the run was one-sided: %d probes held, %d cancels removed a request", held, cancelled)
	}
}
