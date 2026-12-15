package rolebots

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	evedb "gurimoon/db"
	"gurimoon/esp"
)

// The Briefing: the human CEO's page of the Management desk (div=brief). What a bot CEO's think
// would notice and a person otherwise has to go looking for, on one page:
//
//   - Needs you: orders refused or lapsed, settings about to run out, letters on the desk,
//     applications in the corporation window, members threatening to leave, wages the wallet could
//     not cover, bases too full to work in.
//   - Runs by itself: the standing instructions (corpkeep.go), each with its stop.
//   - Settings in force: every held setting, when it ends, with "hold again" and "withdraw".
//   - The ledger: rolebot_ceo_actions, everything done in the corporation's name by whom, paged.
//
// Links only: the actions open the same forms as the rest of the desk, which act the moment they are sent.

const (
	mgBrief = "brief"

	briefLookbackSec  = 7 * 86400
	briefHoldSoonSec  = 48 * 3600
	briefMoraleSec    = 14 * 86400
	briefLedgerPage   = 30
	briefLedgerMaxPgs = 50
)

// briefItem is one thing that needs the chair: what, when, and the way to act on it.
type briefItem struct {
	What, When, Act string
	Shade           string
}

// briefNeeds is everything that needs the chair now, most pressing first.
func (p *mgPage) briefNeeds() []briefItem {
	ctx, m := p.ctx, p.m
	now := clock.Unix()
	var out []briefItem
	cmds := m.listCorpCommands(ctx, p.corpID, 200)
	// Settings about to run out with nobody renewing them.
	for _, c := range cmds {
		end := holdEnd(c)
		if c.Status != cmdLive || end == 0 || c.persist().Renew || end-now > briefHoldSoonSec {
			continue
		}
		out = append(out, briefItem{
			What:  igbF3("<b>"+esp.IGBText(c.Title(m, ctx))+"</b> runs out") + " " + p.pg.soft(esp.IGBText(c.Summary(m, ctx))),
			When:  p.pg.tint(p.pg.pal.Amber, "in "+fmtDuration(max(end-now, 0))),
			Act:   igbF3(p.link(mgBrief, "hold again", "form", "renew", "id", strconv.FormatInt(c.CommandID, 10))),
			Shade: igbShadeMuster,
		})
	}
	// Orders the desk could not carry out.
	for _, c := range cmds {
		if (c.Status != cmdRefused && c.Status != cmdExpired) || now-c.ClosedAt > briefLookbackSec || c.Kind == cmdKindChat {
			continue
		}
		verb := "refused"
		if c.Status == cmdExpired {
			verb = "lapsed untaken"
		}
		act := ""
		if againable(c.Kind) && mayCancelCommand(p.scope, c) {
			act = igbF3(p.link(mgBrief, "give again", "form", "again", "id", strconv.FormatInt(c.CommandID, 10)))
		}
		out = append(out, briefItem{
			What: igbF3("<b>"+esp.IGBText(c.Title(m, ctx))+"</b> "+verb) + " " + p.pg.soft(esp.IGBText(c.Result)),
			When: p.pg.dim(fmtDuration(now-c.ClosedAt) + " ago"),
			Act:  act,
		})
	}
	// Letters on the diplomatic desk.
	if ls, err := m.lettersWhere(ctx, `toCorpID = ? AND status = ?`, p.corpID, letterDelivered); err == nil {
		for _, l := range ls {
			out = append(out, briefItem{
				What: igbF3("<b>" + esp.IGBText(corpNameOf(ctx, m.db, l.FromCorpID)) + "</b> proposes " + esp.IGBText(letterKindWords(l.Kind))),
				When: p.pg.dim("waiting"),
				Act:  igbF3(`<a href="` + esp.IGBHost() + relationsPath + "?s=" + attrEsc(p.token) + `">answer</a>`),
			})
		}
	}
	// Applications, answered in the corporation window.
	var apps int64
	_ = m.db.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM chrApplications
		 WHERE corporationID = ? AND status IN (?, ?) AND COALESCE(deleted, 0) = 0`,
		p.corpID, evedb.AppAppliedByCharacter, evedb.AppRenegotiatedByCharacter).Scan(&apps)
	if apps > 0 {
		answer := "answer them in the corporation window"
		for _, h := range m.corpHeads(ctx, p.corpID) {
			if h.Flags&headFlagApplicant != 0 && m.botFlown(h.CharID) {
				answer = "your division heads answer them"
				break
			}
		}
		out = append(out, briefItem{What: igbF3(fmt.Sprintf("<b>%d</b> application(s) to join", apps)) + " " + p.pg.soft(answer),
			When: p.pg.dim("waiting")})
	}
	// Members who have said they may leave.
	if rows, err := m.db.QueryContext(ctx, `
		SELECT e.characterID, MAX(e.at) FROM rolebot_corp_morale_events e
		  JOIN character_ ch ON ch.characterID = e.characterID AND ch.corporationID = e.corporationID
		 WHERE e.corporationID = ? AND e.kind = ? AND e.at >= ?
		 GROUP BY e.characterID ORDER BY MAX(e.at) DESC LIMIT 12`, p.corpID, mkWarned, now-briefMoraleSec); err == nil {
		for rows.Next() {
			var id, at int64
			if rows.Scan(&id, &at) != nil {
				continue
			}
			out = append(out, briefItem{
				What: igbF3("<b>"+esp.IGBText(m.charNameOr(ctx, id))+"</b> is unhappy and may leave") + " " +
					p.pg.soft("pay, a post that suits it, or time off the line"),
				When: p.pg.dim(fmtDuration(now-at) + " ago"),
				Act:  igbF3(p.link(mgPeople, "see the roster")),
			})
		}
		rows.Close()
	}
	// Wages written down and not yet paid.
	var owed float64
	var owedN int64
	_ = m.db.QueryRowContext(ctx, `SELECT COALESCE(SUM(amount), 0), COUNT(*) FROM rolebot_corp_owed WHERE corporationID = ?`, p.corpID).
		Scan(&owed, &owedN)
	if owed > 0 {
		out = append(out, briefItem{
			What: igbF3(fmt.Sprintf("<b>%s</b> owed in wages", iskString(owed))) + " " +
				p.pg.soft(fmt.Sprintf("%d wage(s) due; paid when the payroll is processed (Corporation, Payroll)", owedN)),
			When: p.pg.tint(p.pg.pal.Red, "owing"),
		})
	}
	// Bases too full to work in.
	for _, kind := range []string{pressureMfg, pressureLab} {
		press, err := m.basePressures(ctx, p.corpID, kind)
		if err != nil {
			continue
		}
		for st, bp := range press {
			if !bp.Full {
				continue
			}
			what := "factory lines"
			if kind == pressureLab {
				what = "laboratories"
			}
			out = append(out, briefItem{
				What: igbF3("<b>"+esp.IGBText(m.stationLabel(ctx, st))+"</b>: the "+what+" are full") + " " +
					p.pg.soft("members wait or are turned away; another office would take the overflow"),
				When: p.pg.dim("lately"),
			})
		}
	}
	return out
}

// writeBrief is the Briefing.
func (p *mgPage) writeBrief(b *strings.Builder) {
	ctx, m := p.ctx, p.m
	now := clock.Unix()
	p.masthead(b, esp.CorpLogo(p.corpID, 48), p.pg.pal.Title, "Briefing",
		"What needs you, what runs by itself, and everything done in the corporation's name.", 0, "")
	needs := p.briefNeeds()
	cmds := m.listCorpCommands(ctx, p.corpID, 200)
	var held, standing []corpCommand
	for _, c := range cmds {
		if c.Status == cmdLive && holdEnd(c) > 0 {
			held = append(held, c)
		}
	}
	standing = m.standingOrders(ctx, p.corpID)
	p.pg.statStrip(b, []igbStat{
		{Label: "Needs you", Value: strconv.Itoa(len(needs))},
		{Label: "Runs by itself", Value: strconv.Itoa(len(standing)), Note: "standing instructions"},
		{Label: "Settings in force", Value: strconv.Itoa(len(held))},
		{Label: "Free to spend", Value: esp.ISKShort(m.chairFree(ctx, p.corpID)), Note: "ISK above the reserve"},
	})
	b.WriteString("<br>\n")

	np := esp.Panel{Title: "Needs you", Note: "most pressing first", Width: []string{"", "110", "90"}, Align: []string{"", "", "right"},
		Empty: "Nothing needs you. The corporation is running on your orders."}
	for _, it := range needs {
		np.Rows = append(np.Rows, []string{it.What, it.When, it.Act})
		np.Shades = append(np.Shades, it.Shade)
	}
	esp.PanelGrid(b, p.pg.pal, [][]esp.Panel{{np}})
	b.WriteString("<br>\n")

	sp := esp.Panel{Title: "Runs by itself", Note: "renewed, given again or restocked by the desk", Width: []string{"", "150", "60"},
		Align: []string{"", "", "right"},
		Empty: "No standing instructions. Tick “renew” on a setting, or give a fleet, haul or buy order again daily or weekly."}
	for _, c := range standing {
		k := c.persist()
		state := p.pg.soft(esp.IGBText(persistWords(k)))
		switch {
		case c.Open():
			state += "<br>" + p.pg.tint(commandColor(p.pg, c.Status), commandWords(c.Status))
		case k.RepeatSec > 0:
			state += "<br>" + p.pg.dim("next in "+fmtDuration(max(c.PostedAt+k.RepeatSec-now, 0)))
		case k.StockTarget > 0:
			state += "<br>" + p.pg.dim("watching the hangar")
		}
		sp.Rows = append(sp.Rows, []string{
			igbF3("<b>"+esp.IGBText(c.Title(m, ctx))+"</b>") + " " + p.pg.soft(esp.IGBText(c.Summary(m, ctx))) + p.armTag(c),
			state,
			igbF3(p.link(mgBrief, "stop", "form", "stop", "id", strconv.FormatInt(c.CommandID, 10))),
		})
	}
	hp := esp.Panel{Title: "Settings in force", Width: []string{"", "120", "120"}, Align: []string{"", "", "right"},
		Empty: "No setting is held: the corporation follows its own leaning."}
	for _, c := range held {
		end := holdEnd(c)
		when := p.pg.soft("until " + esp_YC(end))
		if c.persist().Renew {
			when += "<br>" + p.pg.tint(p.pg.pal.Green, "renews itself")
		} else if end-now <= briefHoldSoonSec {
			when += "<br>" + p.pg.tint(p.pg.pal.Amber, "ends in "+fmtDuration(max(end-now, 0)))
		}
		act := ""
		if mayCancelCommand(p.scope, c) {
			id := strconv.FormatInt(c.CommandID, 10)
			act = igbF3(p.link(mgBrief, "hold again", "form", "renew", "id", id) + " &middot; " + p.link(mgBrief, "withdraw", "form", "cancel", "id", id))
		}
		hp.Rows = append(hp.Rows, []string{
			igbF3("<b>"+esp.IGBText(c.Title(m, ctx))+"</b>") + " " + p.pg.soft(esp.IGBText(c.Summary(m, ctx))), when, act,
		})
	}
	esp.PanelGrid(b, p.pg.pal, [][]esp.Panel{{sp}, {hp}})
	b.WriteString("<br>\n")
	p.writeLedger(b)
}

// armTag names the division an order went to, for the corporation-wide lists. Pure but for the page.
func (p *mgPage) armTag(c corpCommand) string {
	if c.Arm == "" {
		return ""
	}
	return "<br><font size=2 color=" + armColor(corpArm(c.Arm)) + ">" + esp.IGBText(armLabel(corpArm(c.Arm))) + "</font>"
}

// standingOrders is a corporation's orders with standing instructions that are still in play: open,
// or closed and waiting for their follow-on.
func (m *Mod) standingOrders(ctx context.Context, corpID int64) []corpCommand {
	rows, err := m.db.QueryContext(ctx, `
		SELECT `+cmdCols+` FROM rolebot_corp_commands c
		 WHERE c.corporationID = ?
		   AND (c.payload LIKE '%"renew"%' OR c.payload LIKE '%"repeatSec"%' OR c.payload LIKE '%"stockTarget"%')
		   AND (c.status IN ('pending','claimed','live')
		        OR (c.status IN ('done','expired') AND c.closedAt > ?
		            AND NOT EXISTS (SELECT 1 FROM rolebot_corp_command_notice n WHERE n.commandID = c.commandID AND n.kind = ?)))
		 ORDER BY c.postedAt DESC LIMIT 60`, corpID, clock.Unix()-followOnLookback, noticeFollowed)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []corpCommand
	for rows.Next() {
		if c, err := scanCommand(rows); err == nil && c.persist().any() {
			out = append(out, c)
		}
	}
	return out
}

// ledgerFilters are the ledger's views: everything, the chair's own orders, or what the bots did.
var ledgerFilters = []struct{ key, label, where string }{
	{"", "everything", ""},
	{"orders", "orders from the chair", " AND power = 'human'"},
	{"desks", "what the desks did", " AND power <> 'human'"},
}

// writeLedger is rolebot_ceo_actions for the corporation, newest first, a page at a time.
func (p *mgPage) writeLedger(b *strings.Builder) {
	ctx, m := p.ctx, p.m
	view := p.q.Get("lv")
	where := ""
	var links []string
	for _, f := range ledgerFilters {
		if f.key == view {
			where = f.where
			links = append(links, "<b>"+f.label+"</b>")
		} else {
			links = append(links, p.link(mgBrief, f.label, "lv", f.key))
		}
	}
	page, _ := strconv.Atoi(p.q.Get("lp"))
	page = min(max(page, 0), briefLedgerMaxPgs)
	rows, err := m.db.QueryContext(ctx, `
		SELECT at, power, verb, detail, COALESCE(actorID, 0), ceoID FROM rolebot_ceo_actions
		 WHERE corporationID = ?`+where+`
		 ORDER BY at DESC LIMIT ? OFFSET ?`, p.corpID, briefLedgerPage+1, page*briefLedgerPage)
	t := esp.Panel{Title: "The ledger", Note: "everything done in the corporation's name", Width: []string{"90", "140", "", "90"},
		Align: []string{"", "", "", "right"}, Empty: "Nothing written yet."}
	more := false
	if err == nil {
		for rows.Next() {
			var at, actor, ceo int64
			var power, verb, detail string
			if rows.Scan(&at, &power, &verb, &detail, &actor, &ceo) != nil {
				continue
			}
			if len(t.Rows) == briefLedgerPage {
				more = true
				break
			}
			who := actor
			if who == 0 {
				who = ceo
			}
			kind := power
			if power == "human" {
				kind = "order"
			}
			t.Rows = append(t.Rows, []string{
				p.pg.dim(ycDate(time.Unix(at, 0))) + "<br>" + p.pg.dim(fmtDuration(clock.Unix()-at)+" ago"),
				igbF3(esp.IGBText(m.charNameOr(ctx, who))),
				p.pg.soft(esp.IGBText(detail)),
				p.pg.dim(esp.IGBText(kind + " · " + verb)),
			})
		}
		rows.Close()
	}
	esp.PanelGrid(b, p.pg.pal, [][]esp.Panel{{t}})
	var nav []string
	if page > 0 {
		nav = append(nav, p.link(mgBrief, "&laquo; newer", "lv", view, "lp", strconv.Itoa(page-1)))
	}
	if more && page < briefLedgerMaxPgs {
		nav = append(nav, p.link(mgBrief, "older &raquo;", "lv", view, "lp", strconv.Itoa(page+1)))
	}
	b.WriteString(igbF3("Show: "+strings.Join(links, " &middot; ")) + "<br>")
	if len(nav) > 0 {
		b.WriteString(igbF3(strings.Join(nav, " &nbsp; ")) + "<br>")
	}
	b.WriteString("<br>\n")
}
