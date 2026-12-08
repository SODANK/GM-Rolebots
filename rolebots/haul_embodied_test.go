package rolebots

import (
	"testing"

	"gurimoon/destiny"
)

func TestNearestOwnedCan(t *testing.T) {
	here := destiny.Vec3{}
	cans := []gridCan{
		{ID: 1, Owner: 10, Pos: destiny.Vec3{X: 5_000}},
		{ID: 2, Owner: 99, Pos: destiny.Vec3{X: 1_000}},   // a stranger's
		{ID: 3, Owner: 11, Pos: destiny.Vec3{X: 3_000}},   // nearest owned
		{ID: 4, Owner: 10, Pos: destiny.Vec3{X: 500_000}}, // far
	}
	owned := func(o int64) bool { return o == 10 || o == 11 }
	if got := nearestOwnedCan(here, cans, nil, 0, owned); got != 3 {
		t.Fatalf("nearest owned = %d, want 3", got)
	}
	if got := nearestOwnedCan(here, cans, map[int64]bool{3: true, 1: true}, 0, owned); got != 4 {
		t.Fatalf("with skips, no range = %d, want 4", got)
	}
	if got := nearestOwnedCan(here, cans, map[int64]bool{3: true, 1: true}, 100_000, owned); got != 0 {
		t.Fatalf("with skips, in range = %d, want 0", got)
	}
}

func TestHaulCansInReach(t *testing.T) {
	here := destiny.Vec3{}
	pos := map[int64]destiny.Vec3{
		1: {X: 1_000},  // beside
		2: {X: 40_000}, // out of reach
		// 3: no live ball
	}
	posOf := func(id int64) (destiny.Vec3, bool) { p, ok := pos[id]; return p, ok }
	cans := []gangCan{
		{CanID: 1, UsedM3: 100},
		{CanID: 2, UsedM3: 100},
		{CanID: 3, UsedM3: 100},
		{CanID: 5, UsedM3: 0}, // empty: neither taken nor waited on
	}
	take, waiting := haulCansInReach(here, cans, posOf, siteLootReachM)
	if !waiting {
		t.Fatal("can 2 is out of reach: waiting should be true")
	}
	if len(take) != 2 || take[0].CanID != 1 || take[1].CanID != 3 {
		t.Fatalf("take = %+v, want cans 1 and 3", take)
	}
	take, waiting = haulCansInReach(here, cans[:1], posOf, siteLootReachM)
	if waiting || len(take) != 1 {
		t.Fatalf("all in reach: take=%d waiting=%v", len(take), waiting)
	}
}

func TestMusterHaulerHold(t *testing.T) {
	const grace = 600
	cases := []struct {
		name      string
		holdSince int64
		now       int64
		deadline  bool
		want      bool
	}{
		{"first hold", 0, 1000, false, true},
		{"inside grace", 1000, 1500, false, true},
		{"grace run out", 1000, 1600, false, false},
		{"deadline passed", 0, 1000, true, false},
		{"deadline while holding", 1000, 1100, true, false},
	}
	for _, c := range cases {
		if got := musterHaulerHold(c.holdSince, c.now, c.deadline, grace); got != c.want {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
}

func TestPickJoinableFleet(t *testing.T) {
	own := &Gang{GangID: 1, Enabled: true, CorpID: 7}
	ownWinding := &Gang{GangID: 2, Enabled: true, CorpID: 7, State: GangState{OpPhase: gangOpWindDown}}
	mate := &Gang{GangID: 3, Enabled: true, CorpID: 8}
	off := &Gang{GangID: 4, Enabled: false, CorpID: 7}
	if g := pickJoinableFleet([]*Gang{ownWinding, off, mate, own}, 7); g != own {
		t.Fatalf("want own live fleet, got %+v", g)
	}
	if g := pickJoinableFleet([]*Gang{ownWinding, mate}, 7); g != mate {
		t.Fatalf("want the alliance-mate's fleet, got %+v", g)
	}
	if g := pickJoinableFleet([]*Gang{ownWinding, off}, 7); g != nil {
		t.Fatalf("want none, got %+v", g)
	}
}

func TestParseChatterReplyJoinWithoutOffer(t *testing.T) {
	for _, line := range []string{"x", "X up for fleet", "x up", "inv pls"} {
		if r := parseChatterReply(line, nil, true); r.Kind != "join" {
			t.Errorf("%q joinable: kind %q, want join", line, r.Kind)
		}
		if r := parseChatterReply(line, nil, false); r.Kind == "join" {
			t.Errorf("%q not joinable: read as join", line)
		}
	}
	if r := parseChatterReply("x marks the spot on the map", nil, true); r.Kind == "join" {
		t.Error("a long line starting with x read as join")
	}
}
