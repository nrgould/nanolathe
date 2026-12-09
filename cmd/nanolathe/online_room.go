package main

// An online room's configurations (DESIGN_MULTIPLAYER §16.6). The host keeps a
// base configuration in the relay: the map, mod, mutators, restrictions, seeds,
// game type, the room's options and the host's computer players (§6.6). It may
// replace the base until Start. Every seat composes the final configuration
// from the latest base plus the present seats, in ascending seat order as
// slots, with their teams and sides, then the base's computers in their stored
// order, when it presses Ready.

import (
	"bytes"
	"crypto/sha256"
	"strconv"

	"github.com/nanolathe-gg/nanolathe/internal/content"
	"github.com/nanolathe-gg/nanolathe/internal/gameplay"
	"github.com/nanolathe-gg/nanolathe/internal/netproto"
	"github.com/nanolathe-gg/nanolathe/internal/relay"
	"github.com/nanolathe-gg/nanolathe/internal/session"
	"github.com/nanolathe-gg/nanolathe/internal/survival"
	"github.com/nanolathe-gg/nanolathe/vfs"
)

// Seams over the session's online setup and map queries, so tests without
// content can stand in for the map's schema and capacity, or record setups.
var (
	newOnlineMatchRequest = session.NewOnlineMatchRequest
	onlineMapCapacity     = session.OnlineMapCapacity
	onlineMapSchema       = session.OnlineMapSchema
)

// onlineTeams is the team choice: none, then teams 1..5 (§16.6).
const onlineTeams = session.OnlineMaxTeam + 1

// onlineSettings are the host's room settings, which it may change until
// Start. The four standard skirmish options are configuration field 5 in the
// request's own words.
type onlineSettings struct {
	// rules names the room's rule set, one of the three reserved sets
	// (session.OnlineMatchSetup.Rules), always spelt out: Modern is
	// session.ModernRuleSetName, never "".
	rules          string
	survival       bool
	mapName        string
	pace           survival.Pace
	noAir, noNaval bool
	location       uint8 // 0 random, 1 fixed start positions
	commanderDeath uint8 // 0 the game continues, 1 it ends
	mapping        uint8
	lineOfSight    uint8
	losType        uint8
	// separateSight keeps a skirmish room's teams' sight and radar apart;
	// the zero value shares them, as every online skirmish did before the
	// option (required configuration extension 18, DESIGN_MULTIPLAYER §6.7).
	separateSight bool
	// resources is the host's starting metal and energy for every row of a
	// skirmish room, one of onlineResourceSteps; zero is the skirmish
	// default. A room composes it within its rules (onlineRoomResources).
	resources int
	// unitLimit is the room's per-player unit limit; zero is the rule
	// set's default (session.OnlineMatchSetup.UnitLimit).
	unitLimit int
	// computers are the host's computer players in their stored order
	// (session.OnlineComputersOf), every one hosted by seat 0. Every seat
	// composes them after its present humans. A change replaces the slice,
	// never its elements, so a running Ready job keeps the one it read.
	computers []session.OnlineComputer
}

// onlineSettingsFromSetup are a new room's settings: a skirmish on the host's
// current skirmish map with its skirmish options, normalized as the request
// adapter normalizes them (session.NewMatchConfigRequest), under rules
// (onlineRoomRules).
func onlineSettingsFromSetup(setup session.SkirmishConfig, rules string) onlineSettings {
	s := onlineSettings{rules: onlineRulesName(rules), mapName: setup.MapName, mapping: uint8(setup.Mapping & 1), lineOfSight: uint8(setup.LineOfSight & 1), losType: uint8(setup.LOSType & 1)}
	if setup.Location != 0 {
		s.location = 1
	}
	if session.CommanderDeathMode(setup.CommanderDeath) != session.CommanderDeathContinues {
		s.commanderDeath = 1
	}
	return s
}

// onlineSettingsOf reads a base configuration's settings back.
func onlineSettingsOf(r session.MatchConfigRequest) onlineSettings {
	return onlineSettings{
		rules:    onlineRulesName(r.RuleName),
		survival: r.SessionKind == session.MatchOnlineSurvival, mapName: r.MapName,
		pace: r.SurvivalPace, noAir: r.SurvivalNoAir, noNaval: r.SurvivalNoNaval,
		location: r.Location, commanderDeath: r.CommanderDeath, mapping: r.Mapping,
		lineOfSight: r.LineOfSight, losType: r.LOSType,
		separateSight: !r.AlliedSight.Shared(true),
		resources:     onlineResourcesOf(r),
		unitLimit:     onlineUnitLimitOf(r),
		computers:     session.OnlineComputersOf(r),
	}
}

// onlineResourceSteps are the lobby's Resources choices, metal and energy
// alike. The first is the skirmish default; a room's rules offer those up to
// their MaxStartingResources.
var onlineResourceSteps = [...]int{session.SkirmishDefaultMetal, 2000, 5000, session.SkirmishMaxResources, 20000, session.ModernMaxResources}

// onlineRoomResources is the starting resources a room composes: the host's
// choice, brought down to the most its rules offer. The choice itself is
// kept, so a switch back to rules that offer it finds it again.
func onlineRoomResources(settings onlineSettings) int {
	return min(settings.resources, onlineSeatRules(settings.rules).MaxStartingResources())
}

// onlineNextResources is the Resources button's next choice under rules
// offering at most most, wrapping to the default.
func onlineNextResources(current, most int) int {
	stage := onlineResourceStage(min(current, most))
	for i := 1; i < len(onlineResourceSteps); i++ {
		if v := onlineResourceSteps[(stage+i)%len(onlineResourceSteps)]; v <= most {
			return v
		}
	}
	return onlineResourceSteps[0]
}

// onlineResourcesOf reads a skirmish configuration's room resources back from
// its first row, which every row matches (session.NewOnlineMatchRequest);
// the default reads as zero.
func onlineResourcesOf(r session.MatchConfigRequest) int {
	if r.SessionKind != session.MatchOnlineSkirmish || len(r.Seats) == 0 {
		return 0
	}
	if m := int(r.Seats[0].Metal); m != session.SkirmishDefaultMetal {
		return m
	}
	return 0
}

// onlineUnitLimitSteps are the lobby's Unit Limit choices: the Nanolathe
// screen's limits (nlUnitLimits) without its Auto.
var onlineUnitLimitSteps = nlUnitLimits[1:]

// onlineUnitLimitOf reads a configuration's unit limit back. It is always
// explicit: composing with it again resolves to the same limit under any
// rule set (session.OnlineMatchSetup.UnitLimit).
func onlineUnitLimitOf(r session.MatchConfigRequest) int {
	return int(r.UnitLimit)
}

// onlineNextUnitLimit is the first step above the room's current limit,
// wrapping to the smallest.
func onlineNextUnitLimit(current int) int {
	for _, v := range onlineUnitLimitSteps {
		if v > current {
			return v
		}
	}
	return onlineUnitLimitSteps[0]
}

// onlineResourceStage is the Resources button's stage for a room's
// resources: the matching step, or the default's.
func onlineResourceStage(resources int) int {
	for i, v := range onlineResourceSteps {
		if v == resources {
			return i
		}
	}
	return 0
}

// onlinePlaceholderSeats seat a base configuration, which no battle composes:
// the smallest room, two players without teams on the first side, in the two
// lowest colours none of computers holds. A computer keeps its stored colour
// unless a human holds it (session.NewOnlineMatchRequest), so the placeholders
// stand aside and the base stores each computer's colour as the host chose it;
// the final configuration resolves it against the players actually present.
// The lobby never seats more than eight computers beside them
// (onlineMostComputers), so two colours are always free.
func onlinePlaceholderSeats(computers []session.OnlineComputer) []session.OnlineSeat {
	var held [relay.HostedColors]bool
	for _, c := range computers {
		if c.Color < relay.HostedColors {
			held[c.Color] = true
		}
	}
	seats := make([]session.OnlineSeat, 0, 2)
	for c := range uint8(relay.HostedColors) {
		if !held[c] && len(seats) < 2 {
			seats = append(seats, session.OnlineSeat{Color: c})
		}
	}
	return seats
}

// onlineBaseConfig is the host's base configuration for settings: the
// placeholder seats, the computers and the frozen part.
func onlineBaseConfig(cs *contentSet, cat *content.Catalog, settings onlineSettings, frozen onlineFrozen) (session.EffectiveMatchConfig, error) {
	return onlineConfig(cs, cat, settings, onlinePlaceholderSeats(settings.computers), frozen)
}

// onlineFrozen is what a room keeps from its creation and never changes: the
// seeds, the content's identity and transformations, and the request's fixed
// room inputs. What depends on the rule set — the Community table (field 10)
// and the unit limit it may set (field 6) — is not frozen: every composition
// resolves it again through the room's current rule set from the content's
// own Community table, the sources options carries, so Strict 3.1 has the
// zero table and the retail default limit, and a switch back finds the
// content's table again (session.NewOnlineMatchRequest).
type onlineFrozen struct {
	seeds   [2]uint32
	options session.SkirmishEntryOptions
	room    session.MatchRoomInputs
}

// onlineContentSources are the Community sources an online room resolves
// field 10 from: only the mounted content's own table, never the player's
// personal overrides or command line (§16.6.2). Every seat mounts the room's
// mod, so every seat reads the same table; the identity digest compares the
// resolved table at Ready.
func onlineContentSources(cs *contentSet) session.CommunitySources {
	if cs == nil || len(cs.gameplayFeatures) == 0 {
		return session.CommunitySources{}
	}
	return session.CommunitySources{Content: cs.gameplayFeatures}
}

// onlineCreationFrozen freezes a new room on the host's content: its mod,
// mutators, restriction records and set, its own Community table, and the
// room content (field 16) with the limits it compiles under (§16.8).
func onlineCreationFrozen(cs *contentSet, seeds [2]uint32, mutators content.Mutators, restrictions content.Restrictions, records []session.MatchUnitRestriction, roomContent []session.MatchContentEntry) onlineFrozen {
	view := session.MatchView{MinimumScale: 64, MaximumScale: 2048, FullMap: true}
	return onlineFrozen{
		seeds:   seeds,
		options: session.SkirmishEntryOptions{ContentLimits: onlineRoomLimits(cs, roomContent), Mutators: mutators, Restrictions: restrictions, CommunitySources: onlineContentSources(cs)},
		room: session.MatchRoomInputs{Mod: matchModOf(cs.mod), ContentProfile: cs.profile, UnitRestrictions: records, RoomContent: roomContent,
			PlayerView: view, SpectatorView: view, ReplayView: view,
			Policies: session.MatchPolicies{Revision: 1, Scheduling: 1, Pacing: 1, Drop: 1, Audience: 1, RejoinGraceMilliseconds: 90000}},
	}
}

// onlineFrozenOf is a base configuration's frozen part, as every seat reads
// it, with the Community sources of cs, the room's mounted content.
func onlineFrozenOf(cs *contentSet, r session.MatchConfigRequest) onlineFrozen {
	p := r.ContentProfile
	dirs := map[string]string{}
	for _, d := range p.Directories {
		dirs[d.From] = d.To
	}
	return onlineFrozen{
		seeds: [2]uint32{r.SimulationSeed, r.CRTSeed},
		options: session.SkirmishEntryOptions{
			ContentLimits:    content.Limits{Units: int(p.Units), Weapons: int(p.Weapons), TNTBytes: int64(p.TNTBytes), LOSBytes: int64(p.LOSBytes)},
			Mutators:         r.Mutators,
			CommunitySources: onlineContentSources(cs),
		},
		room: session.MatchRoomInputs{Mod: r.Mod, ContentProfile: p.Name, ContentDirectories: dirs,
			UnitRestrictions: append([]session.MatchUnitRestriction(nil), r.UnitRestrictions...),
			RoomContent:      append([]session.MatchContentEntry(nil), r.RoomContent...),
			PlayerView:       r.PlayerView, SpectatorView: r.SpectatorView, ReplayView: r.ReplayView, Policies: r.Policies,
			GeneratedMap: bytes.Clone(r.GeneratedMap)},
	}
}

// onlineConfig resolves a room configuration on cs and its catalog: the
// settings, with their rule set and computers, and seats through the
// session's online request, at the schema the map-entry code selects for its
// rows, with the frozen part carried unchanged. The rule set's Community table,
// unit limit and builder defaults are resolved by the request.
func onlineConfig(cs *contentSet, cat *content.Catalog, settings onlineSettings, seats []session.OnlineSeat, frozen onlineFrozen) (session.EffectiveMatchConfig, error) {
	var fs vfs.FSOps
	if cs != nil {
		fs = cs.fs
	}
	return onlineConfigOn(fs, cat, settings, seats, frozen)
}

// onlineConfigOn is onlineConfig reading the map's schema from fs and the
// sides from cat: at Ready a room that names its content composes its final
// configuration from the room's own mount and catalog (§16.8), so no seat's
// other archives or loose files can change it.
func onlineConfigOn(fs vfs.FSOps, cat *content.Catalog, settings onlineSettings, seats []session.OnlineSeat, frozen onlineFrozen) (session.EffectiveMatchConfig, error) {
	setup := session.OnlineMatchSetup{Rules: settings.rules, Survival: settings.survival, MapName: settings.mapName, Seats: seats, Computers: settings.computers,
		SimSeed: frozen.seeds[0], CRTSeed: frozen.seeds[1], SideCount: len(session.OnlineSides(cat)), Resources: onlineRoomResources(settings), UnitLimit: settings.unitLimit}
	if settings.survival {
		setup.SurvivalOptions = session.SurvivalOptions{Enabled: true, Pace: settings.pace, NoAir: settings.noAir, NoNaval: settings.noNaval}
	}
	schema, err := onlineMapSchema(fs, cat, settings.mapName, setup.Rows())
	if err != nil {
		return session.EffectiveMatchConfig{}, err
	}
	room := frozen.room
	room.MapSchema = schema
	request, err := newOnlineMatchRequest(setup, frozen.options, room)
	if err != nil {
		return session.EffectiveMatchConfig{}, err
	}
	// The standard options the setup does not carry. Survival ignores start
	// positions, as its single-player screen does (DESIGN_SURVIVAL §9).
	if !settings.survival {
		request.Location = settings.location
		// Version 1's rule shares a room's sight, so only the other choice is
		// written (required configuration extension 18).
		if settings.separateSight && onlineSeatRules(settings.rules).AlliedSightChoice() {
			request.AlliedSight = session.MatchAlliedSightSeparate
		}
	}
	request.CommanderDeath, request.Mapping, request.LineOfSight, request.LOSType = settings.commanderDeath, settings.mapping, settings.lineOfSight, settings.losType
	return session.ResolveMatchConfig(request)
}

// onlineSeatsOf are a lobby's present seats in ascending seat order, which is
// slot order, with their teams, sides, colours and names, and the local
// seat's slot. Survival has no teams. A seat without a name, or whose client
// cannot carry one (onlineLobbyName), takes the default "Player n".
func onlineSeatsOf(state relay.HostedLobbyState, local uint8, survival bool) ([]session.OnlineSeat, uint8, bool) {
	var seats []session.OnlineSeat
	slot, found := uint8(0), false
	for i := range state.Seats {
		seat := state.Seats[i]
		if !seat.Present {
			continue
		}
		if uint8(i) == local {
			slot, found = uint8(len(seats)), true
		}
		team := seat.Team
		if survival {
			team = 0
		}
		seats = append(seats, session.OnlineSeat{Team: team, Side: seat.Side, Color: seat.Color, Name: onlineLobbyName(seat)})
	}
	return seats, slot, found
}

// onlineLobbyName is the display name a seat's row carries: the name its hello
// gave, from a seat that speaks protocol version 8 (Chat), when the
// configuration admits it; "" otherwise, which composes as the default
// "Player n". Every seat reads the same lobby state, so every seat composes
// the same names.
func onlineLobbyName(seat relay.HostedSeatState) string {
	if !seat.Chat || seat.Name == "" || session.ValidateOnlineName(seat.Name) != nil {
		return ""
	}
	return seat.Name
}

// onlineDefaultName is the name the configuration gives slot's human row when
// it has none (session.NewOnlineMatchRequest).
func onlineDefaultName(slot int) string { return "Player " + strconv.Itoa(slot+1) }

// onlineRuleStages are the Rules control's stages, in the order of the
// Nanolathe screen's rules control (gameplayOptionModes).
var onlineRuleStages = [...]string{session.StrictRuleSetName, session.CommunityRuleSetName, session.ModernRuleSetName}

// onlineRulesName spells a room's rule set as the lobby keeps it: one of the
// three reserved names, with "" — Modern by the request's own contract — as
// Modern's name.
func onlineRulesName(rules string) string {
	if rules == "" {
		return session.ModernRuleSetName
	}
	return rules
}

// onlineRulesStage is the Rules control's stage for rules: 0 Strict 3.1, 1
// Community 3.9, 2 Modern; -1 for a set the lobby does not offer.
func onlineRulesStage(rules string) int {
	for stage, name := range onlineRuleStages {
		if name == onlineRulesName(rules) {
			return stage
		}
	}
	return -1
}

// onlineRoomRules is the rule set a new room starts on: the reserved base of
// the host's gameplay selection, a registered set's base standing in for it,
// raised to the mounted mod's minimum whether or not the host overrode its
// lock, since every seat of the room plays it.
func onlineRoomRules(selected gameplay.Mode, cs *contentSet) string {
	base := session.BaseModeOf(selected.Normalize())
	if lowest := onlineLowestRulesStage(cs); onlineRulesStage(string(base)) < lowest {
		return onlineRuleStages[lowest]
	}
	if onlineRulesStage(string(base)) < 0 {
		return session.ModernRuleSetName
	}
	return string(base)
}

// onlineLowestRulesStage is the lowest Rules stage the room's mod allows: its
// minimumGameplay's reserved base (mods.go), or Strict 3.1 when it states
// none. The lobby offers no stage below it, even to a host who overrode the
// mod's lock locally.
func onlineLowestRulesStage(cs *contentSet) int {
	if cs == nil {
		return 0
	}
	minimum, ok := modMinimumGameplay(cs.mod)
	if !ok {
		return 0
	}
	return max(onlineRulesStage(string(session.BaseModeOf(minimum))), 0)
}

// onlineNextRules is the Rules control's next stage after rules, stepping by
// delta and wrapping, past every stage below lowest.
func onlineNextRules(rules string, delta, lowest int) string {
	n := len(onlineRuleStages)
	stage := max(onlineRulesStage(rules), 0)
	for range n {
		stage = ((stage+delta)%n + n) % n
		if stage >= lowest {
			return onlineRuleStages[stage]
		}
	}
	return onlineRulesName(rules)
}

// onlineComputerCap is how many computers the room's rule set lets its host
// add (session.OnlineComputersPerHost): one under Strict 3.1, the room's seats
// otherwise. Only the host adds computers for now, so it caps the room.
func onlineComputerCap(rules string) int {
	n, err := session.OnlineComputersPerHost(onlineRulesName(rules))
	if err != nil {
		return 0
	}
	return n
}

// onlineOneTeam reports a skirmish whose players, the host's computers
// included, all share one team, which cannot start [08 R-SKIR-01 §12].
func onlineOneTeam(seats []session.OnlineSeat, computers []session.OnlineComputer) bool {
	teams := make([]uint8, 0, len(seats)+len(computers))
	for _, s := range seats {
		teams = append(teams, s.Team)
	}
	for _, c := range computers {
		teams = append(teams, c.Team)
	}
	if len(teams) < 2 || teams[0] == session.OnlineTeamNone {
		return false
	}
	for _, team := range teams[1:] {
		if team != teams[0] {
			return false
		}
	}
	return true
}

// onlineMinHumans is how many human players any online battle needs
// (session.NewOnlineMatchRequest).
const onlineMinHumans = 2

// onlinePlayerLimit is the most players, humans and computers together, a
// room's battle seats: Survival's three survivors, or a skirmish's map
// capacity (session.OnlineMapCapacity) within ten. A capacity of 0 is a map
// the lobby could not read, held to ten.
func onlinePlayerLimit(survival bool, capacity int) int {
	if survival {
		return session.OnlineSurvivalMaxSurvivors
	}
	if capacity <= 0 || capacity > session.SkirmishMaxPlayers {
		return session.SkirmishMaxPlayers
	}
	return capacity
}

// onlineMostComputers is how many computers a base configuration holds at
// most: the battle's limit less the two humans every battle needs, so the base
// with its two placeholders always validates and every computer can play.
func onlineMostComputers(survival bool, capacity int) int {
	return onlinePlayerLimit(survival, capacity) - onlineMinHumans
}

// onlineCanAddComputer reports whether the host, with computers already and
// humans players present, may add one more: the room must still have space
// for the two humans every battle needs.
func onlineCanAddComputer(survival bool, capacity, humans, computers int) bool {
	return computers+max(humans, onlineMinHumans) < onlinePlayerLimit(survival, capacity)
}

// onlineComputerColors are the colours the computers take when every seat
// composes the final configuration with these present seats, as
// session.NewOnlineMatchRequest resolves them: a computer keeps its stored
// colour when no seat, and no earlier computer keeping its own, holds it;
// each other computer, in stored order, takes the lowest colour nobody holds.
// The lobby shows these colours, so the rows show the battle's.
func onlineComputerColors(seats []session.OnlineSeat, computers []session.OnlineComputer) []uint8 {
	var held [relay.HostedColors]bool
	for _, s := range seats {
		if s.Color < relay.HostedColors {
			held[s.Color] = true
		}
	}
	colors := make([]uint8, len(computers))
	kept := make([]bool, len(computers))
	for k, c := range computers {
		if c.Color < relay.HostedColors && !held[c.Color] {
			held[c.Color], colors[k], kept[k] = true, c.Color, true
		}
	}
	for k := range computers {
		if kept[k] {
			continue
		}
		for c := range uint8(relay.HostedColors) {
			if !held[c] {
				held[c], colors[k] = true, c
				break
			}
		}
	}
	return colors
}

// onlineHumanCount is how many human rows a composed configuration seats: the
// online players, without the host's computers or Survival's attacker.
func onlineHumanCount(r session.MatchConfigRequest) int {
	n := 0
	for i := range r.Seats {
		if r.Seats[i].Role == session.MatchRoleHuman {
			n++
		}
	}
	return n
}

// onlineIdentityDigest is a seat's configuration-identity digest for Ready:
// SHA-256 over its final MatchJoin identity, encoded in the hello's field
// order under its own domain, with the advisory build zeroed
// (DESIGN_MULTIPLAYER §16.6.1, §16.7). Every seat that composed the same
// configuration from the same content reports the same digest.
func onlineIdentityDigest(id netproto.Identity) [32]byte {
	var w netproto.Writer
	w.Text("nanolathe/online-identity/1")
	w.U16(id.Protocol)
	w.Digest([netproto.DigestBytes]byte{})
	w.Digest(id.Content)
	w.Digest(id.Map)
	w.Text(id.Rules.Name)
	w.U8(id.Rules.Base)
	w.Digest(id.Rules.Community)
	w.Text(id.Mod.ID)
	w.Text(id.Mod.Version)
	w.Digest(id.Mod.Archive)
	w.Digest(id.Configuration)
	return sha256.Sum256(w.Bytes())
}
