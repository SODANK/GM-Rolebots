package rolebots

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"testing"
)

func TestFleetCrewRoom(t *testing.T) {
	for _, c := range []struct {
		online, committed int
		pct               float64
		want              int
	}{
		{3, 0, 40, 0},    // too few on to owe a fleet
		{4, 0, 40, 2},    // a miner and its hauler
		{20, 0, 40, 8},   //
		{20, 5, 40, 3},   // what is out already counts
		{20, 12, 40, 0},  // a chair's order may have gone over
		{100, 0, 40, 40}, // never the roster
	} {
		if got := fleetCrewRoom(c.online, c.committed, c.pct); got != c.want {
			t.Errorf("room(%d online, %d out, %.0f%%) = %d, want %d", c.online, c.committed, c.pct, got, c.want)
		}
	}
}

func TestDutyCrew(t *testing.T) {
	for _, c := range []struct{ room, floor, other, want int }{
		{2, 3, 0, 0}, // under the floor
		{8, 3, 0, 8}, // the only dark duty has it all
		{8, 2, 3, 5}, // the other duty's minimum is kept back
		{4, 3, 2, 4}, // not enough for both: one fleet, the other waits
		{5, 3, 2, 3}, // exactly both
	} {
		if got := dutyCrew(c.room, c.floor, c.other); got != c.want {
			t.Errorf("dutyCrew(%d, %d, %d) = %d, want %d", c.room, c.floor, c.other, got, c.want)
		}
	}
}

func TestFleetStands(t *testing.T) {
	if !fleetStands(gangOpMuster, 200, 100, true) || !fleetStands(gangOpLive, 0, 100, true) {
		t.Error("a mustering or live fleet answers its duty")
	}
	if fleetStands(gangOpWindDown, 200, 100, true) || fleetStands(gangOpLive, 100, 100, true) {
		t.Error("a fleet on its way home leaves its duty dark")
	}
	if fleetStands(gangOpLive, 200, 100, false) {
		t.Error("a fleet with nobody online answers its duty")
	}
}

func TestCommandersFor(t *testing.T) {
	free := []fleetPilot{
		{charID: 1, arm: armSales},
		{charID: 2, arm: armMining},
		{charID: 3, seat: ActMining, arm: armMining},
		{charID: 4, seat: ActSecurity, arm: armSecurity},
		{charID: 5, arm: armSecurity},
		{charID: 6, seat: ActMining},
	}
	held := func(id int64) bool { return id == 6 }
	for _, c := range []struct {
		duty fleetDuty
		want []int64
	}{
		{dutyMining, []int64{3, 2, 1}},   // seat, division, anybody; never Security
		{dutySecurity, []int64{4, 5, 1}}, // and never a miner
	} {
		var got []int64
		for _, p := range commandersFor(free, c.duty, held) {
			got = append(got, p.charID)
		}
		if len(got) != len(c.want) {
			t.Fatalf("%s: %v, want %v", c.duty, got, c.want)
		}
		for i := range got {
			if got[i] != c.want[i] {
				t.Errorf("%s: %v, want %v", c.duty, got, c.want)
				break
			}
		}
	}
}

func TestSortDarkDuties(t *testing.T) {
	a, b, c := &fleetCorp{corpID: 1}, &fleetCorp{corpID: 2}, &fleetCorp{corpID: 3}
	due := []darkDuty{{a, dutyMining}, {b, dutyMining}, {c, dutyMining}}
	tried := map[dutyKey]int64{{1, dutyMining}: 50}
	since := map[dutyKey]int64{{2, dutyMining}: 20, {3, dutyMining}: 10}
	sortDarkDuties(due, tried, since)
	if due[0].corp != c || due[1].corp != b || due[2].corp != a {
		t.Errorf("order %d %d %d, want 3 2 1", due[0].corp.corpID, due[1].corp.corpID, due[2].corp.corpID)
	}
}

// Pilots who sail are out of the pass's count at once, whichever corporation lent them.
func TestRosterTake(t *testing.T) {
	a := &fleetCorp{corpID: 1, online: 20, free: []fleetPilot{{charID: 10}, {charID: 11}}}
	b := &fleetCorp{corpID: 2, online: 20, free: []fleetPilot{{charID: 20}}}
	r := &fleetRoster{corps: map[int64]*fleetCorp{1: a, 2: b}, corpOf: map[int64]int64{10: 1, 11: 1, 20: 2}}
	r.take([]int64{10, 20, 999})
	if a.committed != 1 || len(a.free) != 1 || a.free[0].charID != 11 || b.committed != 1 || len(b.free) != 0 {
		t.Errorf("after take: a=%+v b=%+v", a, b)
	}
}

func TestWatchActivity(t *testing.T) {
	heads := func(int) int { return 0 }
	for _, c := range []struct {
		p    fleetPilot
		duty fleetDuty
		doc  Doctrine
		want string
	}{
		{fleetPilot{seat: ActCombat}, dutySecurity, DoctrineDefence, ActCombat},
		{fleetPilot{}, dutySecurity, DoctrineDefence, ActSecurity},
		{fleetPilot{}, dutySecurity, DoctrineNone, ActSecurity},
		{fleetPilot{}, dutySecurity, DoctrineMercenary, ActCombat},
		{fleetPilot{}, dutySecurity, DoctrineSecurity, ActCombat},
		{fleetPilot{seat: ActCombat}, dutyMining, DoctrineDefence, ActMining},
	} {
		if got := watchActivity(c.p, c.duty, c.doc, heads); got != c.want {
			t.Errorf("watchActivity(%+v, %s, %v) = %s, want %s", c.p, c.duty, c.doc, got, c.want)
		}
	}
}

func TestWalkStart(t *testing.T) {
	region := func(s int64) int64 { return s / 100 }
	scope := map[int64]bool{2: true}
	for _, c := range []struct {
		name    string
		at      int64
		homes   []int64
		regions map[int64]bool
		want    int64
	}{
		{"inside", 201, []int64{250}, scope, 201},
		{"outside, staging inside", 101, []int64{250, 260}, scope, 250},
		{"outside, only home inside", 101, []int64{0, 260}, scope, 260},
		{"nothing inside", 101, []int64{0, 301}, scope, 101},
		{"unbound", 101, []int64{250}, nil, 101},
	} {
		if got := walkStart(c.at, c.homes, c.regions, region); got != c.want {
			t.Errorf("%s: %d, want %d", c.name, got, c.want)
		}
	}
}

func TestSweepBands(t *testing.T) {
	cfg := combatConfigFor("")
	if b := sweepBands(cfg, true); b[0] != [2]float64{cfg.SecMin, cfg.SecMax} || b[1] != [2]float64{-1, 1} {
		t.Errorf("known strength: %v", b)
	}
	if b := sweepBands(cfg, false); b[1][0] != cfg.SecMin {
		t.Errorf("a pack of unknown strength was sent under its floor: %v", b)
	}
}

// A repeating fleet order that ran out of tries is given again when due, unless the chair has given
// another of its kind since.
func TestFollowOnRefusedFleet(t *testing.T) {
	now := clock.Unix()
	payload := withPersist(encodeCommandPayload(cmdFleetPayload{Activity: ActMining, SystemID: 30005304, Size: 5, DurationMin: 120}),
		cmdPersist{RepeatSec: repeatDailySec})
	for _, later := range []string{"", ActMining, ActSecurity} {
		f := newManageDB()
		f.answers = append([]fakeAnswer{{"AND commandID > ?", func([]driver.NamedValue) []fakeRow {
			if later == "" {
				return nil
			}
			return []fakeRow{{int64(12), tCorp, tMiner, "Director", cmdKindFleet, encodeCommandPayload(cmdFleetPayload{Activity: later, Size: 5}), "",
				now - 100, now + 100, cmdLive, int64(0), int64(0), int64(0), "", int64(0), "", int64(0), "mining", int64(0)}}
		}}}, f.answers...)
		db := sql.OpenDB(f)
		m := &Mod{db: db}
		m.followOn(context.Background(), corpCommand{CommandID: 9, CorpID: tCorp, PosterID: tMiner, PosterHat: "Director",
			Kind: cmdKindFleet, Arm: "mining", Payload: payload, Status: cmdRefused, Attempts: 6,
			PostedAt: now - repeatDailySec - 1, ClosedAt: now - repeatDailySec + 600, ExpiresAt: now})
		if given := len(f.posted()) > 0; given != (later != ActMining) {
			t.Errorf("later order %q: given again = %v", later, given)
		}
		db.Close()
	}
}
