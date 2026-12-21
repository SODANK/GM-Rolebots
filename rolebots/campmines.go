package rolebots

// Camp mines: the one place a pilot carries mines. A fixed share of pirates (by
// character ID) with a missile launcher and the skill keep a few mines as fit cargo, and
// on setting up a gate camp outside CONCORD's reach they lay some where a jump-in lands.
// Everyone else never fits a mine as ammunition (nonOffensiveChargeGroups, fitting.go).
// Laying goes through modapi.PvPHooks.LayMine, the server's own mine rules; a mine only
// triggers in a loaded system, so it hurts the pilots who are there to see it.

import (
	"context"

	evedb "gurimoon/db"
	"gurimoon/destiny"
	"gurimoon/modapi"
)

const (
	// campMineShareKey is the percent of pirates who carry camp mines; 0 turns them off.
	campMineShareKey     = "rolebots.mines.campSharePct"
	campMineShareDefault = 25
	// campMinePerCampKey is how many mines one pilot lays per camp.
	campMinePerCampKey     = "rolebots.mines.perCamp"
	campMinePerCampDefault = 3
	// campMineCarry is the fit cargo line: enough for a few camps.
	campMineCarry = 10
)

// campMineTypes are the four mines, one per damage type: Python (EM), Cobra (kinetic),
// Anaconda (explosive), Asp (thermal). A pilot sticks to one.
var campMineTypes = []int64{270, 3733, 3735, 3737}

// campMineLauncherGroups are the launcher groups the core opens to mines
// (db.EnsureMineLauncherCharges): rocket, siege, standard, heavy, assault, citadel.
var campMineLauncherGroups = map[int64]bool{507: true, 508: true, 509: true, 510: true, 511: true, 524: true}

// campMineHash is a fixed per-pilot draw, so the same pilots are camp layers on every
// pass and across restarts.
func campMineHash(charID int64) uint64 {
	return splitmix64(uint64(charID) ^ 0x6D696E6573) // "mines"
}

// campMinerPick reports whether a pilot is one of the share who lay mines. Pure.
func campMinerPick(charID int64, sharePct int) bool {
	if sharePct <= 0 || charID == 0 {
		return false
	}
	return int(campMineHash(charID)%100) < sharePct
}

// campMineTypeFor is the one mine type a pilot carries. Pure.
func campMineTypeFor(charID int64) int64 {
	return campMineTypes[(campMineHash(charID)>>8)%uint64(len(campMineTypes))]
}

func campMineShare() int {
	return int(evedb.CachedSettingFloat(campMineShareKey, campMineShareDefault, 0, 100))
}

func campMinePerCamp() int {
	return int(evedb.CachedSettingFloat(campMinePerCampKey, campMinePerCampDefault, 0, campMineCarry))
}

// addCampMineCargo adds the camp layer's mine line to a pilot's piracy fit: only for a
// pilot in the share, with a launcher that takes mines still on the fit, who can use the
// mine. usable is the fit trimmer's skill test. The line is user cargo, so the reload
// rebuild (regenAmmo) and the stray stower (stowStrayAmmo) leave it alone.
func (m *Mod) addCampMineCargo(ctx context.Context, charID int64, job string, fit *Fit, usable func(int64) bool) {
	if fit == nil || job != JobPiracy || !campMinerPick(charID, campMineShare()) || campMinePerCamp() <= 0 {
		return
	}
	launcher := false
	for _, mod := range fit.Modules {
		if campMineLauncherGroups[m.typeGroupOf(ctx, mod.TypeID)] {
			launcher = true
			break
		}
	}
	mine := campMineTypeFor(charID)
	if !launcher || !usable(mine) {
		return
	}
	for _, c := range fit.Cargo {
		if c.TypeID == mine {
			return
		}
	}
	fit.Cargo = append(fit.Cargo, FitCargo{TypeID: mine, TypeName: m.typeNameOr(ctx, mine), Qty: campMineCarry})
}

// campMinePoints are n places a jump-in through a gate may land, one per mine: on the
// scatter cap GateArrivalPoint draws from, at bearings fixed by seed. Pure.
func campMinePoints(gate, jumpDir destiny.Vec3, n int, seed int64) []destiny.Vec3 {
	out := make([]destiny.Vec3, 0, n)
	for i := 0; i < n; i++ {
		s := splitmix64(uint64(seed) + uint64(i)*0x9E3779B97F4A7C15)
		k := 0
		rnd := func() float64 {
			k++
			return float64(splitmix64(s+uint64(k))>>11) / float64(1<<53)
		}
		p, _ := destiny.GateArrivalPoint(gate, jumpDir, rnd)
		out = append(out, p)
	}
	return out
}

// campMineStack is one mine stack in a ship's hold.
type campMineStack struct {
	ItemID, Qty int64
}

// layCampMines lays up to campMinePerCamp mines on gateID's arrival side from the pilot's
// hold. Called once per camp, as the camp is set up. Quiet when the pilot is not a camp
// layer, the system is policed, the hook is missing or the hold has none.
func (m *Mod) layCampMines(ctx context.Context, b *botRun, gateID int64) {
	lay := modapi.PvP().LayMine
	n := campMinePerCamp()
	if lay == nil || n <= 0 || b.ShipID == 0 || gateID == 0 || !campMinerPick(b.CharID, campMineShare()) {
		return
	}
	if m.inPolicedSpace(ctx, b.SystemID) {
		return
	}
	rows, err := m.db.QueryContext(ctx, `
		SELECT e.itemID, e.quantity FROM entity e
		  JOIN invTypes t ON t.typeID = e.typeID
		 WHERE e.locationID = ? AND e.flag = ? AND e.ownerID = ? AND t.groupID = ? AND e.quantity > 0
		 ORDER BY e.quantity ASC`, b.ShipID, flagCargo, b.CharID, evedb.GroupMine)
	if err != nil {
		return
	}
	var stacks []campMineStack
	for rows.Next() {
		var s campMineStack
		if rows.Scan(&s.ItemID, &s.Qty) == nil {
			stacks = append(stacks, s)
		}
	}
	rows.Close()
	if len(stacks) == 0 {
		return
	}
	gate, dir, _, ok := m.gateArrivalGeom(ctx, gateID)
	if !ok {
		return
	}
	laid, why := 0, ""
	for _, p := range campMinePoints(gate, dir, n, b.CharID^gateID^clockDay()) {
		for len(stacks) > 0 && stacks[0].Qty <= 0 {
			stacks = stacks[1:]
		}
		if len(stacks) == 0 {
			break
		}
		if _, refusal := lay(modapi.MineLay{
			CharID: b.CharID, CorpID: b.CorpID, SysID: b.SystemID,
			StackItemID: stacks[0].ItemID, Pos: p,
		}); refusal != "" {
			why = refusal
			break
		}
		stacks[0].Qty--
		laid++
	}
	switch {
	case laid > 0:
		m.logBot(b.CharID, logInfo, "piracy", "laid %d mine(s) where jump-ins land on the camp gate", laid)
	case why != "":
		m.logBot(b.CharID, logInfo, "piracy", "kept its mines: %s", why)
	}
}

// clockDay is the sim day number, so a pilot camping the same gate twice in one day
// reuses its spots and a new day moves them.
func clockDay() int64 {
	return clock.Unix() / 86400
}
