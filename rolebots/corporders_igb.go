package rolebots

import (
	"context"
	"fmt"
	"math"
	"strconv"
	"strings"

	"gurimoon/esp"
)

// The Management page's fleet forms, and what withdrawing an order undoes. Every order is a row
// (corpcommands.go) the order desk carries out (corpcommanddesk.go) and the Operations page reports
// on; the page they sit on is corpmanage_igb.go.

// fleetHoursMin and fleetHoursMax bound how long a fleet order runs.
const (
	fleetHoursMin = 1
	fleetHoursMax = 24
)

func (p igbPage) ordersBanner(text string, bad bool) string {
	color := p.pal.Accent
	if bad {
		color = p.pal.Red
	}
	return "<table width=100% bgcolor=" + p.pal.Panel + "><tr><td>" + p.tint(color, esp.IGBText(text)) + "</td></tr></table><br>\n"
}

// keyAskBanner is the refusal of a page that takes the key itself (Relations, Alliance), with the
// way to a new one.
func (p igbPage) keyAskBanner() string {
	return "<table width=100% bgcolor=" + p.pal.Panel + "><tr><td>" + p.tint(p.pal.Red, "That portal key is not yours, or has lapsed. "+
		`<a href="`+esp.IGBHost()+managePath+`?key=request">Request a key</a> on the Management page.`) + "</td></tr></table><br>\n"
}

func selOpt(value, label string, selected bool) string {
	s := ""
	if selected {
		s = " selected"
	}
	return `<option value="` + esp.IGBText(value) + `"` + s + `>` + esp.IGBText(label) + `</option>`
}

func attrEsc(s string) string {
	return strings.NewReplacer(`&`, "&amp;", `"`, "&quot;", `<`, "&lt;", `>`, "&gt;").Replace(s)
}

// ── fleets ──────────────────────────────────────────────────────────────────

// fleetKinds is the fleets a division raises. Pure.
func fleetKinds(a corpArm) []struct{ slug, label string } {
	switch a {
	case armMining:
		return []struct{ slug, label string }{{ActMining, "Mining"}}
	case armSecurity:
		return []struct{ slug, label string }{{ActCombat, "Hunting pack"}, {ActSecurity, "Security patrol"}}
	}
	return nil
}

// fleetSizeTimeLines are the pilots and the hours, typed: as many pilots as the chair likes, the fleet
// setting out with whoever it has and taking on more as they come.
func (p *mgPage) fleetSizeTimeLines() string {
	return p.line("Pilots, at most", "size", p.cur("fleet", "size", "5"), 4,
		"The fleet sets out with whoever it can muster and takes on more as they come, up to this many.", "") +
		p.line("Run for", "hours", p.cur("fleet", "hours", "2"), 4, fmt.Sprintf("hours, %d to %d.", fleetHoursMin, fleetHoursMax), "")
}

func writeFleetForm(p *mgPage, b *strings.Builder, a corpArm) {
	if a == armMining {
		writeMiningFleetForm(p, b)
		return
	}
	b.WriteString(p.open("fleet"))
	b.WriteString(`<font size=3>Fleet: </font><select name="activity">`)
	for _, k := range fleetKinds(a) {
		b.WriteString(selOpt(k.slug, k.label, p.cur("fleet", "activity", "") == k.slug))
	}
	b.WriteString("</select><br><br>\n")
	b.WriteString(p.placeLine("Where to", p.cur("fleet", "place", "")) + p.leaderLine(a, "fleet"))
	b.WriteString(p.fleetSizeTimeLines())
	b.WriteString(p.repeatField("fleet") + p.submit("Raise fleet"))
}

// writeMiningFleetForm is a mining fleet's order: where, the office its ore goes to, how many, how long,
// and the minerals it is wanted for, first to last.
func writeMiningFleetForm(p *mgPage, b *strings.Builder) {
	def := ""
	if _, st, _ := p.m.corpDepositTarget(p.ctx, p.corpID); st != 0 {
		def = strconv.FormatInt(st, 10)
	}
	off, n := p.m.officeSelect(p.ctx, "drop", p.corpID, p.cur("fleet", "drop", def), "")
	if n == 0 {
		b.WriteString(p.pg.dim3("The corporation rents no office yet: a mining fleet drops its ore into the corporation hangar at one.") + "<br>")
		return
	}
	b.WriteString(p.open("fleet") + mgHidden("activity", ActMining) + "<br>")
	b.WriteString(p.placeLine("Where to mine", p.cur("fleet", "place", "")))
	b.WriteString(p.lineHTML("Drop the ore at", off,
		"Into the corporation hangar there. The fleet works the belts nearest this office first and moves outward as they empty."))
	b.WriteString(p.fleetSizeTimeLines())
	b.WriteString(p.lineHTML("Minerals wanted, first to last", p.mineralRankSelects(),
		"The fleet digs the ore richest in the first mineral it finds, then the next. Pick — to leave a place empty."))
	b.WriteString(p.repeatField("fleet") + p.submit("Raise fleet"))
}

// mineralRankSelects is the mineral priority list: one select a place, the factory's shortfall first.
func (p *mgPage) mineralRankSelects() string {
	order := p.m.fleetMineralDefault(p.ctx, p.corpID)
	var b strings.Builder
	for i := range fleetMinerals {
		name := "m" + strconv.Itoa(i+1)
		def := ""
		if i < len(order) {
			def = strconv.FormatInt(order[i], 10)
		}
		cur := p.cur("fleet", name, def)
		b.WriteString(`<font size=3>` + strconv.Itoa(i+1) + `. </font><select name="` + name + `">` + selOpt("", "—", cur == ""))
		for _, id := range fleetMinerals {
			v := strconv.FormatInt(id, 10)
			b.WriteString(selOpt(v, fleetMineralNames[id], cur == v))
		}
		b.WriteString(`</select> `)
	}
	return b.String()
}

// fleetSize reads the pilots: a whole number, at least a fleet.
func (p *mgPage) fleetSize() (int, string) {
	n, err := strconv.Atoi(strings.TrimSpace(p.q.Get("size")))
	if err != nil || n < gangMinMembers {
		return 0, fmt.Sprintf("Give the most pilots the fleet may take, %d or more.", gangMinMembers)
	}
	return n, ""
}

// fleetMinutes reads how long the fleet runs, in hours, as minutes.
func (p *mgPage) fleetMinutes() (int, string) {
	h, err := strconv.ParseFloat(strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(strings.ToLower(p.q.Get("hours"))), "h")), 64)
	if err != nil || math.IsNaN(h) || h < fleetHoursMin || h > fleetHoursMax {
		return 0, fmt.Sprintf("A fleet runs for %d to %d hours.", fleetHoursMin, fleetHoursMax)
	}
	return int(math.Round(h * 60)), ""
}

// fleetMineralRanks reads the mineral priority list, in order, empty places skipped.
func (p *mgPage) fleetMineralRanks() ([]int64, string) {
	var out []int64
	seen := map[int64]bool{}
	for i := range fleetMinerals {
		v := strings.TrimSpace(p.q.Get("m" + strconv.Itoa(i+1)))
		if v == "" {
			continue
		}
		id, err := strconv.ParseInt(v, 10, 64)
		if err != nil || !isFleetMineral(id) {
			return nil, "Pick minerals from the list."
		}
		if seen[id] {
			return nil, fleetMineralNames[id] + " is listed twice."
		}
		seen[id] = true
		out = append(out, id)
	}
	if len(out) == 0 {
		return nil, "Name at least one mineral the fleet is wanted for."
	}
	return out, ""
}

// fleetOpenRefusal is why another fleet order cannot be given now, "" when it can. The CEO's fleets
// are counted apart: a division's two do not stop the CEO raising one.
func (p *mgPage) fleetOpenRefusal(a corpArm) string {
	open := 0
	for _, c := range p.m.listCorpCommands(p.ctx, p.corpID, 50) {
		if c.Kind == cmdKindFleet && c.Open() && c.PosterCEO == p.scope.CEO && (p.scope.CEO || c.Arm == string(a)) {
			open++
		}
	}
	if int64(open) >= humanFleetMaxOpen.Load() {
		return fmt.Sprintf("There are already %d fleet order(s) in hand — wait for one to finish or withdraw it.", open)
	}
	return ""
}

func parseFleetForm(p *mgPage, a corpArm, hidden map[string]string) ([]corpCommand, string, string) {
	act, ok := p.q.Get("activity"), false
	for _, k := range fleetKinds(a) {
		ok = ok || k.slug == act
	}
	if !ok {
		return nil, "", "Pick the kind of fleet."
	}
	if a == armMining {
		return parseMiningFleetForm(p, a, hidden)
	}
	place, where, bad := p.placeField()
	if bad != "" {
		return nil, "", bad
	}
	size, bad := p.fleetSize()
	if bad != "" {
		return nil, "", bad
	}
	dur, bad := p.fleetMinutes()
	if bad != "" {
		return nil, "", bad
	}
	if why := p.fleetOpenRefusal(a); why != "" {
		return nil, "", why
	}
	pay := cmdFleetPayload{Activity: act, SystemName: where, Size: size, DurationMin: dur}
	pay.SystemID, pay.AreaID = splitPlace(place)
	led := ""
	l, bad := p.leaderField(a)
	if bad != "" {
		return nil, "", bad
	}
	if pay.LeaderID = l.CharID; l.CharID != 0 {
		led = ", led by <b>" + esp.IGBText(l.Name) + "</b>" + fmt.Sprintf(" (Leadership %d)", l.Leadership)
	}
	for _, k := range []string{"activity", "place", "leader", "size", "hours"} {
		hidden[k] = p.q.Get(k)
	}
	cmd := corpCommand{Kind: cmdKindFleet, Payload: encodeCommandPayload(pay), ExpiresAt: clock.Unix() + orderTTLHours.Load()*3600}
	takes := "A commander with a hull for the seat"
	if pay.LeaderID != 0 {
		takes = esp.IGBText(p.m.charNameOr(p.ctx, pay.LeaderID))
	}
	return []corpCommand{cmd}, igbF3(fmt.Sprintf("Raise a <b>%s</b> fleet of up to <b>%d</b> pilots to <b>%s</b> %s for <b>%s</b>%s.",
		strings.ToLower(activityLabel(act)), size, esp.IGBText(where), p.placeNote(place), durationWords(dur), led)) + "<br>" +
		p.pg.dim3(takes+" takes it up within a minute and musters at their home station. "+
			"If that cannot be done, the order is retried and then refused with the reason.") + "<br><br>", ""
}

// parseMiningFleetForm reads a mining fleet's order.
func parseMiningFleetForm(p *mgPage, a corpArm, hidden map[string]string) ([]corpCommand, string, string) {
	place, where, bad := p.placeFieldWithin(miningPlaceSecMin)
	if bad != "" {
		return nil, "", bad
	}
	drop, bad := p.office("drop")
	if bad != "" {
		return nil, "", bad
	}
	size, bad := p.fleetSize()
	if bad != "" {
		return nil, "", bad
	}
	dur, bad := p.fleetMinutes()
	if bad != "" {
		return nil, "", bad
	}
	minerals, bad := p.fleetMineralRanks()
	if bad != "" {
		return nil, "", bad
	}
	if why := p.fleetOpenRefusal(a); why != "" {
		return nil, "", why
	}
	pay := cmdFleetPayload{Activity: ActMining, SystemName: where, Size: size, DurationMin: dur, DropStationID: drop, Minerals: minerals}
	pay.SystemID, pay.AreaID = splitPlace(place)
	for _, k := range []string{"activity", "place", "drop", "size", "hours"} {
		hidden[k] = p.q.Get(k)
	}
	for i := range fleetMinerals {
		k := "m" + strconv.Itoa(i+1)
		hidden[k] = p.q.Get(k)
	}
	cmd := corpCommand{Kind: cmdKindFleet, Payload: encodeCommandPayload(pay), ExpiresAt: clock.Unix() + orderTTLHours.Load()*3600}
	return []corpCommand{cmd}, igbF3(fmt.Sprintf("Raise a <b>mining</b> fleet of up to <b>%d</b> pilots in <b>%s</b> %s for <b>%s</b>, "+
		"dropping its ore at <b>%s</b>, wanted for <b>%s</b>.",
		size, esp.IGBText(where), p.placeNoteWithin(place, miningPlaceSecMin), durationWords(dur), esp.IGBText(p.m.stationLabel(p.ctx, drop)),
		esp.IGBText(strings.Join(mineralListWords(minerals), ", ")))) + "<br>" +
		p.pg.dim3("A commander with a hull for the seat takes it up within a minute, musters at their home station and sets out with "+
			"whoever is ready; more members join it as they come free. The ore goes into the corporation hangar at that office. "+
			"If it cannot be done, the order is retried and then refused with the reason.") + "<br><br>", ""
}

// ── the directive ───────────────────────────────────────────────────────────

func writeDirectiveForm(p *mgPage, b *strings.Builder, _ corpArm) {
	b.WriteString(p.open("directive"))
	for _, a := range directiveActivities() {
		b.WriteString(`<font size=3>` + esp.IGBText(a.Label) + `: </font><input type="text" name="w_` + a.Slug + `" size="4" value="` +
			attrEsc(p.cur("directive", "w_"+a.Slug, "")) + `"><font size=2> %</font>&nbsp;&nbsp; `)
	}
	b.WriteString(`<br><font size=3>Push: </font><select name="push">`)
	for _, x := range []string{"gentle", "firm", "hard"} {
		b.WriteString(selOpt(x, x, p.cur("directive", "push", "firm") == x))
	}
	b.WriteString(`</select><br><font size=3>Ore: keep </font><select name="oreshare">`)
	cur := p.cur("directive", "oreshare", oreShareStep(p.m.corpOreShare(p.ctx, p.corpID)))
	for _, s := range oreShareChoices {
		b.WriteString(selOpt(s.v, s.l, cur == s.v))
	}
	b.WriteString(`</select> ` + p.pg.dim3("of the ore the fleets bring in for production; the rest the Sales division may list") +
		`<br>` + holdField(p.cur("directive", "days", ""), "7") + p.renewField("directive") + `<br>` + p.submit("Set directive"))
}

// oreShareChoices is what the Directive offers for the ore kept for production.
var oreShareChoices = []struct{ v, l string }{
	{"0", "nothing — sell it all"}, {"25", "a quarter"}, {"50", "half"}, {"75", "three quarters"}, {"100", "all of it"},
}

// oreShareStep is a kept share as the nearest of the Directive's choices. Pure.
func oreShareStep(f float64) string {
	return strconv.Itoa(int(math.Round(clampRange(f, 0, 1)*4)) * 25)
}

// oreShareWords says a kept share in words. Pure.
func oreShareWords(f float64) string {
	switch {
	case f <= 0:
		return "ore sold"
	case f >= 1:
		return "all ore kept"
	}
	return fmt.Sprintf("%.0f%% of ore kept", f*100)
}

// directiveActivities is what the chair may weigh: the catalogue's own
// careers, not its tactics.
func directiveActivities() []ActivityDef {
	var out []ActivityDef
	for _, a := range activityCatalog {
		if a.Tactic {
			continue
		}
		out = append(out, a)
	}
	return out
}

func parseDirectiveForm(p *mgPage, _ corpArm, hidden map[string]string) ([]corpCommand, string, string) {
	weights := map[string]float64{}
	total := 0.0
	for _, a := range directiveActivities() {
		v := strings.TrimSpace(p.q.Get("w_" + a.Slug))
		if v == "" {
			continue
		}
		f, err := strconv.ParseFloat(v, 64)
		if err != nil || f < 0 || f > 1000 {
			return nil, "", "Shares are whole percentages."
		}
		if f > 0 {
			weights[a.Slug] = f
			total += f
		}
		hidden["w_"+a.Slug] = v
	}
	if total <= 0 {
		return nil, "", "Give at least one activity a share."
	}
	for k := range weights {
		weights[k] /= total
	}
	strength := 1.0
	push := p.q.Get("push")
	switch push {
	case "gentle":
		strength = 0.5
	case "hard":
		strength = 1.5
	default:
		push = "firm"
	}
	days, _ := strconv.Atoi(p.q.Get("days"))
	if days < 1 || int64(days) > directiveHoldMax.Load() {
		return nil, "", fmt.Sprintf("A directive is held for 1 to %d day(s).", directiveHoldMax.Load())
	}
	hidden["push"], hidden["days"] = push, p.q.Get("days")
	pay := cmdDirectivePayload{Weights: weights, Strength: strength, HoldDays: days}
	ore := ""
	if v := strings.TrimSpace(p.q.Get("oreshare")); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 || n > 100 {
			return nil, "", "Pick how much ore is kept."
		}
		share := float64(n) / 100
		pay.OreShare = &share
		hidden["oreshare"] = v
		ore = ", <b>" + oreShareWords(share) + "</b>"
	}
	return []corpCommand{{Kind: cmdKindDirective, Payload: encodeCommandPayload(pay)}},
		igbF3(fmt.Sprintf("Directive: <b>%s</b>, pushed <b>%s</b>%s, held <b>%d</b> day(s).",
			esp.IGBText(directiveText(weights)), push, ore, days)) + "<br>" +
			p.pg.dim3("It takes effect within a minute and replaces whatever stood before.") + "<br><br>", ""
}

// ── withdrawing ─────────────────────────────────────────────────────────────

// withdrawCommand takes an open order back and undoes what it set going. Answers why not, "" when it
// is withdrawn.
func (m *Mod) withdrawCommand(ctx context.Context, c corpCommand, byID int64) string {
	switch c.Kind {
	case cmdKindFleet:
		if g, _ := getGang(ctx, m.db, c.RefID); g != nil && c.RefID != 0 {
			if g.State.OpPhase != gangOpWindDown && g.State.OpPhase != gangOpSettled {
				g.State.OpPhase = gangOpWindDown
				g.State.WindDownDeadline = clock.Unix() + WindDownSec()
				g.State.SiteSeq++
				_ = saveGangState(ctx, m.db, g.GangID, &g.State)
				m.narrateFleet(ctx, g.GangID, true, "The chair withdrew the order — winding down.")
			}
		}
		if p, ok := c.fleet(); ok && c.Status != cmdPending {
			m.clearFleetOrderOf(ctx, c.CorpID, deptForActivity(p.Activity), c.PosterID, p.SystemID, p.AreaID, p.OreNames)
		}
	case cmdKindStanding:
		if p, ok := c.standing(); ok && c.Status != cmdPending {
			m.clearFleetOrderOf(ctx, c.CorpID, p.Dept, c.PosterID, p.SystemID, p.AreaID, p.Ores)
		}
	case cmdKindDirective:
		if c.Status != cmdPending {
			_, _ = m.db.ExecContext(ctx, `DELETE FROM rolebot_corp_directive WHERE corporationID = ? AND setBy = 'human'`, c.CorpID)
			forgetCorpDirective(c.CorpID)
			if p, ok := c.directive(); ok && p.OreSaved {
				m.setChairOreShare(ctx, c.CorpID, p.OrePrev, "the chair's directive was withdrawn")
			}
		}
	case cmdKindWork:
		if c.RefID != 0 {
			m.withdrawWork(ctx, c.RefID)
			forgetWorkDesk(c.CorpID)
		}
	default:
		if c.Status != cmdPending {
			if why := m.undoOrgCommand(ctx, c); why != "" {
				return why
			}
		}
	}
	who := m.charNameOr(ctx, byID)
	_ = m.setCommandStatus(ctx, c.CommandID, cmdCancelled, "withdrawn by "+who)
	m.humanLog(ctx, c.CorpID, byID, "cancel", c.CommandID, 0, "%s withdrew the order: %s", who, c.Title(m, ctx))
	if byID != c.PosterID {
		m.mailPilot(ctx, c.PosterID, byID, "Order withdrawn: "+c.Title(m, ctx),
			who+" withdrew your order: "+esp.IGBText(c.Title(m, ctx))+" — "+esp.IGBText(c.Summary(m, ctx))+".")
	}
	return ""
}

// clearFleetOrderOf withdraws a department's standing order if it is still this one: one that
// replaced it stands.
func (m *Mod) clearFleetOrderOf(ctx context.Context, corpID int64, dept string, postedBy, systemID, areaID int64, ores string) {
	_, _ = m.db.ExecContext(ctx, `
		DELETE FROM rolebot_corp_fleet_orders
		 WHERE corporationID = ? AND activity = ? AND postedBy = ? AND systemID = ? AND areaID = ? AND oreNames = ? AND source = 'human'`,
		corpID, dept, postedBy, systemID, areaID, truncate(strings.Join(splitOres(ores), ","), 255))
}

// withdrawWork takes a work order back. Jobs already in the lines are finished and paid: the order
// shrinks to them, and closes when they are delivered.
func (m *Mod) withdrawWork(ctx context.Context, workID int64) {
	ws, err := m.queryWork(ctx, `WHERE workID = ? AND status = 'open'`, workID)
	if err != nil || len(ws) == 0 {
		return
	}
	w := ws[0]
	running := m.workClaimedExceptOpen(ctx, workID, 0)
	// A capsuleer's job carries no claim: read what the corporation has running of it.
	var jobs int
	_ = m.db.QueryRowContext(ctx, `
		SELECT COALESCE(SUM(runs), 0) FROM ramJobs
		 WHERE ownerID = ? AND containerID = ? AND activityID = ? AND outputTypeID = ? AND completedStatusID IN (0, 1)
		   AND (? = 0 OR installedItemID = ?)`,
		w.CorpID, w.StationID, workActivity(w.Kind), w.ProductTypeID, w.BPItemID, w.BPItemID).Scan(&jobs)
	running = min(max(running, jobs), w.RunsLeft())
	if running <= 0 {
		m.closeWork(ctx, workID, workVoid)
		return
	}
	wanted := w.RunsDone + running
	if _, err := m.db.ExecContext(ctx, `UPDATE rolebot_corp_work SET runsWanted = ? WHERE workID = ? AND status = 'open'`, wanted, workID); err != nil {
		rlogf("rolebots: withdraw work %d: %v", workID, err)
		return
	}
	if !payrollManaged(w.CorpID) {
		_ = m.openCommit(ctx, w.CorpID, "work", workID, w.WagePerRun*float64(wanted))
	}
}

// systemByName resolves a solar system by name, case-insensitively.
func (m *Mod) systemByName(ctx context.Context, name string) int64 {
	name = strings.TrimSpace(name)
	if name == "" {
		return 0
	}
	var id int64
	_ = m.db.QueryRowContext(ctx,
		`SELECT solarSystemID FROM mapSolarSystems WHERE LOWER(solarSystemName) = LOWER(?) LIMIT 1`, name).Scan(&id)
	return id
}
