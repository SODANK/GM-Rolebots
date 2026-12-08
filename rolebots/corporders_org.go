package rolebots

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"gurimoon/esp"
)

// The Management page's settings (corpcommands_org.go), the CEO's alone: where the corporation's
// effort goes, what it is, its budget and its hangars. Also the field helpers
// the page's forms share.

func unixTime(unix int64) time.Time { return time.Unix(unix, 0) }

// orgMember is a member the chair may place or name.
type orgMember struct {
	CharID int64
	Name   string
}

// orgMembers is the corporation's active bots, by name.
func (m *Mod) orgMembers(ctx context.Context, corpID int64) []orgMember {
	rows, err := m.db.QueryContext(ctx, `
		SELECT ch.characterID, ch.characterName
		  FROM character_ ch
		  JOIN rolebot_characters b ON b.characterID = ch.characterID AND b.enabled = 1
		 WHERE ch.corporationID = ? AND ch.accountID > 0
		 ORDER BY ch.characterName`, corpID)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []orgMember
	for rows.Next() {
		var o orgMember
		if rows.Scan(&o.CharID, &o.Name) == nil {
			out = append(out, o)
		}
	}
	return out
}

func memberSelect(name string, members []orgMember, cur string, none string) string {
	var b strings.Builder
	b.WriteString(`<select name="` + name + `">`)
	if none != "" {
		b.WriteString(selOpt("", none, cur == ""))
	}
	for _, o := range members {
		v := strconv.FormatInt(o.CharID, 10)
		b.WriteString(selOpt(v, o.Name, cur == v))
	}
	b.WriteString(`</select>`)
	return b.String()
}

func (m *Mod) officeSelect(ctx context.Context, name string, corpID int64, cur string, none string) (string, int) {
	offices, _ := m.loadPostOffices(ctx, corpID)
	var b strings.Builder
	b.WriteString(`<select name="` + name + `">`)
	if none != "" {
		b.WriteString(selOpt("", none, cur == ""))
	}
	sort.Slice(offices, func(i, j int) bool { return offices[i].StationID < offices[j].StationID })
	for _, o := range offices {
		v := strconv.FormatInt(o.StationID, 10)
		b.WriteString(selOpt(v, m.stationLabel(ctx, o.StationID), cur == v))
	}
	b.WriteString(`</select>`)
	return b.String(), len(offices)
}

func holdField(cur string, def string) string {
	if cur == "" {
		cur = def
	}
	return ` <font size=3>held for </font><input type="text" name="days" size="3" value="` + attrEsc(cur) + `"><font size=3> day(s)</font>`
}

// parseHold reads a hold's days.
func (p *mgPage) parseHold(hidden map[string]string, def int) (int, string) {
	v := strings.TrimSpace(p.q.Get("days"))
	if v == "" {
		return def, ""
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 1 || int64(n) > directiveHoldMax.Load() {
		return 0, fmt.Sprintf("A setting is held for 1 to %d day(s).", directiveHoldMax.Load())
	}
	hidden["days"] = v
	return n, ""
}

// heldLine says what of a setting is in force.
func (p *mgPage) heldLine(kind string) string {
	if c := p.m.humanHold(p.ctx, p.corpID, kind); c != nil {
		return p.pg.dim3("In force: "+esp.IGBText(orgHoldLine(c, p.m, p.ctx))) + "<br>"
	}
	return ""
}

func (p *mgPage) settingPreview(line, note string) string {
	return igbF3(line) + "<br>" + p.pg.dim3(note) + "<br><br>"
}

// settingForms is the corporation's own settings, on the CEO's Corporation page.
func settingForms() []mgForm {
	return []mgForm{
		{Form: "directive", Icon: uiTile("07_07"), Title: "Directive", Short: "where effort goes, what ore is kept",
			Note: "Where the corporation's effort goes. Shares are relative; the push is how hard members lean toward it. " +
				"Held for the days you say.",
			Write: writeDirectiveForm, Parse: parseDirectiveForm},
		{Form: "tags", Icon: logoTile, Title: "Identity", Short: "what the corporation is",
			Note:  "What the corporation is, in up to three words the members act on: what its fleets do, what it recruits for, what it builds.",
			Write: writeTagsForm, Parse: parseTagsForm},
		{Form: "budget", Icon: uiTile("07_12"), Title: "Payroll", Short: "pay rates, wages due",
			Note: "What the corporation pays for each kind of work, and the wages it owes. Work is written down as due when it is done " +
				"and paid when the payroll is processed: by the bot heading Finance if there is one, otherwise only when you press the button.",
			Write: writeBudgetForm, Parse: parseBudgetForm},
		{Form: "hangars", Icon: uiTile("17_01"), Title: "Hangars", Short: "where the war chest stands",
			Note: "Which hangar the Armory, the Fleet Yard and Spoils stand in. Left automatic, the corporation places them where its fleets " +
				"need them; choose one to put it somewhere yourself, or none to go without. Each division's members get the hangar roles " +
				"for the hangars it owns.",
			Write: writeHangarsForm, Parse: parseHangarsForm},
	}
}

// ── identity ────────────────────────────────────────────────────────────────

func writeTagsForm(p *mgPage, b *strings.Builder, _ corpArm) {
	b.WriteString(p.heldLine(cmdKindTags) + p.open("tags"))
	for i := 1; i <= ceoTagMax; i++ {
		k := "tag" + strconv.Itoa(i)
		b.WriteString(`<select name="` + k + `">` + selOpt("", "—", p.cur("tags", k, "") == ""))
		for _, t := range ceoTagPool {
			b.WriteString(selOpt(t, corpTagLabel(t), p.cur("tags", k, "") == t))
		}
		b.WriteString(`</select> `)
	}
	b.WriteString(holdField(p.cur("tags", "days", ""), "30") + p.renewField("tags") + `<br>` + p.submit("Set identity"))
}

func parseTagsForm(p *mgPage, _ corpArm, hidden map[string]string) ([]corpCommand, string, string) {
	var tags []string
	seen := map[string]bool{}
	for i := 1; i <= ceoTagMax; i++ {
		t := p.q.Get("tag" + strconv.Itoa(i))
		if t == "" || seen[t] {
			continue
		}
		if !containsStr(ceoTagPool, t) {
			return nil, "", "That is not a word the corporation can be."
		}
		seen[t] = true
		tags = append(tags, t)
		hidden["tag"+strconv.Itoa(i)] = t
	}
	if len(tags) == 0 {
		return nil, "", "Pick at least one word."
	}
	d, bad := p.parseHold(hidden, 30)
	if bad != "" {
		return nil, "", bad
	}
	return []corpCommand{{Kind: cmdKindTags, Payload: encodeCommandPayload(cmdTagsPayload{Tags: tags, HoldDays: d})}},
		p.settingPreview(fmt.Sprintf("Declare the corporation a <b>%s</b> outfit, held %d day(s).", esp.IGBText(strings.Join(tags, " / ")), d),
			"Fleets, recruiting and the desks read these."), ""
}

// ── the payroll ─────────────────────────────────────────────────────────────

// payrollSubhead heads a group of the Payroll form's fields.
func payrollSubhead(p *mgPage, title, note string) string {
	return `<font size=3 color=` + p.pg.pal.Title + `><b>` + title + `</b></font> ` + p.pg.dim3(note) + "<br>"
}

func writeBudgetForm(p *mgPage, b *strings.Builder, _ corpArm) {
	writePayrollDue(p, b)
	ch := p.m.humanChairCharter(p.ctx, p.corpID)
	r := p.m.chairPayRates(p.ctx, p.corpID)
	levy := ""
	if c := p.m.humanHold(p.ctx, p.corpID, cmdKindBudget); c != nil {
		if pay, ok := c.budget(); ok && pay.LevyOn {
			levy = "1"
		}
	}
	b.WriteString(p.heldLine(cmdKindBudget) + p.open("budget"))
	b.WriteString(payrollSubhead(p, "Pay rates", "what each kind of work earns the member who did it"))
	b.WriteString(mgText("Mining:", "orewage", p.cur("budget", "orewage", pctField(r.Ore)), 4,
		"% of the delivered ore's refined value at the bid (default "+pctText(chairOreWageDefault)+")") + "<br>")
	b.WriteString(mgText("Production:", "buildwage", p.cur("budget", "buildwage", pctField(r.Build)), 4,
		"% of each run's value, on work orders posted from now (default "+pctText(defaultChairPayRates().Build)+")") + "<br>")
	b.WriteString(mgText("Services:", "service", p.cur("budget", "service", pctField(r.Service)), 4,
		"% of the standard rate for hauls, couriers, surveys, trade runs, carried prints, research copies and assignments") + "<br>")
	b.WriteString(mgText("Stipends:", "stipend", p.cur("budget", "stipend", pctField(ch.StipendShare)), 4,
		"% of the week's surplus, for members whose wallets run dry (paid by the head of Finance)") + "<br><br>")
	b.WriteString(payrollSubhead(p, "Treasury", "what the divisions may not spend"))
	b.WriteString(mgText("Reserve:", "reserve", p.cur("budget", "reserve", strconv.FormatFloat(ch.ReserveMonths, 'f', -1, 64)), 4,
		"months of office rent") + "<br><br>")
	b.WriteString(payrollSubhead(p, "Trade with members", "prices the corporation sets for its own people"))
	b.WriteString(mgText("Cost-plus: cost +", "store", p.cur("budget", "store", pctField(ch.StoreMarkup)), 4, "% on hulls built at cost-plus") + "<br>")
	b.WriteString(mgText("Buyback:", "buyback", p.cur("budget", "buyback", pctField(ch.BuybackFrac)), 4, "% of value for ore bought from members") + "<br>")
	lv := p.cur("budget", "levy", levy)
	b.WriteString(`<font size=3>Levy: </font><select name="levy">` + selOpt("", "off", lv == "") +
		selOpt("1", "on, a cut of members' harvest sales", lv == "1") + `</select><br>`)
	b.WriteString(holdField(p.cur("budget", "days", ""), "30") + p.renewField("budget") + `<br>` + p.submit("Set payroll"))
}

func parseBudgetForm(p *mgPage, _ corpArm, hidden map[string]string) ([]corpCommand, string, string) {
	bad := ""
	num := func(field string, def, most float64) float64 {
		v := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(p.q.Get(field)), "%"))
		if v == "" {
			return def
		}
		f, err := strconv.ParseFloat(v, 64)
		if err != nil || !(f >= 0 && f <= most) {
			bad = fmt.Sprintf("Mining pay is up to %.0f%%, production up to %.0f%%, services up to %.0f%% of the standard rate; "+
				"stipends and buyback are percentages, cost-plus up to 200%%, reserve up to 36 months.",
				chairOreWageMax*100, chairBuildWageMax*100, chairServiceRateMax*100)
			return 0
		}
		hidden[field] = v
		return f
	}
	// A rate left blank is the default, not a rate of nothing.
	rate := func(field string, most float64) *float64 {
		if strings.TrimSpace(p.q.Get(field)) == "" {
			return nil
		}
		f := num(field, 0, most) / 100
		return &f
	}
	reserve, stipend := num("reserve", 3, 36), num("stipend", 10, 100)
	store, buyback := num("store", 5, 200), num("buyback", 85, 100)
	ore, build, service := rate("orewage", chairOreWageMax*100), rate("buildwage", chairBuildWageMax*100), rate("service", chairServiceRateMax*100)
	if bad != "" {
		return nil, "", bad
	}
	d, bad := p.parseHold(hidden, 30)
	if bad != "" {
		return nil, "", bad
	}
	hidden["levy"] = p.q.Get("levy")
	pay := cmdBudgetPayload{ReserveMonths: reserve, StipendShare: stipend / 100, StoreMarkup: store / 100,
		BuybackFrac: buyback / 100, LevyOn: p.q.Get("levy") == "1", HoldDays: d,
		OreWage: ore, BuildWage: build, ServiceRate: service}
	cmd := corpCommand{Kind: cmdKindBudget, Payload: encodeCommandPayload(pay)}
	return []corpCommand{cmd}, p.settingPreview("Payroll: <b>"+esp.IGBText(cmd.orgSummary(p.m, p.ctx))+"</b>.",
		"Work done from now is owed at these rates; the divisions, the store, the buyback and the levy read the rest for the hold."), ""
}
