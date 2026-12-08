package frame

import "testing"

// TestResetEmptiesTheStripChannel locks the publication contract for the
// strip channel: every committed frame carries the strip records of its own
// tick and none of the previous one's. The channel is rebuilt from the live
// table at every publication [03 R-STRIP-01 §2][I6], so a slot that kept last
// tick's records would draw sub-records the sweep has already destroyed.
//
// The capacity is retained, like every other slice on the frame: the mirror
// runs once a tick for the life of a battle. The bodies beneath the length
// are left as they were; the session's strip writer stores every field of
// every view it publishes, which its own test locks against stale slots
// (internal/session TestWriteStripViewsWritesEveryField).
func TestResetEmptiesTheStripChannel(t *testing.T) {
	f := &Frame{}
	f.Strips = append(f.Strips,
		StripView{Strip: 4, Family: StripFamilyVentSteam, Bank: "fx", Entry: "smoke 1"},
		StripView{Strip: 6, Family: StripFamilyNano, Fill: 0xa3},
		StripView{Strip: 9, Family: StripFamilySmokePuff, Bank: "fx", Entry: "smoke 2"},
	)
	capacity := cap(f.Strips)

	f.Reset()

	if len(f.Strips) != 0 {
		t.Fatalf("Reset left %d strip records on the frame", len(f.Strips))
	}
	if cap(f.Strips) != capacity {
		t.Fatalf("Reset dropped the strip channel's capacity: %d, want %d", cap(f.Strips), capacity)
	}
}
