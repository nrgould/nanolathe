//go:build retail

package session

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"testing"
	"time"

	"github.com/nanolathe-gg/nanolathe/internal/ai"
	"github.com/nanolathe-gg/nanolathe/internal/content"
	"github.com/nanolathe-gg/nanolathe/internal/survival"
	"github.com/nanolathe-gg/nanolathe/internal/testsupport/retailcat"
)

// onlineScriptedRun drives a composed online battle presenting seat for ticks
// granted ticks with the rehearsal's script for its human seats, and returns
// a digest of the unit checksum taken every 30 ticks and at the end, with the
// final checksum itself. A battle that ends early stops the run on every
// replica at the same tick.
func onlineScriptedRun(t *testing.T, s *Session, config EffectiveMatchConfig, ticks uint32, every func(tick uint32)) ([32]byte, [32]byte) {
	t.Helper()
	r := rehearsal{s: s, h: sha256.New()}
	r.findLeads(config)
	h := sha256.New()
	var b [4]byte
	tick := uint32(0)
	for tick < ticks && s.State == StateBattle && !s.OnlineBattleEnded() {
		tick++
		if err := r.issue(tick); err != nil {
			t.Fatal(err)
		}
		if err := s.StepGranted(tick); err != nil {
			t.Fatal(err)
		}
		s.DrainCommandReceipts()
		if tick%30 == 0 {
			sum := s.UnitStateChecksum()
			binary.LittleEndian.PutUint32(b[:], tick)
			h.Write(b[:])
			h.Write(sum[:])
			if every != nil {
				every(tick)
			}
		}
	}
	final := s.UnitStateChecksum()
	binary.LittleEndian.PutUint32(b[:], tick)
	h.Write(b[:])
	h.Write(final[:])
	var out [32]byte
	h.Sum(out[:0])
	return out, final
}

// A human-only online battle is bit-identical to the one released clients
// compute: an 1,800-tick scripted run of two- and three-seat skirmish and
// Survival rooms on the reference install gives the values recorded before
// online computer seats were admitted, and the rehearsal digest the values
// re-recorded for rehearsal v3, whose script adds the sharing and alliance
// commands (the run drives the movement, build and fire script alone). A
// change to them is a protocol change for every human-only room, which
// released clients would refuse at Ready.
//
// The 2026-12-08 Modern movement policies re-recorded every value (see
// internal/headless rules_lock_retail_test.go): clients from before them
// cannot share a room with clients after them.
func TestOnlineHumanOnlyRoomsAreLocked(t *testing.T) {
	for _, tc := range []struct {
		name      string
		survival  bool
		teams     []uint8
		rehearsal string
		run       string
		final     string
	}{
		{"two seats", false, []uint8{0, 0},
			"827939ad3beee3abe72ca0d2ba5af98206c2f4e688b46e6eb42b68a3c47214c7",
			"04b4d86805a48c9c7093af6c0919eac50decbfe98475eb1341d4583e7b0504c0",
			"cbf026d9760ed7ae3db0df67584d2ac984cb49e8be446627f7c0602be4782e94"},
		{"three seats", false, []uint8{0, 0, 0},
			"fa488368f30287d3a2729079f224df7ba013ba07f838d83f0c45558e86b87407",
			"00b0e136b4a778099f5c44c5c509a5b2577d2cbccdc4f53d9973c9d6d8771d66",
			"9a3ba0f7389f5e4b8013fdd1a2cea9fa1b2ed49315ce01a341e8dc822af02ff4"},
		{"two survivors", true, []uint8{0, 0},
			"0aa902625fa51437b5033aa54a3f8f3e077bc0eabb969f8fffbb8ec30a2ba4bc",
			"105376cc0227afb96fa0849a3878cc5838c0105e046edd31b4057727f93a6759",
			"3e305e972cd7237895e677fcd263ea3b4d1081f50a6786bddc5a7222ff17e1d1"},
		{"three survivors", true, []uint8{0, 0, 0},
			"794cac98606ca72209b7d0bc78500eff9cd3784e8561005658cdb83c2d44288a",
			"c016f5a44059b1205d05dbb9e0b586dbf0fd2704a5d9231dd44cc6fe35e988aa",
			"c915f5d36156238f2931684ddb9b565a46316aba7d7d950907844d0a32deb9bb"},
	} {
		pace := survival.Pace(0)
		if tc.survival {
			pace = survival.PaceRelentless
		}
		inputs, config := onlineRetailMatch(t, onlineRetailSetup(tc.survival, pace, tc.teams...))
		digest, err := RehearsalDigest(inputs, config)
		if err != nil {
			t.Fatal(err)
		}
		s := onlineRetailSession(t, inputs, config, 0)
		run, final := onlineScriptedRun(t, s, config, 1800, nil)
		if s.Clock.GlobalTick != 1800 {
			t.Fatalf("%s: the run stopped at tick %d", tc.name, s.Clock.GlobalTick)
		}
		if got := hex.EncodeToString(digest[:]); got != tc.rehearsal {
			t.Errorf("%s: rehearsal digest %s, want %s", tc.name, got, tc.rehearsal)
		}
		if got := hex.EncodeToString(run[:]); got != tc.run {
			t.Errorf("%s: 1,800-tick checksum digest %s, want %s", tc.name, got, tc.run)
		}
		if got := hex.EncodeToString(final[:]); got != tc.final {
			t.Errorf("%s: final unit checksum %s, want %s", tc.name, got, tc.final)
		}
	}
}

// onlineComputerRetailPair composes setup twice the way two seats do at
// Ready: the host from its resolved configuration and the joiner from the
// configuration's bytes, each freezing its own inputs, and presents seat 0 on
// the first and seat 1 on the second.
func onlineComputerRetailPair(t *testing.T, setup OnlineMatchSetup) (a, b *Session, config EffectiveMatchConfig, inputs *content.SimulationInputs) {
	t.Helper()
	inputs, config = onlineRetailMatch(t, setup)
	payload, err := EncodeMatchConfig(config)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := DecodeMatchConfig(payload)
	if err != nil {
		t.Fatal(err)
	}
	cat, fs := retailcat.Shared(t)
	joiner, err := FreezeMatchInputs(fs, cat, decoded, nil)
	if err != nil {
		t.Fatal(err)
	}
	return onlineRetailSession(t, inputs, config, 0), onlineRetailSession(t, joiner, decoded, 1), config, inputs
}

// onlineLockstep steps a and b through the same granted ticks with the same
// stamped commands — the rehearsal's script for the human seats, computed
// once from a — and compares their unit checksums and both streams every 30
// ticks and at the end, and every receipt. On each comparison it also checks
// that every hosted computer reads every live unit's sensor status exactly as
// seat 0 does (DESIGN_MULTIPLAYER §6.2).
func onlineLockstep(t *testing.T, a, b *Session, config EffectiveMatchConfig, ticks uint32, computers []uint8) {
	t.Helper()
	script := rehearsal{s: a}
	script.findLeads(config)
	compare := func(tick uint32) {
		if a.UnitStateChecksum() != b.UnitStateChecksum() || *a.SimRNG() != *b.SimRNG() || *a.CrtRNG() != *b.CrtRNG() {
			t.Fatalf("the seat-0 and seat-1 compositions diverged by tick %d", tick)
		}
		for _, u := range a.Units.IterSliced() {
			if u == nil || !u.Alive {
				continue
			}
			for _, c := range computers {
				if a.sensorStatus(c, u) != a.sensorStatus(0, u) {
					t.Fatalf("tick %d: computer %d reads unit %d's sensor status apart from its host", tick, c, u.Handle)
				}
			}
		}
	}
	for tick := uint32(1); tick <= ticks; tick++ {
		for _, c := range script.commands(tick) {
			for _, s := range []*Session{a, b} {
				if err := s.EnqueueSeatCommand(c.stamp, c.command); err != nil {
					t.Fatal(err)
				}
			}
		}
		for _, s := range []*Session{a, b} {
			if err := s.StepGranted(tick); err != nil {
				t.Fatal(err)
			}
		}
		ra, rb := a.DrainCommandReceipts(), b.DrainCommandReceipts()
		if len(ra) != len(rb) {
			t.Fatalf("tick %d: %d and %d receipts", tick, len(ra), len(rb))
		}
		for i := range ra {
			if ra[i].Stamp != rb[i].Stamp || ra[i].Outcome != rb[i].Outcome {
				t.Fatalf("tick %d: receipt %d differs", tick, i)
			}
		}
		if tick%30 == 0 {
			compare(tick)
		}
		if a.OnlineBattleEnded() != b.OnlineBattleEnded() {
			t.Fatalf("tick %d: one composition ended", tick)
		}
		if a.OnlineBattleEnded() {
			t.Logf("the battle ended at tick %d", tick)
			compare(tick)
			return
		}
	}
	compare(ticks)
}

// Two humans, a Classic computer and a Modern computer, each on its own
// team, play two minutes alike whichever human seat a composition presents
// and whichever seat froze its inputs; both computers are hosted by seat 0,
// borrow its perspective, have no result row and build beyond their
// commanders; the rehearsal agrees across seats (DESIGN_MULTIPLAYER §6.6,
// §16.7).
func TestOnlineComputerSeatsPlayAlikeRetail(t *testing.T) {
	setup := onlineRetailSetup(false, 0, 1, 2)
	setup.Computers = []OnlineComputer{
		{Team: 3, Side: 0, Color: 2, Kind: ai.ControllerClassic, Difficulty: 1},
		{Team: 4, Side: 1, Color: 3, Kind: ai.ControllerModern, Difficulty: 1},
	}
	a, b, config, inputs := onlineComputerRetailPair(t, setup)
	for _, s := range []*Session{a, b} {
		if s.AI[2] == nil || s.AI[2].Controller != ai.ControllerClassic || s.AI[3] == nil || s.AI[3].Controller != ai.ControllerModern {
			t.Fatal("the computer rows have no Classic and Modern managers")
		}
		if s.Vis.PerspectiveOf(2) != 0 || s.Vis.PerspectiveOf(3) != 0 || s.Vis.PerspectiveOf(1) != 1 {
			t.Fatal("the computers do not borrow seat 0's perspective")
		}
		if s.onlineResults.seats[2].present || s.onlineResults.seats[3].present {
			t.Fatal("a computer has a result row")
		}
	}
	begin := time.Now()
	onlineLockstep(t, a, b, config, 3600, []uint8{2, 3})
	t.Logf("3,600 lockstep ticks of two sessions: %v", time.Since(begin))
	for _, c := range []int{2, 3} {
		if a.Units.CreatedCountForPlayer(c) <= 1 {
			t.Fatalf("computer %d built nothing in two minutes", c)
		}
	}
	t.Logf("units created by players 0..3: %d %d %d %d; live %d %d %d %d",
		a.Units.CreatedCountForPlayer(0), a.Units.CreatedCountForPlayer(1), a.Units.CreatedCountForPlayer(2), a.Units.CreatedCountForPlayer(3),
		a.Units.LiveCountForPlayer(0), a.Units.LiveCountForPlayer(1), a.Units.LiveCountForPlayer(2), a.Units.LiveCountForPlayer(3))
	begin = time.Now()
	want, err := RehearsalDigest(inputs, config)
	if err != nil {
		t.Fatal(err)
	}
	elapsed := time.Since(begin)
	if got := rehearsalDigestOf(t, inputs, config, 1); got != want {
		t.Fatalf("seat 1's rehearsal digest %x, want %x", got, want)
	}
	t.Logf("rehearsal with a Classic and a Modern computer on %q: %v", admittedSkirmishMap, elapsed)
}

// Online Survival with two humans and a Modern computer survivor: the
// compositions agree for two minutes, through the first waves, the buddy is
// on the survivor team and borrows seat 0's perspective, and the rehearsal
// agrees across seats.
func TestOnlineSurvivalComputerBuddyPlaysAlikeRetail(t *testing.T) {
	setup := onlineRetailSetup(true, survival.PaceRelentless, 0, 0)
	setup.Computers = []OnlineComputer{{Side: 1, Color: 3, Kind: ai.ControllerModern, Difficulty: 1}}
	a, b, config, inputs := onlineComputerRetailPair(t, setup)
	if a.Survival == nil || a.Survival.attacker != 3 || len(a.Survival.team) != 3 || !a.Survival.onTeam(2) {
		t.Fatalf("survival state %+v", a.Survival)
	}
	if a.Vis.PerspectiveOf(2) != 0 || a.onlineResults.seats[2].present || a.onlineResults.seats[3].present {
		t.Fatal("the buddy is not a hosted computer without a result row")
	}
	onlineLockstep(t, a, b, config, 3600, []uint8{2})
	if !a.Survival.firstWaveSpawned() || a.Units.CreatedCountForPlayer(2) <= 1 {
		t.Fatalf("first wave spawned %v; the buddy created %d units", a.Survival.firstWaveSpawned(), a.Units.CreatedCountForPlayer(2))
	}
	t.Logf("wave %d; units created by players 0..3: %d %d %d %d; live %d %d %d %d", a.Survival.wave,
		a.Units.CreatedCountForPlayer(0), a.Units.CreatedCountForPlayer(1), a.Units.CreatedCountForPlayer(2), a.Units.CreatedCountForPlayer(3),
		a.Units.LiveCountForPlayer(0), a.Units.LiveCountForPlayer(1), a.Units.LiveCountForPlayer(2), a.Units.LiveCountForPlayer(3))
	begin := time.Now()
	want, err := RehearsalDigest(inputs, config)
	if err != nil {
		t.Fatal(err)
	}
	elapsed := time.Since(begin)
	if got := rehearsalDigestOf(t, inputs, config, 1); got != want {
		t.Fatalf("seat 1's rehearsal digest %x, want %x", got, want)
	}
	t.Logf("Survival rehearsal with a Modern buddy on %q: %v", admittedSkirmishMap, elapsed)
}

// The rehearsal's cost with computers (§16.7 "Bound"): two humans alone, and
// two humans with two Modern computers, each measured once after a warm-up.
func TestOnlineRehearsalWithModernComputersRetail(t *testing.T) {
	plain := onlineRetailSetup(false, 0, 0, 0)
	modern := onlineRetailSetup(false, 0, 0, 0)
	modern.Computers = []OnlineComputer{
		{Side: 0, Color: 2, Kind: ai.ControllerModern, Difficulty: 1},
		{Side: 1, Color: 3, Kind: ai.ControllerModern, Difficulty: 1},
	}
	for _, tc := range []struct {
		name  string
		setup OnlineMatchSetup
	}{{"two humans", plain}, {"two humans and two Modern computers", modern}} {
		inputs, config := onlineRetailMatch(t, tc.setup)
		want := rehearsalDigestOf(t, inputs, config, 0)
		begin := time.Now()
		got, err := RehearsalDigest(inputs, config)
		elapsed := time.Since(begin)
		if err != nil || got != want {
			t.Fatalf("%s: digest %x, %v; want %x", tc.name, got, err, want)
		}
		t.Logf("%s on %q: rehearsal %v", tc.name, admittedSkirmishMap, elapsed)
	}
}
