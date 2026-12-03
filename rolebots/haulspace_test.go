package rolebots

import "testing"

// lowRoleCounts tallies a wish list's low-slot wishes by role.
func lowRoleCounts(ws []slotWish) (cargo, warpCore int) {
	for _, w := range ws {
		if w.Band != flagLoFirst || len(w.Roles) != 1 {
			continue
		}
		switch w.Roles[0] {
		case roleCargo:
			cargo += w.Count
		case roleWarpCore:
			warpCore += w.Count
		}
	}
	return
}

func TestSafeHaulWishesAllLowsCargo(t *testing.T) {
	for _, lo := range []int{1, 2, 3, 4, 5} {
		h := &HullProfile{HiSlots: 2, MedSlots: 3, LoSlots: lo}
		base := wishList(h, JobTrade, leanUnknown)
		bc, bw := lowRoleCounts(base)
		if bc+bw != lo {
			t.Fatalf("lo=%d: trade wishes cover %d lows, want %d", lo, bc+bw, lo)
		}
		safe := safeHaulWishes(base)
		sc, sw := lowRoleCounts(safe)
		if sw != 0 || sc != lo {
			t.Errorf("lo=%d: safe haul has %d expanders, %d stabilisers; want %d, 0", lo, sc, sw, lo)
		}
		// The input is untouched: the stabbed list is still the default for everyone else.
		if c, w := lowRoleCounts(base); c != bc || w != bw {
			t.Errorf("lo=%d: safeHaulWishes modified its input", lo)
		}
	}
}

func TestSafeHaulWishesNoCargoWish(t *testing.T) {
	in := []slotWish{{Band: flagLoFirst, Roles: []modRole{roleWarpCore}, Count: 2}}
	c, w := lowRoleCounts(safeHaulWishes(in))
	if c != 2 || w != 0 {
		t.Errorf("got %d expanders, %d stabilisers; want 2, 0", c, w)
	}
}

func TestKeepsToHighsecVerdict(t *testing.T) {
	cases := []struct {
		name               string
		sec, comfort, home float64
		want               bool
	}{
		{"high-sec pilot", 0, 0.45, 0.9, true},
		{"low-sec comfort", 0, 0.2, 0.9, false},
		{"low-sec home", 0, 0.5, 0.4, false},
		{"outlaw", -5, 0.5, 0.9, false},
		{"tarnished but lawful", -4.9, 0.5, 0.5, true},
	}
	for _, c := range cases {
		if got := keepsToHighsecVerdict(c.sec, c.comfort, c.home); got != c.want {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
}

func TestHaulWeightOf(t *testing.T) {
	if w := haulWeightOf(0, 0, 0); w != 0 {
		t.Errorf("no hauling career: got %v, want 0", w)
	}
	if w := haulWeightOf(0.3, 0, 0); w <= 0 {
		t.Errorf("a builder carries its bill: got %v, want > 0", w)
	}
	if w := haulWeightOf(0, 0, 1); w != miningHaulShare {
		t.Errorf("a miner's share: got %v, want %v", w, miningHaulShare)
	}
}
