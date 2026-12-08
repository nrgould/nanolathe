package movement

import (
	"crypto/sha256"
	"encoding/hex"
	"go/ast"
	"go/parser"
	"go/printer"
	"go/token"
	"math/rand/v2"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/nanolathe-gg/nanolathe/internal/orders"
	"github.com/nanolathe-gg/nanolathe/internal/path"
	"github.com/nanolathe-gg/nanolathe/internal/pool"
)

// moveRows is everything DeactivateMove can write for one handle, as values,
// row lengths included because a write may grow a row.
type moveRows struct {
	request         bool
	sessionsLen     int
	session         *pathWorkingSet
	route           *Route
	failuresLen     int
	failure         *PathFailure
	activeNil       bool
	activeLen       int
	active          *activeMove
	unreachableLen  int
	unreachable     unreachableCert
	unreachableLive int
	pocketsLen      int
	pocket          pocketCert
	pocketLive      int
	jamLen          int
	jam             jamRelease
	arrivalNil      bool
	arrivalLen      int
	arrival         *arrivalHandle
}

func snapshotMoveRows(s *System, h pool.Handle) moveRows {
	r := moveRows{
		request:         s.Scheduler.HasRequest(h),
		sessionsLen:     len(s.sessions),
		session:         handleRow(s.sessions, h),
		failuresLen:     len(s.pathFailures),
		failure:         handleRow(s.pathFailures, h),
		activeNil:       s.activeOrders == nil,
		activeLen:       len(s.activeOrders),
		active:          handleRow(s.activeOrders, h),
		unreachableLen:  len(s.unreachable),
		unreachable:     handleRow(s.unreachable, h),
		unreachableLive: s.unreachableLive,
		pocketsLen:      len(s.pockets),
		pocket:          handleRow(s.pockets, h),
		pocketLive:      s.pocketLive,
		jamLen:          len(s.jamReleases),
		jam:             handleRow(s.jamReleases, h),
		arrivalNil:      s.arrivalHandles == nil,
		arrivalLen:      len(s.arrivalHandles),
		arrival:         handleRow(s.arrivalHandles, h),
	}
	if route := handleRow(s.Routes, h); route != nil {
		c := *route
		r.route = &c
	}
	return r
}

// moveHeld answers true exactly when DeactivateMove changes something, over
// randomized per-handle state: every row it clears, each held or not, short
// rows it grows, and fields it leaves alone. A row moveHeld forgot fails the
// "changed but not held" direction.
func TestMoveHeldMatchesDeactivateMove(t *testing.T) {
	rng := rand.New(rand.NewPCG(1, 2))
	coin := func() bool { return rng.IntN(4) == 0 }
	var held, idle int
	for trial := 0; trial < 20000; trial++ {
		s := NewSystem(nil, Profile{}, nil)
		h := pool.Handle(1 + rng.IntN(40))
		s.growHandleTables(int(h) - 1 + rng.IntN(3)) // sometimes short of h
		if coin() {
			s.pathProvider.requests[0] = map[pool.Handle]path.Request{h: {Unit: h}}
			s.pathProvider.setStaged(h, true)
		}
		if coin() && int(h) < len(s.sessions) {
			s.sessions[h] = &pathWorkingSet{}
		}
		if rng.IntN(3) != 0 {
			route := &Route{Dirty: true, Count: uint8(rng.IntN(3)), StaticRevision: uint64(rng.IntN(3))}
			if coin() {
				route.Active = true
			}
			if coin() {
				route.WantsRepath = true
			}
			if coin() {
				route.Status = path.Status(rng.IntN(3))
			}
			if coin() {
				route.Dirty = false
			}
			if coin() {
				route.LastRequestTick = uint32(rng.IntN(3))
			}
			if coin() {
				route.firstHold = uint32(rng.IntN(3))
			}
			route.firstPending = coin()
			setHandleRow(&s.Routes, h, route)
		}
		if coin() {
			setHandleRow(&s.pathFailures, h, &PathFailure{})
		}
		switch rng.IntN(4) {
		case 0:
			s.activeOrders = nil
		case 1:
			setHandleRow(&s.activeOrders, h, &activeMove{})
		}
		switch rng.IntN(4) {
		case 0:
			s.setUnreachable(h, unreachableCert{order: &orders.Node{}, since: 3})
		case 1:
			setHandleRow(&s.unreachable, h, unreachableCert{since: 7})
		}
		switch rng.IntN(4) {
		case 0:
			s.setPocket(h, pocketCert{order: &orders.Node{}})
		case 1:
			s.setPocket(h, pocketCert{grants: 1})
		}
		switch rng.IntN(4) {
		case 0:
			setHandleRow(&s.jamReleases, h, jamRelease{run: 2})
		case 1:
			setHandleRow(&s.jamReleases, h, jamRelease{until: 9, limit: 4})
		}
		switch rng.IntN(4) {
		case 0:
			s.arrivalHandles = nil
		case 1:
			setHandleRow(&s.arrivalHandles, h, &arrivalHandle{})
		}

		want := s.moveHeld(h)
		before := snapshotMoveRows(s, h)
		s.DeactivateMove(h)
		after := snapshotMoveRows(s, h)
		if changed := !reflect.DeepEqual(before, after); changed != want {
			t.Fatalf("trial %d handle %d: moveHeld = %v, DeactivateMove changed state = %v\nbefore %+v\nafter  %+v", trial, h, want, changed, before, after)
		}
		if s.moveHeld(h) {
			t.Fatalf("trial %d handle %d: moveHeld after DeactivateMove", trial, h)
		}
		if want {
			held++
		} else {
			idle++
		}
	}
	if held == 0 || idle == 0 {
		t.Fatalf("trials covered held=%d idle=%d; both answers must be exercised", held, idle)
	}
}

// moveHeld restates what DeactivateMove and its callees write. Their source is
// pinned here, so an edit to any of them fails this test until moveHeld (in
// move_idle.go) is reviewed against it and the pin is updated.
func TestMoveHeldLocksDeactivateMove(t *testing.T) {
	pinned := map[string]string{
		"movement (*System).DeactivateMove":      "7aef8874b4df06a9",
		"movement (*System).CancelPathRequest":   "02130d94bd414a29",
		"movement (*System).dropPathSession":     "0224ea0fcaa686ae",
		"movement (*System).clearPathState":      "6a1de15540287e51",
		"movement (*System).invalidatePathState": "19b96006063a869f",
		"movement (*System).ClearPathFailure":    "d3a541fd27799c98",
		"movement (*System).clearUnreachable":    "0a2d265391489e75",
		"movement (*System).clearPocket":         "d2cb621d44894599",
		"movement (*System).resetJamRun":         "0af50d68a49f5ad3",
		"movement setHandleRow":                  "963d5296bc2eb4ae",
		"movement growHandleRow":                 "0cfb2ae89b9af23d",
		"movement (*pathProvider).Cancel":        "046e479a18977bff",
		"movement (*pathProvider).HasRequest":    "7a7597729f4039eb",
		"path (*Scheduler).Cancel":               "ab8b95d7b4503e2e",
		"path (*Scheduler).HasRequest":           "a087bef9bb6716db",
	}
	got := map[string]string{}
	for pkg, dir := range map[string]string{"movement": ".", "path": filepath.Join("..", "path")} {
		fset := token.NewFileSet()
		files, err := filepath.Glob(filepath.Join(dir, "*.go"))
		if err != nil {
			t.Fatal(err)
		}
		for _, name := range files {
			if strings.HasSuffix(name, "_test.go") {
				continue
			}
			f, err := parser.ParseFile(fset, name, nil, 0)
			if err != nil {
				t.Fatal(err)
			}
			for _, d := range f.Decls {
				fn, ok := d.(*ast.FuncDecl)
				if !ok {
					continue
				}
				key := pkg + " " + fn.Name.Name
				if fn.Recv != nil && len(fn.Recv.List) == 1 {
					var b strings.Builder
					printer.Fprint(&b, fset, fn.Recv.List[0].Type)
					key = pkg + " (" + b.String() + ")." + fn.Name.Name
				}
				if _, ok := pinned[key]; !ok {
					continue
				}
				var b strings.Builder
				if err := printer.Fprint(&b, fset, fn); err != nil {
					t.Fatal(err)
				}
				sum := sha256.Sum256([]byte(b.String()))
				got[key] = hex.EncodeToString(sum[:8])
			}
		}
	}
	for key, want := range pinned {
		if got[key] != want {
			t.Errorf("%s: source hash %q, pinned %q; review moveHeld in move_idle.go against it, then update the pin", key, got[key], want)
		}
	}
}
