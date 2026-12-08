package session

import (
	"testing"

	"github.com/nanolathe-gg/nanolathe/internal/content"
	"github.com/nanolathe-gg/nanolathe/internal/orders"
	"github.com/nanolathe-gg/nanolathe/internal/pool"
)

func TestCommunityHUDPublicationFallbacksAndLinks(t *testing.T) {
	s := newLoopTestSession(t, 0)
	def := *s.Catalog.Units["armcom"]
	def.TransportCapacity = 3
	def.Weapon1Def = &content.WeaponDef{Stockpile: true}
	def.Weapon2Def = &content.WeaponDef{ReloadTime: 0, ReloadBar: true}
	def.Weapon3Def = nil
	h, err := s.Units.Create(&def, 0, 100<<16, 0, 100<<16)
	if err != nil {
		t.Fatal(err)
	}
	childH, err := s.Units.Create(&def, 0, 110<<16, 0, 100<<16)
	if err != nil {
		t.Fatal(err)
	}
	u, child := s.Units.Unit(h), s.Units.Unit(childH)
	u.Slots[0].Ammo = 257 // The display sums the source byte, not the widened counter.
	u.Slots[1].Weapon = &content.WeaponDef{ReloadTime: 90, Stockpile: true}
	u.Slots[1].Reload = 35
	u.Slots[2].Weapon = &content.WeaponDef{Stockpile: true}
	u.Slots[2].Ammo = 4
	orders.QueueForUnit(u).CoalesceTail(orders.Lookup("BuildWeapon"), orders.Node{Param2: 7})
	u.Attachment.Cargo = []pool.Handle{childH, h}
	child.Attachment.Carrier = h
	got := s.publishCommunityHUD(u)
	if got.StockpileCount != 5 || got.StockpileQueued != 7 || got.TransportCount != 1 || got.TransportCapacity != 3 {
		t.Fatalf("published counters %+v", got)
	}
	if w := got.Weapons[1]; !w.Tagged || !w.Stockpile || w.ReloadTime != 90 || w.Reload != 35 {
		t.Fatalf("independent authored/live fallbacks %+v", w)
	}
	// Publication owns a value copy; later queue and attachment changes cannot
	// mutate the already-published operands.
	orders.QueueForUnit(u).Secondary()[0].Param2 = 2
	child.Attachment.Carrier = 0
	if got.StockpileQueued != 7 || got.TransportCount != 1 {
		t.Fatal("publication retained mutable state")
	}
}

// TestCommunityReloadTagMatchesNameSet locks the slot-table read of the
// Community reload tag to the name set it stands for: catalog records, a
// record whose name another tagged record shares, records sharing a slot, a
// gap in the slots, and weapons the catalog does not hold.
func TestCommunityReloadTagMatchesNameSet(t *testing.T) {
	weapon := func(key, name string, id int32, tagged bool) *content.WeaponDef {
		w := &content.WeaponDef{DefinitionHeader: content.DefinitionHeader{CanonicalKey: key}, ReloadBar: tagged}
		w.Name, w.ID = name, id
		return w
	}
	records := []*content.WeaponDef{
		weapon("a", "alpha", 0, true),
		weapon("b", "beta", 1, false),
		weapon("c", "alpha", 2, false), // untagged record, tagged name
		weapon("d", "delta", 4, false), // slot 3 is empty
		weapon("e", "echo", 4, true),   // shares slot 4
		weapon("f", "foxtrot", -1, true),
	}
	cat := &content.Catalog{Weapons: map[string]*content.WeaponDef{}}
	for _, w := range records {
		cat.Weapons[w.CanonicalKey] = w
	}
	s := &Session{Catalog: cat}
	names := s.communityReloadNames()
	probes := append([]*content.WeaponDef(nil), records...)
	probes = append(probes,
		weapon("x", "alpha", 1, false),    // a foreign record at a used slot
		weapon("y", "beta", 3, false),     // a foreign record at the empty slot
		weapon("z", "echo", 99, false),    // past the table
		weapon("w", "zulu", 0, false),     // an untagged foreign name
		weapon("v", "foxtrot", -1, false), // a tagged name with no slot
	)
	for _, w := range probes {
		if got, want := s.reloadTagged(names, w), names[w.Name]; got != want {
			t.Fatalf("weapon %s (%s, slot %d): tag %v, name set %v", w.CanonicalKey, w.Name, w.ID, got, want)
		}
	}
}
