//go:build gmmordu

package rolebots

import "testing"

func TestGMMLeaveReason(t *testing.T) {
	now := int64(1_000_000)
	fresh := now - 60
	old := now - gmmBotStaleSec
	cases := []struct {
		name                      string
		hasMethod, near           bool
		contrib, cap, room, since int64
		want                      string
	}{
		{"keeps working", true, true, 2, 10, 5, fresh, ""},
		{"wrong trade", false, true, 2, 10, 5, fresh, gmmLeaveTrade},
		{"too far", true, false, 2, 10, 5, fresh, gmmLeaveFar},
		{"cap full", true, true, 10, 10, 5, fresh, gmmLeaveCap},
		{"no cap set", true, true, 10, 0, 5, fresh, ""},
		{"roster share full", true, true, 2, 10, 0, fresh, gmmLeaveRoom},
		{"stale", true, true, 2, 10, 5, old, gmmLeaveStale},
		{"trade beats stale", false, true, 0, 10, 0, old, gmmLeaveTrade},
	}
	for _, c := range cases {
		if got := gmmLeaveReason(c.hasMethod, c.near, c.contrib, c.cap, c.room, c.since, now); got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
}

func TestGMMCorpContractSize(t *testing.T) {
	// 1B wallet, 2%: 20M budget; 5M earn target over a 5-kill cap = 1M per kill -> 20 kills.
	reward, quota, ok := gmmCorpContractSize(1e9, 2, 5e6)
	if !ok || reward != 1e6 || quota != 20 {
		t.Fatalf("got %v %d %v, want 1e6 20 true", reward, quota, ok)
	}
	// Budget below one personal quota: no contract.
	if _, _, ok := gmmCorpContractSize(1e8, 2, 5e6); ok {
		t.Fatal("2M budget for a 5M personal quota should not post")
	}
	// Budget covers the quota but not the board's 1M floor.
	if _, _, ok := gmmCorpContractSize(4e7, 2, 1e5); ok {
		t.Fatal("pool under 1M should not post")
	}
	if _, _, ok := gmmCorpContractSize(0, 2, 5e6); ok {
		t.Fatal("empty wallet should not post")
	}
}
