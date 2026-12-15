package rolebots

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"gurimoon/esp"
)

// The Corporation page's hangars: what each of the seven is for and who uses it, how far the
// corporation is from that, and one button that puts it right. Pressing it names every hangar (a name
// the CEO chose included: the CEO asked for it), moves what stands in the wrong one, and brings the
// members' roles in line. Below it, the CEO's two switches (corphangars.go).

const (
	// cmdKindHangarSetup is the chair's "set up the hangars" order.
	cmdKindHangarSetup = "hangarsetup"
	// hangarSetupMax is the most stacks one press moves; the page says when some are left.
	hangarSetupMax = 5000
)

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

// hangarPlanRow is one hangar as the Corporation page shows it.
type hangarPlanRow struct {
	Div       int
	Cur, Want string
	Change    bool // its name is not the module's
	Misplaced int  // stacks in it that belong elsewhere
}

// hangarPlan is what the button would do.
type hangarPlan struct {
	Rows             []hangarPlanRow
	Moves            []hangarMove
	Ready, Off, None int // members (hangarRoleState)
}

// pending reports whether there is anything for the button to do.
func (p hangarPlan) pending() bool {
	if len(p.Moves) > 0 || p.Off > 0 {
		return true
	}
	for _, r := range p.Rows {
		if r.Change {
			return true
		}
	}
	return false
}

// hangarPlanFor works out what stands between a corporation and the layout. Nothing is written.
func (m *Mod) hangarPlanFor(ctx context.Context, corpID int64) (hangarPlan, error) {
	var p hangarPlan
	names, err := m.divisionNames(ctx, corpID)
	if err != nil {
		return p, err
	}
	book, err := m.loadHangarBook(ctx, corpID)
	if err != nil {
		return p, err
	}
	stacks, err := m.hangarStacks(ctx, corpID)
	if err != nil {
		return p, err
	}
	p.Moves = planHangarSort(book, stacks, m.hauledStock(ctx, corpID), hangarSetupMax)
	p.Rows = hangarPlanRows(names, p.Moves)
	p.Ready, p.Off, p.None = m.hangarRoleState(ctx, corpID)
	return p, nil
}

// hangarPlanRows is the seven rows of the plan. Pure.
func hangarPlanRows(names map[int]string, moves []hangarMove) []hangarPlanRow {
	changes := hangarNameChanges(names, true)
	out := make([]hangarPlanRow, 0, 7)
	for d := 1; d <= 7; d++ {
		_, change := changes[d]
		r := hangarPlanRow{Div: d, Cur: names[d], Want: hangarNames[d], Change: change}
		for _, mv := range moves {
			if flagDiv(mv.Flag) == d {
				r.Misplaced++
			}
		}
		out = append(out, r)
	}
	return out
}

// countOf is "1 stack" or "3 stacks". Pure.
func countOf(n int, one string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %ss", n, one)
}

// writeHangarPlan is the Corporation page's panel, the button and the switches.
func (p *mgPage) writeHangarPlan(b *strings.Builder) {
	plan, err := p.m.hangarPlanFor(p.ctx, p.corpID)
	if err != nil {
		rlogf("rolebots: hangar plan of corp %d: %v", p.corpID, err)
		return
	}
	esp.Section(b, p.pg.pal, "Hangars")
	b.WriteString(p.pg.dim3("Every corporation uses its hangars the same way, so your members and the bots always know where a thing goes. "+
		"What the corporation buys arrives in hangar 1, and it sells only from there.") + "<br>\n")
	t := esp.Panel{Align: []string{"right", "", "", "", ""}, Width: []string{"24", "170", "", "150", "110"}}
	t.Title = "The seven hangars"
	for _, r := range plan.Rows {
		name := igbF3(esp.IGBText(divDisplayName(r.Div, r.Cur)))
		if r.Change {
			if r.Cur == "" {
				name = p.pg.dim("unnamed")
			}
			name += "<br>" + colored(p.pg.pal.Amber, "becomes "+esp.IGBText(divDisplayName(r.Div, r.Want)))
		}
		state := p.pg.soft("in order")
		if r.Misplaced > 0 {
			state = colored(p.pg.pal.Amber, countOf(r.Misplaced, "stack")+" to move")
		}
		if r.Div == corpDivFreeNo {
			state = p.pg.dim("&mdash;")
		}
		t.Rows = append(t.Rows, []string{igbF3(strconv.Itoa(r.Div)), name, p.pg.soft(esp.IGBText(hangarHolds[r.Div])),
			p.pg.soft(esp.IGBText(hangarOwnerWords(r.Div))), state})
	}
	esp.PanelGrid(b, p.pg.pal, [][]esp.Panel{{t}})
	b.WriteString(p.pg.soft(hangarRoleWords(plan.Ready, plan.Off, plan.None)) + "<br>\n")
	if !plan.pending() {
		b.WriteString(p.pg.soft("Names, goods and roles are all in order.") + "<br>\n")
	}
	b.WriteString(p.open("hangarsetup") + p.submit("Set up hangars"))
}

// hangarRoleWords says how the members' roles stand. Pure.
func hangarRoleWords(ready, off, none int) string {
	s := "Hangar roles come with a member's department, and the bots bring them up to date every half hour. " +
		countOf(ready, "member") + " up to date"
	if off > 0 {
		s += ", " + strconv.Itoa(off) + " waiting for theirs"
	}
	s += "."
	if none > 0 {
		s += " " + countOf(none, "member") + " in no department, so with no hangar access: place them on the Characters page."
	}
	return s
}

// parseHangarSetupForm is the button: nothing to fill in, only what it would do.
func parseHangarSetupForm(p *mgPage, _ corpArm, _ map[string]string) ([]corpCommand, string, string) {
	plan, err := p.m.hangarPlanFor(p.ctx, p.corpID)
	if err != nil {
		return nil, "", "The hangars could not be read. Try again shortly."
	}
	if !plan.pending() {
		return nil, "", "Names, goods and roles are all in order already."
	}
	var lines []string
	for _, r := range plan.Rows {
		switch {
		case r.Change && r.Cur != "" && !moduleDivisionName(r.Cur):
			lines = append(lines, fmt.Sprintf("Hangar %d is renamed from <b>%s</b>, your own name for it, to <b>%s</b>.",
				r.Div, esp.IGBText(r.Cur), esp.IGBText(r.Want)))
		case r.Change:
			lines = append(lines, fmt.Sprintf("Hangar %d is named <b>%s</b>.", r.Div, esp.IGBText(divDisplayName(r.Div, r.Want))))
		}
	}
	if n := len(plan.Moves); n > 0 {
		lines = append(lines, fmt.Sprintf("%s moved: %s.", countOf(n, "stack"), esp.IGBText(hangarMoveWords(plan.Moves))))
	}
	if plan.Off > 0 {
		lines = append(lines, countOf(plan.Off, "member")+" given the roles for their department's hangars.")
	}
	return []corpCommand{{Kind: cmdKindHangarSetup, Payload: "{}"}}, igbF3(strings.Join(lines, "<br>")) + "<br>" +
		p.pg.dim3("Nothing is sold or destroyed, and only blueprints are taken out of the Fleet Yard. Logistics and hangar 7 are left alone.") + "<br>", ""
}

// applyHangarSetup carries the order out and answers its result.
func (m *Mod) applyHangarSetup(ctx context.Context, corpID int64) (string, error) {
	named, err := m.nameHangars(ctx, corpID, m.corpNameOf(ctx, corpID), true)
	if err != nil {
		return "", fmt.Errorf("the hangars could not be named")
	}
	ceo := m.deskCEO(ctx, corpID)
	if ceo == nil {
		return "", fmt.Errorf("no bot is free to sort the hangars")
	}
	moved, err := m.sortHangars(ctx, ceo, hangarSetupMax)
	if err != nil {
		rlogf("rolebots: hangar setup corp %d: %v", corpID, err)
		return "", fmt.Errorf("the hangars could not be sorted")
	}
	members, err := m.refreshArmRoles(ctx, corpID)
	if err != nil {
		rlogf("rolebots: hangar setup roles corp %d: %v", corpID, err)
	}
	return fmt.Sprintf("%s named, %s moved, %s given roles", countOf(named, "hangar"), countOf(moved, "stack"),
		countOf(members, "member")), nil
}
