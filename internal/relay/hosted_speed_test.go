package relay

import (
	"testing"
	"time"
)

func TestHostedTickIntervalMatchesNormalSpeed(t *testing.T) {
	if got := hostedTickInterval(HostedNormalSpeed); got != localTickInterval {
		t.Fatalf("speed 10 interval %v, want the normal %v", got, localTickInterval)
	}
	if got, want := hostedTickInterval(HostedMaxSpeed), localTickInterval/2; got < want || got > want+1 {
		t.Fatalf("speed 20 interval %v, want half of %v", got, localTickInterval)
	}
	if hostedTickInterval(0) != localTickInterval || hostedTickInterval(21) != localTickInterval {
		t.Fatal("an out-of-range speed must pace at normal")
	}
}

// A speed request reaches every seat as a note, and the relay then seals at
// the new rate (DESIGN_MULTIPLAYER §4.4).
func TestHostedSpeedRequestChangesGrantRate(t *testing.T) {
	s := listenHostedTest(t, HostedConfig{InsecureLoopback: true}, hostedDefaultTimeouts)
	clients, _ := hostedTestPair(t, s)
	readLocalPair(t, clients)
	if err := clients[1].RequestSpeed(HostedMaxSpeed); err != nil {
		t.Fatal(err)
	}
	// Let the note pass and the room settle into the new rate before timing.
	for range 5 {
		readLocalPair(t, clients)
	}
	for i, c := range clients {
		if c.Speed() != HostedMaxSpeed {
			t.Fatalf("seat %d speed %d, want %d", i, c.Speed(), HostedMaxSpeed)
		}
		n, ok := c.TakeSpeedNote()
		if !ok || n.Seat != 1 || n.Speed != HostedMaxSpeed {
			t.Fatalf("seat %d note %+v %v, want seat 1 at speed 20", i, n, ok)
		}
		if _, ok := c.TakeSpeedNote(); ok {
			t.Fatalf("seat %d took one note twice", i)
		}
	}
	// Twenty grants take 667 ms at normal speed and 333 ms at speed 20. The
	// room may lead acknowledgements by 30 ticks, so 20 more stay in bounds.
	start := time.Now()
	for range 20 {
		readLocalPair(t, clients)
	}
	if elapsed := time.Since(start); elapsed > 550*time.Millisecond {
		t.Fatalf("20 grants at speed 20 took %v, want about 333ms", elapsed)
	}
}

func TestHostedSpeedRequestRefusesOutOfRange(t *testing.T) {
	var c LocalClient
	c.version = hostedVersion
	for _, speed := range []uint8{0, 21} {
		if err := c.RequestSpeed(speed); err == nil {
			t.Fatalf("speed %d was accepted", speed)
		}
	}
	if _, err := decodeHostedSpeedRequest(encodeHostedSpeedRequest(0)); err == nil {
		t.Fatal("relay accepted speed 0")
	}
	n := HostedSpeedNote{Seat: 3, Speed: 7}
	if got, err := decodeHostedSpeedNote(encodeHostedSpeedNote(n)); err != nil || got != n {
		t.Fatalf("note round trip %+v %v", got, err)
	}
}
