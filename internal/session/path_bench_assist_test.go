//go:build pathbench && retail

package session

import (
	"fmt"
	"strings"
	"testing"

	"github.com/nanolathe-gg/nanolathe/internal/orders"
	"github.com/nanolathe-gg/nanolathe/internal/pool"
)

func init() {
	pbRegister(
		pbCase{"lifecycle/assist_site", "target_order", "Construction kbots sent from one side to assist one build site", []int{8, 12}, 1500, pbAssistSite},
	)
}

// pbAssistSite has a commander start a vehicle plant and, once its frame
// stands, at the first fifth tick that finds it, sends size construction kbots from the west to assist it. Every
// fifth tick it records, per kbot, the first tick its assist is past its
// approach (phase 2 or later: in reach and building), and at the end of the
// window logs how many ever were and the tick the last of them began.
func pbAssistSite(t *testing.T, rules string, size int) *pbScene {
	sc := pbLifecycleScene(t, rules)
	commander := pbAdd(t, sc, "armcom", "commander", 0, 92, 44)
	helpers := pbGroundGrid(t, sc, "armck", "assist", 0, size, 60, 40, 3, 2)
	pbFund(sc)
	x, z := pbCell(84), pbCell(44)
	pbQueueHuman(t, sc, HumanCommand{Kind: HumanMobileBuild, MobileBuild: HumanMobileBuildCommand{Builder: commander.Handle, Product: "armvp", WX: x, WZ: z, WY: sc.S.World.HeightAt(x, z)}}, "mobile build armcom -> armvp site=(84,44)")
	sc.Regions = append(sc.Regions, pbRegion{"site", 76, 36, 92, 52})
	sc.Inputs = append(sc.Inputs, fmt.Sprintf("armcom (92,44) builds armvp at (84,44); %d armck from (60,40) stride2 cols3 assist its frame from the first fifth tick it stands; player0 stock/capacity=100000 each", size))
	sc.Notes = append(sc.Notes, "Assist progress is logged as 'assist_site' lines: building means the assist order is past its approach phase.")
	first := make([]int, len(helpers))
	assigned := 0
	for tick := 95; tick <= 1495; tick += 5 {
		last := tick == 1495
		sc.Events = append(sc.Events, pbEvent{Tick: tick, Label: fmt.Sprintf("assist the armvp frame once it stands, observe assist phases at tick %d", tick), Apply: func(t *testing.T, s *pbScene) {
			if assigned == 0 {
				var frame pool.Handle
				for _, u := range s.S.Units.AppendLive(nil) {
					if u.Def != nil && strings.EqualFold(u.Def.UnitName, "armvp") && u.Remaining != 0 {
						frame = u.Handle
					}
				}
				if frame == 0 {
					if last {
						t.Fatal("assist_site: no armvp frame in the window")
					}
					return
				}
				target := &pbActor{Handle: frame, Key: "armvp", Cohort: "frame"}
				for _, a := range helpers {
					pbTargetOrder(t, s, a, 8, target, "assist")
				}
				assigned = tick
				return
			}
			for i, a := range helpers {
				if first[i] != 0 {
					continue
				}
				u := s.S.Units.Unit(a.Handle)
				if u == nil {
					continue
				}
				q := orders.QueueOfUnit(u)
				if q == nil || q.Head() == nil {
					continue
				}
				if h := q.Head(); orders.DescriptorFor(h.ID).Name == "HelpBuild" && h.Phase >= 2 {
					first[i] = tick
				}
			}
			if !last {
				return
			}
			heads := make([]string, len(helpers))
			for i, a := range helpers {
				if u := s.S.Units.Unit(a.Handle); u != nil {
					if q := orders.QueueOfUnit(u); q != nil && q.Head() != nil {
						heads[i] = fmt.Sprintf("%s/%d", orders.DescriptorFor(q.Head().ID).Name, q.Head().Phase)
					}
				}
			}
			t.Logf("assist_site %s n%d: heads at the end %v", rules, size, heads)
			n, end := 0, 0
			for _, f := range first {
				if f != 0 {
					n++
					end = max(end, f)
				}
			}
			t.Logf("assist_site %s n%d: assist ordered at tick %d, %d of %d building, last began at tick %d, first ticks %v", rules, size, assigned, n, len(first), end, first)
		}})
	}
	return sc
}
