package rolebots

import (
	"context"
	"database/sql"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"gurimoon/corp"
	evedb "gurimoon/db"
	"gurimoon/esp"
)

// The corporation's hangars. Every corporation uses the same seven, so a flag means the same thing
// everywhere and an order posted today still points at the right shelf next month:
//
//	1 Sales                what the corporation bought and what it sells; loot, trade goods, finished goods
//	2 Blueprint Originals  originals
//	3 Blueprint Copies     copies, for the builders and for sale
//	4 Industry             ore, minerals, components and job output waiting for the next job
//	5 Fleet Yard           ships, fittings, ammunition and drones for the corporation's own pilots
//	6 Logistics            tower structures and fuel (postables.go)
//	7 the CEO's own        the module never reads, writes or names it
//
// Hangar 1 is Sales because the core delivers every corporation buy order there and returns every
// unsold or cancelled sell order there. Two rules keep the hangars straight: the corporation sells
// only out of Sales, and goods leave Sales only when something is waiting for them
// (corphangarsort.go). hangarFor (corphangarroute.go) decides where a thing goes.

// Corporation hangar divisions as entity flags.
const (
	corpDivSales     = 4   // division 1
	corpDivOriginals = 116 // division 2
	corpDivCopies    = 117 // division 3
	corpDivIndustry  = 118 // division 4
	corpDivYard      = 119 // division 5
	// corpDivStarbase, division 6, is in postables.go.
)

// corpDivFreeNo is the division the module leaves alone.
const corpDivFreeNo = 7

// hangarNames is what the module calls each division, by number.
var hangarNames = map[int]string{
	1: "Sales",
	2: "Blueprint Originals",
	3: "Blueprint Copies",
	4: "Industry",
	5: "Fleet Yard",
	6: "Logistics",
}

// hangarHolds is what belongs in each division, for the pages.
var hangarHolds = map[int]string{
	1: "Everything the corporation buys, and everything it sells",
	2: "Original blueprints",
	3: "Blueprint copies, for the builders and for sale",
	4: "Ore, minerals, components and work in progress",
	5: "Ships, fittings, ammunition and drones for our own pilots",
	6: "Starbase structures and fuel",
	7: "Yours to use; the bots never touch it",
}

// hangarOwners is which departments work a division: its members hold query and take there. The
// first named speaks for it when a request has to name one.
var hangarOwners = map[int][]corpArm{
	1: {armSales},
	2: {armResearch},
	3: {armResearch, armSales},
	4: {armIndustry, armMining},
	5: {armSecurity, armMining},
	6: {armInfrastructure},
}

// legacyHangarNames are names earlier builds wrote. They are still the module's to replace.
var legacyHangarNames = []string{
	"Materials", "Blueprint Library", "Production", "Trade", "Company Store",
	"Armory", "Spoils", "Starbase Kit", "Fuel",
}

// guardedDivs are the divisions whose goods are signed out: a person may take from one only as a
// member of a department that owns it, and ships and modules taken are followed (corpsignout.go).
var guardedDivs = []int{1, 5}

const (
	settingFleetArmory = "rolebots.fleet.armory"
	settingFleetYard   = "rolebots.fleet.yard"
	settingLootSales   = "rolebots.loot.spoils"
)

var (
	fleetArmoryOn atomic.Bool // doctrine kits
	fleetYardOn   atomic.Bool // mining op hulls
	lootSalesOn   atomic.Bool // loot is listed on the corporation's account
)

func init() {
	fleetArmoryOn.Store(true)
	fleetYardOn.Store(true)
	lootSalesOn.Store(true)
}

func (m *Mod) loadDivisionSettings(ctx context.Context) {
	for _, s := range []struct {
		key string
		v   *atomic.Bool
	}{
		{settingFleetArmory, &fleetArmoryOn},
		{settingFleetYard, &fleetYardOn},
		{settingLootSales, &lootSalesOn},
	} {
		if v, ok, err := evedb.GetServerSetting(ctx, m.db, s.key); err == nil && ok {
			s.v.Store(truthySetting(v))
		}
	}
}

// divFlag is a corporation hangar division's entity flag: division 1 is flag
// 4, divisions 2-7 are flags 116-121.
func divFlag(div int) int64 {
	if div <= 1 {
		return 4
	}
	return int64(114 + div)
}

// flagDiv is divFlag's inverse; 0 for a flag that is no corporation division.
func flagDiv(flag int64) int {
	switch {
	case flag == 4:
		return 1
	case flag >= 116 && flag <= 121:
		return int(flag - 114)
	}
	return 0
}

// divTakeBit / divQueryBit are a division's hangar role bits.
func divTakeBit(div int) uint64  { return corp.RoleHangarCanTake1 << uint(div-1) }
func divQueryBit(div int) uint64 { return corp.RoleHangarCanQuery1 << uint(div-1) }

// divisionArm is the department that speaks for a division, "" for the CEO's own. Pure.
func divisionArm(div int) corpArm {
	if o := hangarOwners[div]; len(o) > 0 {
		return o[0]
	}
	return ""
}

// armDivisions is every division an arm works, ascending. Pure.
func armDivisions(a corpArm) []int {
	var out []int
	for d := 1; d <= 7; d++ {
		if slices.Contains(hangarOwners[d], a) {
			out = append(out, d)
		}
	}
	return out
}

// armHomeDivision is where goods meant for an arm land when the request does not say. Pure.
func armHomeDivision(a corpArm) int {
	switch a {
	case armIndustry:
		return 4
	case armResearch:
		return 2
	case armSecurity, armMining:
		return 5
	case armInfrastructure:
		return 6
	}
	return 1
}

// armOwnRoles is the query and take bits a member of an arm holds on the divisions its arm works.
// The core lets a pilot put goods into a division only with take on it, so take is what lets a
// member hand things in. A person's take on Sales or the Fleet Yard is still subject to
// humanGuardedTake.
func armOwnRoles(a corpArm) uint64 {
	var bits uint64
	for _, d := range armDivisions(a) {
		bits |= divQueryBit(d) | divTakeBit(d)
	}
	return bits
}

// armQueryAll is query on every division: what a Factory Manager holds, so
// the S&I window's Output dropdown (it lists only divisions the installer can
// query) offers every hangar a request might name.
const armQueryAll = corp.RoleHangarCanQuery1 | corp.RoleHangarCanQuery2 | corp.RoleHangarCanQuery3 |
	corp.RoleHangarCanQuery4 | corp.RoleHangarCanQuery5 | corp.RoleHangarCanQuery6 | corp.RoleHangarCanQuery7

// divDisplayName is how a division is called on a page or in a letter: its stored name when it has
// one, else the module's name for it. Pure.
func divDisplayName(div int, stored string) string {
	if stored != "" {
		return stored
	}
	if n := hangarNames[div]; n != "" {
		return n
	}
	return "Hangar " + itoa(div)
}

// untagDivName strips the "[XYZ] " owner tag earlier builds put on a name, so a tagged module name
// still reads as the module's.
func untagDivName(name string) string {
	if len(name) > 2 && name[0] == '[' {
		if i := strings.Index(name, "] "); i > 1 && i <= 4 {
			return name[i+2:]
		}
	}
	return name
}

// moduleDivisionName reports whether a stored division name is one the module wrote, now or in an
// earlier build: such a name is the module's to replace. Anything else a person chose. Pure.
func moduleDivisionName(name string) bool {
	name = untagDivName(strings.TrimSpace(name))
	if name == "" {
		return true
	}
	for _, n := range hangarNames {
		if n == name {
			return true
		}
	}
	if slices.Contains(legacyHangarNames, name) {
		return true
	}
	// Earlier builds folded purposes into one hangar: "Armory & Spoils".
	parts := strings.Split(strings.ReplaceAll(name, " & ", ", "), ", ")
	for _, p := range parts {
		if p != "Armory" && p != "Fleet Yard" && p != "Spoils" {
			return false
		}
	}
	return true
}

// hangarOwnerWords names who works a division: "Security, Mining". Pure.
func hangarOwnerWords(div int) string {
	var out []string
	for _, a := range hangarOwners[div] {
		out = append(out, armLabel(a))
	}
	if len(out) == 0 {
		return "the CEO"
	}
	return strings.Join(out, ", ")
}

// divisionNames is the corporation's division1..7 as stored.
func (m *Mod) divisionNames(ctx context.Context, corpID int64) (map[int]string, error) {
	var n [7]sql.NullString
	err := m.db.QueryRowContext(ctx, `
		SELECT division1, division2, division3, division4, division5, division6, division7
		  FROM corporation WHERE corporationID = ?`, corpID).
		Scan(&n[0], &n[1], &n[2], &n[3], &n[4], &n[5], &n[6])
	if err != nil {
		return nil, err
	}
	out := map[int]string{}
	for i, v := range n {
		if v.Valid && v.String != "" {
			out[i+1] = v.String
		}
	}
	return out, nil
}

// hangarNameChanges is which divisions need a new name, by number. With force a name a person
// chose is replaced too (the CEO pressed the button); without, it stands. Division 7 loses only a
// name the module gave it. Pure.
func hangarNameChanges(names map[int]string, force bool) map[int]string {
	out := map[int]string{}
	for d := 1; d <= 7; d++ {
		cur, want := names[d], hangarNames[d]
		if cur == want || (!force && !moduleDivisionName(cur)) {
			continue
		}
		if d == corpDivFreeNo && !moduleDivisionName(cur) {
			continue
		}
		out[d] = want
	}
	return out
}

// nameHangars writes the module's names on a corporation's divisions and answers how many changed.
func (m *Mod) nameHangars(ctx context.Context, corpID int64, corpName string, force bool) (int, error) {
	names, err := m.divisionNames(ctx, corpID)
	if err != nil {
		return 0, fmt.Errorf("hangar names: %w", err)
	}
	changes := hangarNameChanges(names, force)
	done := 0
	for d := 1; d <= 7; d++ {
		want, ok := changes[d]
		if !ok {
			continue
		}
		col := fmt.Sprintf("division%d", d)
		var old, next any
		if names[d] != "" {
			old = names[d]
		}
		if want != "" {
			next = want
		}
		if _, err := m.db.ExecContext(ctx,
			`UPDATE corporation SET `+col+` = ? WHERE corporationID = ?`, next, corpID); err != nil {
			return done, fmt.Errorf("hangar %d name: %w", d, err)
		}
		pushCorpChanged(corpID, corpName, esp.CorpFieldChange{Column: col, Old: old, New: next})
		done++
	}
	return done, nil
}

// corpArmsNow is a corporation's justified departments: the last roles pass's (armMemo), else
// worked out now the way the pass would; under a human chair, with the departments it staffed.
func (m *Mod) corpArmsNow(ctx context.Context, corpID int64, facts *CorpFacts) []corpArm {
	var arms []corpArm
	if memo, ok := armMemoOf(corpID); ok {
		arms = memo.Justified
	} else {
		arms = justifiedArms(m.gatherArmSignals(ctx, &corpCEO{CorpID: corpID}, facts))
	}
	// A human chair's departments are the ones it staffed by hand as well (corphangarsetup.go).
	if _, ok := humanChaired(corpID); ok {
		arms = unionArms(arms, m.chairArms(ctx, corpID))
	}
	return arms
}

// isGuardedDiv reports whether a division's goods are signed out. Pure.
func isGuardedDiv(div int) bool { return slices.Contains(guardedDivs, div) }

// guardedTakeBits is the take bits a person outside the owning departments may not hold.
func guardedTakeBits() uint64 {
	var bits uint64
	for _, d := range guardedDivs {
		bits |= divTakeBit(d)
	}
	return bits
}

// ownedTakeBits is the take bits of every division an arm works. Pure.
func ownedTakeBits(a corpArm) uint64 {
	var bits uint64
	for _, d := range armDivisions(a) {
		bits |= divTakeBit(d)
	}
	return bits
}

// stripGuardedTake removes the guarded take bits a human member may not hold. Bots keep theirs:
// the quartermaster and the Sales desk are bots. Every module role write passes through here
// (setMemberRoles, applyBaseRoles).
func (m *Mod) stripGuardedTake(ctx context.Context, corpID, charID int64, roles uint64) uint64 {
	if corpID == 0 || m.isSynthetic(charID) {
		return roles
	}
	return roles &^ m.humanGuardedTake(ctx, corpID, charID)
}

// humanGuardedTake is the take bits a human member of corpID may not hold: Sales unless it is in
// Sales, the Fleet Yard unless it is in Security or Mining. A member the corporation barred for
// theft loses that exemption. What a member takes is signed out to it (corpsignout.go).
func (m *Mod) humanGuardedTake(ctx context.Context, corpID, charID int64) uint64 {
	guarded := guardedTakeBits()
	seat, ok := armOf(charID, corpID)
	if !ok {
		return guarded
	}
	own := ownedTakeBits(seat.Arm) & guarded
	if own == 0 {
		return guarded
	}
	if barred, why := m.kitBarred(ctx, corpID, charID); barred && why == "theft" {
		return guarded
	}
	return guarded &^ own
}

// corpRoleFilter is the core's role filter (db.CorpRoleFilter): every effective-role read strips a
// human member's take on the guarded hangars of a bot-run corporation outside its own department,
// so a role a human Director granted themselves, or a title carrying one, does not open them.
func (m *Mod) corpRoleFilter(corpID, charID int64, roles uint64) uint64 {
	if corpID == 0 || charID == 0 {
		return roles
	}
	if _, managed := managedCEO(corpID); !managed {
		return roles
	}
	if m.isSynthetic(charID) {
		return roles
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	return roles &^ m.humanGuardedTake(ctx, corpID, charID)
}
