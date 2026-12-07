package rolebots

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"gurimoon/esp"
)

// The Corporation page's hangar setup: which of the seven hangar divisions the corporation's
// departments need, what each should be called so the bots find it, and one button that makes it
// so. Applying names every division the departments need, the chair's own names included (the
// chair asked for it), then lets the war chest settle (ensureCorpDivisions) and brings the members'
// hangar roles in line. Stock is never moved by the names: a renamed division keeps what it holds.

// cmdKindHangarSetup is the chair's "create these divisions" order.
const cmdKindHangarSetup = "hangarsetup"

// chairArms is the departments a human chair has made real by hand: one with a head appointed or
// any member placed in it. A chair's corporation has those departments whatever the dealing pass
// would have justified, so its hangars are laid out for them.
func (m *Mod) chairArms(ctx context.Context, corpID int64) []corpArm {
	have := map[corpArm]bool{}
	for a := range m.corpHeads(ctx, corpID) {
		have[a] = true
	}
	if rows, err := m.loadArmRows(ctx, corpID); err == nil {
		for _, r := range rows {
			if validArm(r.Arm) {
				have[r.Arm] = true
			}
		}
	}
	var out []corpArm
	for _, a := range armOrder {
		if have[a] {
			out = append(out, a)
		}
	}
	return out
}

// unionArms is a then whatever of b it lacks, in armOrder. Pure.
func unionArms(a, b []corpArm) []corpArm {
	var out []corpArm
	for _, x := range armOrder {
		if slices.Contains(a, x) || slices.Contains(b, x) {
			out = append(out, x)
		}
	}
	return out
}

// hangarPlan is what each division should be: the name it should carry ("" for none the
// departments need) and the department owning it, and where the war chest stands. The chair's own
// names give way (HumanNamed is not consulted); a division holding stock that is no war chest's is
// still never borrowed for one. Logistics always has its division. Pure.
func hangarPlan(arms []corpArm, tradeDesk, miningFleet bool, base divNeeds) (want map[int]string, owner map[int]corpArm, chest map[divPurpose]int) {
	want, owner = map[int]string{}, map[int]corpArm{}
	all := unionArms(arms, []corpArm{armInfrastructure})
	desk := deskNeedsForArms(all, tradeDesk)
	for d, n := range deskDivisionNames(all, tradeDesk) {
		want[d], owner[d] = taggedDivName(deskDivArm[d], n), deskDivArm[d]
	}
	if n, ok := starbaseDivisionNames[corpDivLogisticsNo]; ok {
		want[corpDivLogisticsNo], owner[corpDivLogisticsNo] = taggedDivName(armInfrastructure, n), armInfrastructure
	}
	claimed := map[int]bool{}
	for d := range desk {
		claimed[d] = true
	}
	for d := range base.DeskClaimed {
		claimed[d] = true
	}
	chest, _ = assignDivisions(divNeeds{
		Need:        warChestNeedsForArms(arms, miningFleet),
		Have:        base.Have,
		DeskClaimed: claimed,
		HumanNamed:  map[int]bool{},
		Occupied:    base.Occupied,
		Pin:         base.Pin,
	})
	prof := &divProfile{div: chest}
	for _, d := range borrowableDivs {
		if l := prof.Label(d); l != "" {
			want[d], owner[d] = taggedDivName(divisionArm(prof, d), l), divisionArm(prof, d)
		}
	}
	return want, owner, chest
}

// hangarPlanRow is one division as the Corporation page shows it.
type hangarPlanRow struct {
	Div       int
	Cur, Want string
	Arm       corpArm
	Status    string
	Change    bool
}

// hangarRowStatus words one division's state against the plan. Pure.
func hangarRowStatus(cur, want string) (status string, change bool) {
	switch {
	case want == "" && cur == "":
		return "free", false
	case want == "":
		return "not needed", false
	case cur == want:
		return "ready", false
	case cur == "":
		return "will be created", true
	case moduleDivisionName(cur):
		return "will be renamed", true
	}
	return "your name, will be replaced", true
}

// hangarPlanFor reads the corporation and lays its plan out, division by division.
func (m *Mod) hangarPlanFor(ctx context.Context, corpID int64) ([]hangarPlanRow, error) {
	facts, err := getAnyCorpFacts(ctx, m.db, corpID)
	if err != nil || facts == nil {
		return nil, fmt.Errorf("the corporation could not be read")
	}
	base, err := m.divBaseNeeds(ctx, corpID)
	if err != nil {
		return nil, err
	}
	names, err := m.divisionNames(ctx, corpID)
	if err != nil {
		return nil, err
	}
	want, owner, _ := hangarPlan(m.corpArmsNow(ctx, corpID, facts), tradeDeskTagged(facts.Policy.Tags),
		slices.Contains(corpFleetActivities(facts.Policy), ActMining), base)
	var out []hangarPlanRow
	for d := 1; d <= 7; d++ {
		r := hangarPlanRow{Div: d, Cur: names[d], Want: want[d], Arm: owner[d]}
		r.Status, r.Change = hangarRowStatus(r.Cur, r.Want)
		out = append(out, r)
	}
	return out, nil
}

// writeHangarPlan is the Corporation page's panel: the divisions the departments need and the
// button that creates them.
func (p *mgPage) writeHangarPlan(b *strings.Builder) {
	rows, err := p.m.hangarPlanFor(p.ctx, p.corpID)
	if err != nil {
		return
	}
	esp.Section(b, p.pg.pal, "Hangar divisions")
	b.WriteString(p.pg.dim3("What your departments need so their members and bots can work out of the corporation hangars. "+
		"Creating them names each division for its department; what a division holds stays where it is.") + "<br>\n")
	t := esp.Panel{Align: []string{"right", "", "", "", ""}, Width: []string{"24", "", "", "100", "150"}}
	changes := 0
	for _, r := range rows {
		cur := p.pg.dim("unnamed")
		if r.Cur != "" {
			cur = igbF3(esp.IGBText(r.Cur))
		}
		want, for_ := p.pg.dim("—"), p.pg.dim("—")
		if r.Want != "" {
			want = igbF3("<b>" + esp.IGBText(r.Want) + "</b>")
			for_ = armName(r.Arm)
		}
		status := p.pg.soft(r.Status)
		if r.Change {
			changes++
			status = colored(p.pg.pal.Amber, esp.IGBText(r.Status))
		}
		t.Rows = append(t.Rows, []string{igbF3(strconv.Itoa(r.Div)), cur, want, for_, status})
	}
	t.Title = "Now / needed"
	esp.PanelGrid(b, p.pg.pal, [][]esp.Panel{{t}})
	if changes == 0 {
		b.WriteString(p.pg.soft("Every division your departments need is in place.") + "<br><br>\n")
		return
	}
	b.WriteString(p.open("hangarsetup") + p.submit(fmt.Sprintf("Create these divisions (%d)", changes)))
}

// parseHangarSetupForm is the button: nothing to fill in, only whether there is anything to do.
func parseHangarSetupForm(p *mgPage, _ corpArm, _ map[string]string) ([]corpCommand, string, string) {
	rows, err := p.m.hangarPlanFor(p.ctx, p.corpID)
	if err != nil {
		return nil, "", "The hangars could not be read. Try again shortly."
	}
	var lines []string
	for _, r := range rows {
		if r.Change {
			lines = append(lines, fmt.Sprintf("Division %d is now <b>%s</b>.", r.Div, esp.IGBText(r.Want)))
		}
	}
	if len(lines) == 0 {
		return nil, "", "Every division your departments need is in place."
	}
	return []corpCommand{{Kind: cmdKindHangarSetup, Payload: "{}"}}, igbF3(strings.Join(lines, "<br>")) + "<br>", ""
}

// applyHangarSetup carries the order out: every needed division named (the chair's own names
// included), the war chest settled against them, and the members' hangar roles brought in line.
// It answers the order's result.
func (m *Mod) applyHangarSetup(ctx context.Context, corpID int64) (string, error) {
	facts, err := getAnyCorpFacts(ctx, m.db, corpID)
	if err != nil || facts == nil {
		return "", fmt.Errorf("the corporation could not be read")
	}
	rows, err := m.hangarPlanFor(ctx, corpID)
	if err != nil {
		return "", fmt.Errorf("the hangars could not be read")
	}
	named := 0
	for _, r := range rows {
		if !r.Change {
			continue
		}
		col := fmt.Sprintf("division%d", r.Div)
		if _, err := m.db.ExecContext(ctx, `UPDATE corporation SET `+col+` = ? WHERE corporationID = ?`, r.Want, corpID); err != nil {
			return "", fmt.Errorf("division %d could not be named", r.Div)
		}
		var old any
		if r.Cur != "" {
			old = r.Cur
		}
		pushCorpChanged(corpID, facts.Name, esp.CorpFieldChange{Column: col, Old: old, New: r.Want})
		named++
	}
	forgetDivProfile(corpID)
	// The names are the module's now, so the allocator may use them: let it settle the war chest the
	// way the chair's turn would, at once.
	if ceo := m.deskCEO(ctx, corpID); ceo != nil {
		if err := m.ensureCorpDivisions(ctx, ceo, facts); err != nil {
			rlogf("rolebots: hangar setup corp %d: %v", corpID, err)
		}
		forgetDivProfile(corpID)
	}
	armMemoMu.Lock()
	delete(armMemo, corpID)
	armMemoMu.Unlock()
	if _, err := m.refreshArmRoles(ctx, corpID); err != nil {
		rlogf("rolebots: hangar setup roles corp %d: %v", corpID, err)
	}
	return fmt.Sprintf("%d division(s) named; %s", named, m.hangarsNow(ctx, corpID)), nil
}
