package session

import (
	"fmt"
	"strings"

	"github.com/nanolathe-gg/nanolathe/formats"
	"github.com/nanolathe-gg/nanolathe/internal/ai"
	"github.com/nanolathe-gg/nanolathe/internal/content"
	"github.com/nanolathe-gg/nanolathe/internal/gameplay"
	"github.com/nanolathe-gg/nanolathe/internal/mission"
	"github.com/nanolathe-gg/nanolathe/vfs"
)

// The online lobby's configuration (DESIGN_MULTIPLAYER §16.6). Every value
// below is Nanolathe lobby policy, not a retail record: the rule sets a room
// offers, the seat-to-row mapping, the display-name rule and the default
// names, the colour rule and the team numbering.

// OnlineTeamNone is the lobby team of a seat on no team. Teams 1..5 are the
// configuration's ally groups 0..4; none is the unassigned group 5.
const OnlineTeamNone = 0

// OnlineMaxTeam is the highest lobby team number.
const OnlineMaxTeam = 5

// onlineColors is how many player colours a seat may hold, the configuration
// row's 0..9.
const onlineColors = 10

// OnlineSurvivalMaxSurvivors is how many human survivors an online Survival
// battle seats: the single-player survivor layout's human and buddy rows
// (DESIGN_SURVIVAL §4.1), each a human online.
const OnlineSurvivalMaxSurvivors = 1 + SurvivalMaxBuddies

// OnlineNameMaxBytes is the longest online display name, the configuration
// nickname's limit (DESIGN_MULTIPLAYER §8.6 player row 1).
const OnlineNameMaxBytes = matchNicknameMaxBytes

// OnlineSeat is one present lobby seat, in slot order (DESIGN_MULTIPLAYER
// §16.6). Team is OnlineTeamNone or 1..OnlineMaxTeam; Survival ignores it.
// Side indexes the frozen catalog's sides in their compiled order, the order
// OnlineSides names them. Color is the player's colour, 0..9, held by no
// other seat. Name is the player's display name, which ValidateOnlineName
// admits, or "" for the default "Player n" of slot n-1.
type OnlineSeat struct {
	Team  uint8
	Side  uint8
	Color uint8
	Name  string
}

// ValidateOnlineName reports whether name may be an online player's display
// name: 1..OnlineNameMaxBytes bytes of printable ASCII (0x20..0x7E) without
// '<' or '>', which frame a speaker in a chat line, and without a leading or
// trailing space. The empty name is refused here; a seat that has none takes
// its default in NewOnlineMatchRequest.
func ValidateOnlineName(name string) error {
	return validateOnlineName("name", name)
}

func validateOnlineName(path, name string) error {
	ok := len(name) >= 1 && len(name) <= OnlineNameMaxBytes && name[0] != ' ' && name[len(name)-1] != ' '
	for i := 0; ok && i < len(name); i++ {
		c := name[i]
		ok = c >= 0x20 && c <= 0x7e && c != '<' && c != '>'
	}
	if !ok {
		return matchFieldError(path, fmt.Sprintf("a display name of 1..%d printable ASCII bytes without '<', '>' or a leading or trailing space", OnlineNameMaxBytes))
	}
	return nil
}

// onlineRuleSet is the reserved rule set an online room names (§16.6): ""
// is Modern, and otherwise the name must be Strict 3.1's, Community 3.9's or
// Modern's. A set a mod registered is not offered online.
func onlineRuleSet(path, rules string) (RuleSet, error) {
	switch rules {
	case "":
		return ModernRuleSet(), nil
	case StrictRuleSetName:
		return StrictRuleSet(), nil
	case CommunityRuleSetName:
		return CommunityRuleSet(), nil
	case ModernRuleSetName:
		return ModernRuleSet(), nil
	}
	return RuleSet{}, matchFieldError(path, fmt.Sprintf("an online rule set, %q (or \"\" for it), %q or %q; got %q", ModernRuleSetName, StrictRuleSetName, CommunityRuleSetName, rules))
}

// OnlineComputersPerHost is how many computers one human may add to an
// online room under rules, as the set's seat seam answers
// (SeatRules.ComputerSeatsPerHuman, DESIGN_MULTIPLAYER §6.6, §15 Q23): one
// under Strict 3.1 and up to the available seats under Community 3.9 and
// Modern. rules is spelt as OnlineMatchSetup.Rules is. Only the room host
// adds computers, so it is also the most computers a room holds.
func OnlineComputersPerHost(rules string) (int, error) {
	set, err := onlineRuleSet("rules", rules)
	if err != nil {
		return 0, err
	}
	return matchComputersPerHost(set), nil
}

// OnlineComputer is one computer row the room host added to its base
// configuration (DESIGN_MULTIPLAYER §6.6): its lobby team (as OnlineSeat's,
// ignored in Survival), side, stored colour, controller and difficulty, 0
// easy, 1 medium or 2 hard. Only the host adds computers, so every one is
// hosted by seat 0 and borrows its perspective.
type OnlineComputer struct {
	Team  uint8
	Side  uint8
	Color uint8
	// Kind is the computer's controller: Classic plays the bound rule set's
	// own planner, Modern the Modern AI computer player.
	Kind       ai.Controller
	Difficulty uint8
}

// OnlineMatchSetup is what a lobby decides beyond the host's frozen content:
// the rule set, the game type, map, seats with their teams, sides and names,
// the host's computers, the host's seed pair and, for Survival, its options.
// Every seat is a human.
type OnlineMatchSetup struct {
	// Rules names the room's rule set: "" or Modern's name for Modern,
	// otherwise Strict 3.1's or Community 3.9's (StrictRuleSetName,
	// CommunityRuleSetName). The empty value builds exactly the request a
	// Modern room always has.
	Rules    string
	Survival bool
	MapName  string
	Seats    []OnlineSeat
	// Computers are the host's computer rows in their stored order, as
	// OnlineComputersOf reads them from the room's base configuration. They
	// follow the seats, so a human keeps its relay slot as its row.
	Computers        []OnlineComputer
	SimSeed, CRTSeed uint32
	SurvivalOptions  SurvivalOptions
	// SideCount is how many sides the frozen catalog defines,
	// len(OnlineSides(cat)). Every seat's Side must be below it.
	SideCount int
	// Resources is a skirmish room's starting metal and energy for every
	// row, SkirmishMinResources up to the rule set's MaxStartingResources;
	// zero is the skirmish default. Survival keeps the default (Nanolathe online policy: the
	// skirmish screen's per-row resources, set room-wide by the host).
	Resources int
	// UnitLimit is the room's per-player unit limit, 20..3276; zero is the
	// rule set's default. It is the host's choice, layered as a player's
	// unit-limit override is offline: Strict 3.1 takes it as the setup's
	// limit, Modern and Community 3.9 as the top Community source.
	UnitLimit int
}

// Rows is the configuration's row count for the setup: one human row per
// seat, one computer row per computer and, in Survival, the attacker row
// after them. It is the player count the map-entry code selects the map's
// schema for (OnlineMapSchema); in a skirmish it is also the count the map's
// start positions must hold (OnlineMapCapacity).
func (s OnlineMatchSetup) Rows() int {
	if s.Survival {
		return len(s.Seats) + len(s.Computers) + 1
	}
	return len(s.Seats) + len(s.Computers)
}

// NewOnlineMatchRequest builds the match configuration request for an
// online lobby: one human row per seat in slot order, then one computer row
// per computer in its stored order, and, for Survival, the attacker row as
// SurvivalConfigFor builds it. A human row carries the participant identity
// whose first byte is its slot plus one (room's own Participants are not
// read), the seat's display name as its nickname — "Player n" for slot n-1
// when it has none — the seat's side and colour, and the room's
// resources. The nickname is configuration text every seat agrees through
// the digest; battle entry names the human's player record with it. A
// computer row is hosted by seat 0 and carries its controller, its own
// difficulty, its side and an empty nickname. Every skirmish row starts with
// setup.Resources metal and energy, the default when it is zero. A skirmish row's ally group is its team's (team t is
// group t-1, no team is the unassigned group); every survivor, computer
// survivors included, shares the Survival team.
//
// Colours resolve here, for every seat alike: the humans' colours are their
// own and must differ; a computer keeps its stored colour when no human and
// no earlier computer keeping its own holds it, and otherwise, in stored
// order, takes the lowest colour no row holds; the attacker then takes the
// first colour no survivor holds, red when free (SurvivalConfigFor,
// DESIGN_SURVIVAL §4.1). A human-only setup builds exactly the rows it always
// has.
//
// The rule set is setup.Rules, one of the three reserved sets. The request
// names it and its base, resolves the Community table through it — Strict
// 3.1's is the zero table whatever the sources, Community 3.9 and Modern
// layer the sources as NewMatchConfigRequest does — and gives each human row
// the set's default builder options unless options carries a preference. The
// rule words are the single-player skirmish defaults, as DirectSkirmishConfig
// writes them, and so is the unit limit unless setup.UnitLimit names one,
// which also overrides the Community table's; options and room are as
// NewMatchConfigRequest takes them. room.MapSchema must be the schema the
// map-entry code selects for setup.Rows() players; OnlineMapSchema resolves
// it.
//
// A skirmish seats 2..10 humans and at most ten rows, and refuses one team
// holding every row [08 R-SKIR-01 §12]; whether the map offers that many
// start positions is the lobby's cap (OnlineMapCapacity), which composition
// checks again. Survival seats 2..3 human survivors and at most three
// survivors in all. A rule set other than the three, more computers than
// OnlineComputersPerHost allows, a display name ValidateOnlineName refuses, a
// colour above 9, or one two seats share, is refused.
func NewOnlineMatchRequest(setup OnlineMatchSetup, options SkirmishEntryOptions, room MatchRoomInputs) (MatchConfigRequest, error) {
	set, err := onlineRuleSet("setup.rules", setup.Rules)
	if err != nil {
		return MatchConfigRequest{}, err
	}
	n := len(setup.Seats)
	most := SkirmishMaxPlayers
	if setup.Survival {
		most = OnlineSurvivalMaxSurvivors
	}
	if n < matchMinSeats || n > most {
		return MatchConfigRequest{}, matchFieldError("setup.seats", fmt.Sprintf("%d..%d seats", matchMinSeats, most))
	}
	// A room's starting resources share the skirmish screen's bounds under
	// the room's rules (SeatRules.MaxStartingResources).
	if most := set.Seats.MaxStartingResources(); setup.Resources != 0 && (setup.Resources < SkirmishMinResources || setup.Resources > most) {
		return MatchConfigRequest{}, matchFieldError("setup.resources", fmt.Sprintf("0 for the default or %d..%d under rule set %q", SkirmishMinResources, most, set.Name))
	}
	metal, energy := SkirmishDefaultMetal, SkirmishDefaultEnergy
	if setup.Resources != 0 && !setup.Survival {
		metal, energy = setup.Resources, setup.Resources
	}
	if n+len(setup.Computers) > most {
		return MatchConfigRequest{}, matchFieldError("setup.computers", fmt.Sprintf("at most %d players, seats and computers together", most))
	}
	// Every computer is the room host's (§6.6).
	if perHost := matchComputersPerHost(set); len(setup.Computers) > perHost {
		return MatchConfigRequest{}, matchFieldError("setup.computers", fmt.Sprintf("at most %d computer(s) added by the room host under rule set %q", perHost, set.Name))
	}
	if setup.SideCount < 1 || setup.SideCount > 256 {
		return MatchConfigRequest{}, matchFieldError("setup.sideCount", "the frozen catalog's side count, len(OnlineSides(cat)), 1..256")
	}
	if strings.TrimSpace(setup.MapName) == "" {
		return MatchConfigRequest{}, matchFieldError("setup.mapName", "a map name")
	}
	cfg := DirectSkirmishConfig(setup.MapName)
	if setup.UnitLimit != 0 {
		if setup.UnitLimit < matchMinUnitLimit || setup.UnitLimit > matchMaxUnitLimit {
			return MatchConfigRequest{}, matchFieldError("setup.unitLimit", fmt.Sprintf("0 for the default or %d..%d", matchMinUnitLimit, matchMaxUnitLimit))
		}
		cfg.UnitLimit = setup.UnitLimit
		limit := setup.UnitLimit
		options.CommunitySources.Player.UnitLimit = &limit
	}
	cfg.Gameplay = gameplay.Mode(set.Name)
	cfg.RNGSimSeed, cfg.RNGCrtSeed = setup.SimSeed, setup.CRTSeed
	players := make([]SkirmishPlayer, n, n+len(setup.Computers))
	for i, seat := range setup.Seats {
		path := fmt.Sprintf("setup.seats[%d]", i)
		if seat.Team > OnlineMaxTeam {
			return MatchConfigRequest{}, matchFieldError(path+".team", fmt.Sprintf("%d for none or 1..%d", OnlineTeamNone, OnlineMaxTeam))
		}
		if int(seat.Side) >= setup.SideCount {
			return MatchConfigRequest{}, matchFieldError(path+".side", fmt.Sprintf("a side below the catalog's %d sides", setup.SideCount))
		}
		if seat.Color >= onlineColors {
			return MatchConfigRequest{}, matchFieldError(path+".color", fmt.Sprintf("0..%d", onlineColors-1))
		}
		for j := range i {
			if setup.Seats[j].Color == seat.Color {
				return MatchConfigRequest{}, matchFieldError(path+".color", fmt.Sprintf("a colour no other seat holds, not seat %d's", j))
			}
		}
		name := fmt.Sprintf("Player %d", i+1)
		if seat.Name != "" {
			if err := validateOnlineName(path+".name", seat.Name); err != nil {
				return MatchConfigRequest{}, err
			}
			name = seat.Name
		}
		players[i] = SkirmishPlayer{
			Controller: SkirmishControllerHuman,
			Side:       int(seat.Side),
			Color:      int(seat.Color),
			AllyGroup:  onlineAllyGroup(seat.Team),
			Metal:      metal,
			Energy:     energy,
			Nickname:   name,
		}
		room.Participants[i] = MatchParticipantID{byte(i + 1)}
	}
	var difficulties [SkirmishMaxPlayers]uint8
	colors, err := onlineComputerColors(setup)
	if err != nil {
		return MatchConfigRequest{}, err
	}
	for k, c := range setup.Computers {
		path := fmt.Sprintf("setup.computers[%d]", k)
		if c.Team > OnlineMaxTeam {
			return MatchConfigRequest{}, matchFieldError(path+".team", fmt.Sprintf("%d for none or 1..%d", OnlineTeamNone, OnlineMaxTeam))
		}
		if int(c.Side) >= setup.SideCount {
			return MatchConfigRequest{}, matchFieldError(path+".side", fmt.Sprintf("a side below the catalog's %d sides", setup.SideCount))
		}
		if c.Kind != ai.ControllerClassic && c.Kind != ai.ControllerModern {
			return MatchConfigRequest{}, matchFieldError(path+".kind", "Classic or Modern")
		}
		if c.Difficulty > 2 {
			return MatchConfigRequest{}, matchFieldError(path+".difficulty", "0 easy, 1 medium or 2 hard")
		}
		difficulties[n+k] = c.Difficulty
		players = append(players, SkirmishPlayer{
			Controller: SkirmishControllerComputer,
			Side:       int(c.Side),
			Color:      int(colors[k]),
			AllyGroup:  onlineAllyGroup(c.Team),
			Metal:      metal,
			Energy:     energy,
			AI:         c.Kind,
		})
	}
	rows := len(players)
	for i := n; i < len(room.Participants); i++ {
		room.Participants[i] = MatchParticipantID{}
	}
	for i := range cfg.Players {
		cfg.Players[i] = SkirmishPlayer{}
	}
	cfg.NumPlayers = rows
	if setup.Survival {
		layout := SurvivalConfigFor(setup.MapName, players, setup.SurvivalOptions)
		cfg.Survival = layout.Survival
		cfg.NumPlayers = rows + 1
		for i := range players {
			players[i].AllyGroup = layout.Players[i].AllyGroup
		}
		cfg.Players[rows] = layout.Players[rows]
	}
	copy(cfg.Players[:rows], players)
	return newMatchConfigRequest(cfg, options, room, &difficulties)
}

// onlineComputerColors resolves the computers' colours against the seats'
// (NewOnlineMatchRequest): a stored colour no human holds, and no earlier
// computer keeping its own, is kept; each other computer, in stored order,
// takes the lowest colour no seat or computer holds. Ten rows at most never
// run out of the ten colours.
func onlineComputerColors(setup OnlineMatchSetup) ([]uint8, error) {
	var held [onlineColors]bool
	for _, seat := range setup.Seats {
		if seat.Color < onlineColors {
			held[seat.Color] = true
		}
	}
	colors := make([]uint8, len(setup.Computers))
	kept := make([]bool, len(setup.Computers))
	for k, c := range setup.Computers {
		if c.Color >= onlineColors {
			return nil, matchFieldError(fmt.Sprintf("setup.computers[%d].color", k), fmt.Sprintf("0..%d", onlineColors-1))
		}
		if !held[c.Color] {
			held[c.Color], colors[k], kept[k] = true, c.Color, true
		}
	}
	for k := range setup.Computers {
		if kept[k] {
			continue
		}
		for c := uint8(0); c < onlineColors; c++ {
			if !held[c] {
				held[c], colors[k] = true, c
				break
			}
		}
	}
	return colors, nil
}

// OnlineComputersOf reads the computer rows of a room's base configuration
// in their stored order, the rows every seat composes after its present
// humans (DESIGN_MULTIPLAYER §16.6): each row's team from its ally group
// (group g is team g+1, the unassigned group no team), side, stored colour,
// controller and difficulty. Survival's survivor team reads as no team.
// Rows of other roles are skipped.
func OnlineComputersOf(r MatchConfigRequest) []OnlineComputer {
	var out []OnlineComputer
	for i := range r.Seats {
		seat := &r.Seats[i]
		if seat.Role != MatchRoleComputer {
			continue
		}
		team := uint8(OnlineTeamNone)
		if r.SessionKind == MatchOnlineSkirmish && seat.AllyGroup < SkirmishDefaultAllyGroup {
			team = seat.AllyGroup + 1
		}
		out = append(out, OnlineComputer{Team: team, Side: seat.Side, Color: seat.Color, Kind: seat.ComputerKind, Difficulty: seat.Difficulty})
	}
	return out
}

// onlineAllyGroup is a lobby team's ally group: team t is group t-1 and no
// team the unassigned group.
func onlineAllyGroup(team uint8) int {
	if team == OnlineTeamNone {
		return SkirmishDefaultAllyGroup
	}
	return int(team) - 1
}

// OnlineMapCapacity is the most players an online skirmish on mapName can
// seat: the largest start-position count among its network schemas in the
// compiled catalog's map header, at most 10. Survival ignores start
// positions.
func OnlineMapCapacity(cat *content.Catalog, mapName string) (int, error) {
	if cat == nil {
		return 0, fmt.Errorf("nanolathe: online map capacity: logical path %s, providers searched [catalog], expected a compiled catalog", mapName)
	}
	header := cat.Maps[content.CanonicalKey(mapName)]
	if header == nil {
		return 0, fmt.Errorf("nanolathe: online map capacity: logical path %s, providers searched [catalog maps], expected a compiled map header", mapName)
	}
	best := 0
	for _, schema := range header.Schemas {
		if formats.NetworkSchemaRank(schema.Type) != 0 && schema.StartPosCount > best {
			best = schema.StartPosCount
		}
	}
	if best == 0 {
		return 0, fmt.Errorf("nanolathe: online map capacity: logical path %s, providers searched [catalog map schemas], expected a network schema with start positions", header.LogicalOTA)
	}
	return min(best, SkirmishMaxPlayers), nil
}

// OnlineMapSchema is the configuration's MapSchema for mapName and rows
// players (OnlineMatchSetup.Rows): the index, in the compiled catalog's map
// header, of the network schema the map-entry code selects for that player
// count, which admission requires (ValidateMatchInputs).
func OnlineMapSchema(fs vfs.FSOps, cat *content.Catalog, mapName string, rows int) (uint32, error) {
	if fs == nil || cat == nil {
		return 0, fmt.Errorf("nanolathe: online map schema: logical path %s, providers searched [content], expected a mounted file system and its compiled catalog", mapName)
	}
	m, err := mission.LoadWithType(fs, mission.TypeSkirmish, mapName, 0, rows, nil)
	if err != nil {
		return 0, err
	}
	header := cat.Maps[content.CanonicalKey(m.TerrainKey)]
	if header == nil {
		return 0, fmt.Errorf("nanolathe: online map schema: logical path %s, providers searched [catalog maps], expected a compiled map header", m.TerrainKey)
	}
	index := mapSchemaIndex(header, m.Schema.Name)
	if int(index) >= len(header.Schemas) {
		return 0, fmt.Errorf("nanolathe: online map schema: logical path %s, providers searched [catalog map schemas], expected the selected schema %q", header.LogicalOTA, m.Schema.Name)
	}
	return index, nil
}

// OnlineSides names the frozen catalog's sides in index order, the order an
// OnlineSeat's Side counts: each side's authored name, such as ARM or CORE,
// or "" for a side without one.
func OnlineSides(cat *content.Catalog) []string {
	if cat == nil {
		return nil
	}
	names := make([]string, len(cat.Sides))
	for i, side := range cat.Sides {
		if side != nil {
			names[i] = strings.TrimSpace(side.Name)
		}
	}
	return names
}
