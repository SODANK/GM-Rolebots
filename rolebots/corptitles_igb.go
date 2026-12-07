package rolebots

import (
	"strconv"
	"strings"

	"gurimoon/esp"
)

// The Corporation page's Titles: whether the module keeps the corporation's titles, what each
// position and each department's ranks are called, and who wears what. The names are the
// corporation's overrides over its generated vocabulary (corptitlevocab.go); who holds which
// position is corptitles.go's. Saving is a setting, not an order: it is written and the titles are
// brought in line at once.

// titlePositionKeys is the positions the form names, in the order it lists them.
var titlePositionKeys = []string{titleKindCEO, titleKindDirector, titleKindFactory, tkHeadResearch, tkHeadMining,
	tkHeadSecurity, tkHeadSales, tkHeadInfra, tkHeadHR, titleKindTreasurer, titleKindPersonnel, titleKindMining, titleKindCombat}

// writeTitlesPanel is the Titles section: a line saying how it stands, and once opened the forms and
// the list of who wears what.
func (p *mgPage) writeTitlesPanel(b *strings.Builder) {
	ctx, m := p.ctx, p.m
	esp.Section(b, p.pg.pal, "Titles")
	auto := m.titlesManaged(ctx, p.corpID)
	state := "Titles are kept by hand."
	if auto {
		state = "Titles follow each member's division and rank, and change the moment a placement does."
	}
	open := p.q.Get("o") == "titles" || p.q.Get("form") == "titles" || p.q.Get("form") == "titleranks"
	if !open {
		b.WriteString(igbF3(esp.IGBText(state)+" "+p.link(mgCorp, "<b>titles &raquo;</b>", "o", "titles")) + "<br><br>\n")
		return
	}
	facts, err := getAnyCorpFacts(ctx, m.db, p.corpID)
	if err != nil || facts == nil {
		b.WriteString(p.pg.soft("The corporation could not be read.") + "<br>\n")
		return
	}
	set := m.titleSetFor(ctx, facts)
	b.WriteString(p.pg.dim3(esp.IGBText(state)+" A title somebody typed for a member is left as it is. Leave a name empty for the corporation's own.") + "<br><br>\n")

	// Positions, and the switch.
	b.WriteString(p.open("titles"))
	checked := ""
	if p.cur("titles", "auto", boolField(auto)) == "1" {
		checked = " checked"
	}
	if p.botCEO {
		b.WriteString(p.pg.dim3("Under a bot CEO the titles are always kept.") + mgHidden("auto", "1") + "<br>")
	} else {
		b.WriteString(`<input type="checkbox" name="auto" value="1"` + checked + `><font size=3> automate titles by division and rank</font><br><br>`)
	}
	t := esp.Panel{Title: "Positions", Align: []string{"", ""}, Width: []string{"200", ""}}
	for _, k := range titlePositionKeys {
		t.Rows = append(t.Rows, []string{p.pg.soft(esp.IGBText(titleKeyLabel(k))),
			`<input type="text" name="t_` + k + `" size="30" value="` + attrEsc(p.cur("titles", "t_"+k, set.Override(k))) + `">` +
				" " + p.pg.dim(esp.IGBText(set.Generated(k)))})
	}
	esp.PanelGrid(b, p.pg.pal, [][]esp.Panel{{t}})
	b.WriteString(p.submit("Save titles"))

	// One department's ranks at a time.
	arm := corpArm(p.cur("titleranks", "arm", p.q.Get("ladder")))
	if !validArm(arm) {
		arm = titleLadderArms[0]
	}
	var links []string
	for _, a := range titleLadderArms {
		label := esp.IGBText(armLabel(a))
		if a == arm {
			label = "<b>" + label + "</b>"
		}
		links = append(links, p.link(mgCorp, label, "o", "titles", "ladder", string(a)))
	}
	b.WriteString(igbF3("Ranks of: "+strings.Join(links, " &middot; ")) + "<br>\n")
	b.WriteString(p.open("titleranks") + mgHidden("arm", string(arm)))
	for r := 0; r < titleRungs; r++ {
		k := rankTitleKey(arm, r)
		b.WriteString(`<font size=3>` + strconv.Itoa(r+1) + ` </font><input type="text" name="t_` + k + `" size="18" value="` +
			attrEsc(p.cur("titleranks", "t_"+k, set.Override(k))) + `"> ` + p.pg.dim(esp.IGBText(set.Generated(k))) + `<br>`)
	}
	b.WriteString(p.pg.dim3("Rank 1 is a new member; an officer wears at least rank "+strconv.Itoa(chairOfficerRung+1)+".") +
		p.submit("Save "+armLabel(arm)+" ranks"))

	// Who wears what.
	claims, err := m.titleSlotClaims(ctx, p.corpID, set)
	if err != nil {
		return
	}
	plan, _, err := m.corpTitlePlan(ctx, p.corpID, facts, set, claims)
	if err != nil {
		return
	}
	w := esp.Panel{Title: "Who wears what", Align: []string{"", "", ""}, Width: []string{"", "", "150"}, Empty: "Nobody."}
	for _, mt := range plan {
		now := p.pg.dim("none")
		if mt.Cur != "" {
			now = igbF3(esp.IGBText(mt.Cur))
		}
		want, note := p.pg.dim("none"), ""
		if mt.Want != "" {
			want = igbF3("<b>" + esp.IGBText(mt.Want) + "</b>")
		}
		switch {
		case mt.Typed():
			note = p.pg.soft("typed by hand, kept")
		case mt.Stale():
			note = colored(p.pg.pal.Amber, "changes")
		}
		w.Rows = append(w.Rows, []string{igbF3(esp.IGBText(mt.Name)) + "<br>" + now, want, note})
	}
	esp.PanelGrid(b, p.pg.pal, [][]esp.Panel{{w}})
	b.WriteString("<br>\n")
}

func boolField(v bool) string {
	if v {
		return "1"
	}
	return ""
}

// saveTitles answers a Titles form: the names written over the corporation's own, the switch set,
// and when the titles are kept, every member's brought in line at once.
func (p *mgPage) saveTitles(form string) string {
	ctx, m := p.ctx, p.m
	if !p.scope.CEO {
		return p.pg.ordersBanner("Only the CEO names the corporation's titles.", true)
	}
	if !useNonce(p.charID, p.q.Get("n")) {
		return p.pg.ordersBanner("Those titles have already been saved.", true)
	}
	facts, err := getAnyCorpFacts(ctx, m.db, p.corpID)
	if err != nil || facts == nil {
		return p.pg.ordersBanner("The corporation could not be read. Try again shortly.", true)
	}
	set := m.titleSetFor(ctx, facts)
	ov := m.loadTitleOverrides(ctx, p.corpID)
	for _, k := range allTitleKeys() {
		field := "t_" + k
		if !p.q.Has(field) {
			continue
		}
		v, err := cleanTitleName(p.q.Get(field))
		if err != nil {
			return p.refuse(strings.ToUpper(err.Error()[:1]) + err.Error()[1:] + ".")
		}
		if v == "" || v == set.Generated(k) {
			delete(ov, k)
		} else {
			ov[k] = v
		}
	}
	if err := checkTitleOverrides(set, ov); err != nil {
		return p.refuse(strings.ToUpper(err.Error()[:1]) + err.Error()[1:] + ".")
	}
	if err := m.saveTitleOverrides(ctx, p.corpID, ov); err != nil {
		rlogf("rolebots: title overrides corp %d: %v", p.corpID, err)
		return p.pg.ordersBanner("The titles could not be saved. Try again shortly.", true)
	}
	auto := m.titlesManaged(ctx, p.corpID)
	if form == "titles" && !p.botCEO {
		auto = p.q.Get("auto") == "1"
		if err := setManageTitles(ctx, m.db, p.corpID, auto); err != nil {
			rlogf("rolebots: manage titles corp %d: %v", p.corpID, err)
			return p.pg.ordersBanner("The setting could not be saved. Try again shortly.", true)
		}
	}
	p.q.Del("form")
	if !auto {
		return p.pg.ordersBanner("Titles saved. They are kept by hand: nobody's title was changed.", false)
	}
	st, err := m.syncCorpTitlesErr(ctx, p.corpID)
	if err != nil {
		rlogf("rolebots: title sync corp %d: %v", p.corpID, err)
		return p.pg.ordersBanner("Titles saved, but the members' could not all be brought in line yet.", true)
	}
	m.humanLog(ctx, p.corpID, p.charID, "titles", p.corpID, 0, "%s set the corporation's titles", m.charNameOr(ctx, p.charID))
	return p.pg.ordersBanner("Titles saved: "+strconv.Itoa(st.Members)+" member title(s) and "+strconv.Itoa(st.Slots)+
		" title name(s) brought in line.", false)
}
