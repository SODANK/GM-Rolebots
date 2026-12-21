package rolebots

import (
	"math"
	"testing"

	evedb "gurimoon/db"
	"gurimoon/destiny"
)

func TestMinesNeverAmmo(t *testing.T) {
	if !nonOffensiveChargeGroups[evedb.GroupMine] {
		t.Fatal("mines must be filtered out of chargeOptions")
	}
	r := &gearReserve{charges: map[int64]int64{}, mul: 3}
	if got := r.charge(270, evedb.GroupMine); got != 0 {
		t.Fatalf("mine reserve = %d, want 0", got)
	}
}

// Unsold mines are not ammunition to the verdict, so they may be reprocessed; real ammo holds.
func TestMineDeadStockMayReprocess(t *testing.T) {
	f := deadStockFacts{Kind: dsGear, Units: 5000, HistReady: true,
		RefineUnit: 50, PortionOK: true, MinRefineISK: 1000}
	if got := deadStockVerdict(f).Act; got != dsReprocess {
		t.Fatalf("mine verdict = %v, want reprocess", got)
	}
	f.Ammo = true
	if got := deadStockVerdict(f).Act; got != dsHold {
		t.Fatalf("ammo verdict = %v, want hold", got)
	}
}

func TestCampMinerPickStableShare(t *testing.T) {
	n := 0
	for id := int64(90000000); id < 90010000; id++ {
		a := campMinerPick(id, 25)
		if a != campMinerPick(id, 25) {
			t.Fatalf("pick for %d not stable", id)
		}
		if a {
			n++
		}
		if campMinerPick(id, 0) {
			t.Fatal("share 0 must pick nobody")
		}
		if !campMinerPick(id, 100) {
			t.Fatal("share 100 must pick everybody")
		}
		found := false
		for _, mt := range campMineTypes {
			if campMineTypeFor(id) == mt {
				found = true
			}
		}
		if !found {
			t.Fatalf("type %d not a mine", campMineTypeFor(id))
		}
	}
	if n < 2300 || n > 2700 {
		t.Fatalf("share 25%% picked %d of 10000", n)
	}
}

func TestCampMinePointsOnArrivalCap(t *testing.T) {
	gate := destiny.Vec3{X: 1e6, Y: 2e5, Z: -3e5}
	dir := destiny.Vec3{X: 0, Y: 0, Z: 1}
	a := campMinePoints(gate, dir, 3, 42)
	b := campMinePoints(gate, dir, 3, 42)
	if len(a) != 3 {
		t.Fatalf("got %d points", len(a))
	}
	for i := range a {
		if a[i] != b[i] {
			t.Fatal("points not deterministic for a seed")
		}
		d := a[i].Sub(gate)
		if math.Abs(d.Len()-destiny.GateArrivalRangeM) > 1 {
			t.Fatalf("point %d is %.0f m from the gate", i, d.Len())
		}
		cos := d.Normalize().Dot(dir)
		if cos < math.Cos(destiny.GateArrivalConeDeg*math.Pi/180)-1e-9 {
			t.Fatalf("point %d outside the arrival cone (cos %.3f)", i, cos)
		}
	}
	if a[0] == a[1] {
		t.Fatal("mines stacked on one spot")
	}
}

func TestRouteFearsGates(t *testing.T) {
	cases := []struct {
		c      HullClass
		act    string
		inGang bool
		want   bool
	}{
		{ClassIndustrial, ActCombat, true, true},
		{ClassShuttle, ActPiracy, true, true},
		{ClassRookie, ActCombat, false, true},
		{ClassFrigate, ActTrade, false, true},
		{ClassFrigate, "", false, true},
		{ClassDestroyer, ActMining, false, true},
		{ClassFrigate, ActCombat, false, false},
		{ClassFrigate, ActPiracy, false, false},
		{ClassFrigate, ActSecurity, false, false},
		{ClassFrigate, "clash", false, false},
		{ClassFrigate, ActSeatTackle, false, false},
		{ClassDestroyer, ActTrade, true, false},
		{ClassCruiser, ActTrade, false, false},
		{ClassBattleship, "", false, false},
	}
	for _, c := range cases {
		if got := routeFearsGates(c.c, c.act, c.inGang); got != c.want {
			t.Errorf("routeFearsGates(%v, %q, %v) = %v, want %v", c.c, c.act, c.inGang, got, c.want)
		}
	}
}

func TestRelChunks(t *testing.T) {
	if relChunks(0, 200) != nil || relChunks(5, 0) != nil {
		t.Fatal("empty input must give no chunks")
	}
	got := relChunks(450, 200)
	want := [][2]int{{0, 200}, {200, 400}, {400, 450}}
	if len(got) != len(want) {
		t.Fatalf("got %v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("got %v, want %v", got, want)
		}
	}
	if g := relChunks(200, 200); len(g) != 1 || g[0] != [2]int{0, 200} {
		t.Fatalf("exact fit: %v", g)
	}
}
