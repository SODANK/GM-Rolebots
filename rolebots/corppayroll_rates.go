package rolebots

// A human chair's Payroll: what the corporation pays for each kind of work, and the wages it owes.
// Work done for a human chair's corporation is written down as owed (corpowed.go) at the rates of
// the Payroll order (kind "budget", the order's name before it was the Payroll). Nothing leaves the
// wallet on its own unless a bot heads Finance: then that bot processes the payroll on its cadence
// (chairPayroll). Otherwise the wages wait on the Payroll panel until the chair processes them.

import (
	"context"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"sync"

	evedb "gurimoon/db"
	"gurimoon/esp"
)

const (
	// chairOreWageDefault is a human chair's pay for delivered ore: this share of its refined value
	// at the bid, what the corporation could sell it for. The bot-run labour credit (oreLabourFrac,
	// half the ask) feeds a profit-capped weekly pot; a human chair pays every unit in cash, so the
	// rate is the labour, not half the rock.
	chairOreWageDefault = 0.15
	chairOreWageMax     = 1.0
	// chairBuildWageDefault is the neutral charter's builder credit (corpceo_charter.go, greed 0): what
	// a human chair's board offers for a run with no Payroll order in force.
	chairBuildWageDefault = 0.08
	// chairBuildWageMax caps the share of a run's value the board may offer for building it.
	chairBuildWageMax = 0.5
	// chairServiceRateMax caps the scale on the standard rates for hauls, surveys and the rest.
	chairServiceRateMax = 3.0
	// oreWageWhy is the reason an ore drop's pay is owed under; its rate is the ore wage, never the
	// service scale.
	oreWageWhy = "fleet ore"
	// payDueShown is how many members the due list draws before it sums the rest.
	payDueShown = 25
)

// chairPayRates is what a human chair's corporation pays for its members' work.
type chairPayRates struct {
	Ore     float64 // share of delivered ore's refined value (bid side)
	Build   float64 // share of a built run's value, offered on new work orders
	Service float64 // scale on the standard rate for hauls, couriers, surveys, trade runs, prints, assignments
}

// defaultChairPayRates is the rates with no Payroll order in force. Pure.
func defaultChairPayRates() chairPayRates {
	return chairPayRates{Ore: chairOreWageDefault, Build: chairBuildWageDefault, Service: 1}
}

// rates is the order's pay rates over def: a rate the order leaves out stays the default. Pure.
func (p cmdBudgetPayload) rates(def chairPayRates) chairPayRates {
	if p.OreWage != nil {
		def.Ore = clampRange(*p.OreWage, 0, chairOreWageMax)
	}
	if p.BuildWage != nil {
		def.Build = clampRange(*p.BuildWage, 0, chairBuildWageMax)
	}
	if p.ServiceRate != nil {
		def.Service = clampRange(*p.ServiceRate, 0, chairServiceRateMax)
	}
	return def
}

// chairPayRates is a corporation's pay rates: the Payroll order's in force, else the defaults.
func (m *Mod) chairPayRates(ctx context.Context, corpID int64) chairPayRates {
	r := defaultChairPayRates()
	if c := m.humanHold(ctx, corpID, cmdKindBudget); c != nil {
		if p, ok := c.budget(); ok {
			r = p.rates(r)
		}
	}
	return r
}

// pctText words a fraction as a percentage, without a trailing ".0". Pure.
func pctText(f float64) string { return pctField(f) + "%" }

// corpOreWage is how a corporation values a delivery's ore for its members' pay, and the share it
// pays. A bot-run corporation credits labour at oreLabourFrac of the valuation the caller already
// has; a human chair pays its Payroll's ore rate of the bid valuation at the drop station.
func (m *Mod) corpOreWage(ctx context.Context, corpID, stationID int64, botValues map[int64]float64) (map[int64]float64, float64) {
	if _, human := humanChaired(corpID); !human || payrollManaged(corpID) {
		return botValues, oreLabourFrac()
	}
	return bidOrAsk(m.corpOreValuesAt(ctx, stationID, oreValueBid), botValues), m.chairPayRates(ctx, corpID).Ore
}

// bidOrAsk is the bid valuation, with the ask's for a type nobody bids on: a market with no buyers
// for what refines out of it still pays its miners. Pure.
func bidOrAsk(bid, ask map[int64]float64) map[int64]float64 {
	out := make(map[int64]float64, len(ask))
	for id, v := range ask {
		out[id] = v
	}
	for id, v := range bid {
		if v > 0 {
			out[id] = v
		}
	}
	return out
}

// chairServiceWage is a wage a human chair's corporation owes for work other than ore, at the
// Payroll's service rate. Pure.
func chairServiceWage(amount float64, why string, r chairPayRates) float64 {
	if why == oreWageWhy {
		return math.Floor(amount)
	}
	return math.Floor(amount * r.Service)
}

// payKindOf names the kind of work an owed wage was for, by its reason. Pure.
func payKindOf(why string) string {
	switch {
	case why == oreWageWhy:
		return "mining"
	case strings.HasSuffix(why, " haul"), why == "trade run", strings.HasPrefix(why, "carrying "):
		return "hauling"
	case why == "moon survey":
		return "survey"
	case why == "assignment":
		return "assignment"
	case strings.Contains(why, "research copies"):
		return "research"
	case strings.Contains(why, " run(s) of "):
		return "industry"
	}
	return "other"
}

// payDue is what the corporation owes one member.
type payDue struct {
	CharID int64
	Name   string
	Items  int
	Total  float64
	Since  int64          // the oldest wage's time
	Kinds  map[string]int // payKindOf -> wages
	ByKind map[string]float64
}

// kindsText words a member's wages by kind, the biggest first. Pure.
func (d payDue) kindsText() string {
	kinds := make([]string, 0, len(d.ByKind))
	for k := range d.ByKind {
		kinds = append(kinds, k)
	}
	sort.Slice(kinds, func(i, j int) bool {
		if d.ByKind[kinds[i]] != d.ByKind[kinds[j]] {
			return d.ByKind[kinds[i]] > d.ByKind[kinds[j]]
		}
		return kinds[i] < kinds[j]
	})
	parts := make([]string, 0, len(kinds))
	for _, k := range kinds {
		parts = append(parts, fmt.Sprintf("%s ×%d %s", k, d.Kinds[k], iskString(d.ByKind[k])))
	}
	return strings.Join(parts, ", ")
}

// groupPayDue folds owed rows into one line a member, the member owed the longest first. Pure.
func groupPayDue(rows []owedRow) []payDue {
	order, byChar := groupOwed(rows)
	out := make([]payDue, 0, len(order))
	for _, id := range order {
		d := payDue{CharID: id, Kinds: map[string]int{}, ByKind: map[string]float64{}}
		for i, it := range byChar[id] {
			if i == 0 || it.At < d.Since {
				d.Since = it.At
			}
			k := payKindOf(it.Why)
			d.Items++
			d.Total += it.Amount
			d.Kinds[k]++
			d.ByKind[k] += it.Amount
		}
		out = append(out, d)
	}
	return out
}

// wagesDue is everything the corporation owes its members, by member, and the sum.
func (m *Mod) wagesDue(ctx context.Context, corpID int64) ([]payDue, float64) {
	rows, err := m.db.QueryContext(ctx, `
		SELECT owedID, characterID, amount, why, owedAt FROM rolebot_corp_owed
		 WHERE corporationID = ? ORDER BY owedID LIMIT 20000`, corpID)
	if err != nil {
		return nil, 0
	}
	var list []owedRow
	for rows.Next() {
		var r owedRow
		if rows.Scan(&r.ID, &r.CharID, &r.Amount, &r.Why, &r.At) == nil {
			list = append(list, r)
		}
	}
	rows.Close()
	due := groupPayDue(list)
	total := 0.0
	for i := range due {
		due[i].Name = m.charNameOr(ctx, due[i].CharID)
		total += due[i].Total
	}
	return due, total
}

// payrollFinanceBot is the bot that heads the corporation's Finance division and processes its
// payroll, 0 and false when none does: then the chair processes it by hand.
func (m *Mod) payrollFinanceBot(ctx context.Context, corpID int64) (int64, bool) {
	h, ok := m.corpHeads(ctx, corpID)[armFinance]
	if !ok || h.CharID == 0 || !m.botFlown(h.CharID) {
		return 0, false
	}
	return h.CharID, true
}

// owedPayLocks keeps two payroll runs of one corporation (the Finance bot's pass and the chair's
// button) from paying the same wage twice.
var owedPayLocks sync.Map // corpID -> *sync.Mutex

func owedPayLock(corpID int64) *sync.Mutex {
	mu, _ := owedPayLocks.LoadOrStore(corpID, &sync.Mutex{})
	return mu.(*sync.Mutex)
}

// ── the Payroll panel ───────────────────────────────────────────────────────

// writePayrollDue is the wages due, who pays them, and the button that pays them now.
func writePayrollDue(p *mgPage, b *strings.Builder) {
	m := p.m
	if _, human := humanChaired(p.corpID); !human {
		b.WriteString(p.pg.dim3("The corporation pays its members by the weekly merit payroll; these rates are for a human chair's corporation.") + "<br><br>")
		return
	}
	if id, ok := m.payrollFinanceBot(p.ctx, p.corpID); ok {
		b.WriteString(p.pg.dim3(esp.IGBText(m.charNameOr(p.ctx, id))+", head of Finance, processes the payroll every "+
			strconv.Itoa(chairPayrollEverySec/60)+" minutes. You can also process it yourself.") + "<br><br>")
	} else {
		b.WriteString(p.pg.dim3("Nobody heads Finance: wages are written down as due and nothing is paid until you process the payroll.") + "<br><br>")
	}
	due, total := m.wagesDue(p.ctx, p.corpID)
	items := 0
	for _, d := range due {
		items += d.Items
	}
	t := esp.Panel{Title: "Wages due", Align: []string{"", "", "", "right"}, Width: []string{"150", "", "110", "110"},
		Empty: "Nothing is due."}
	if total > 0 {
		t.Note = fmt.Sprintf("%d wage(s) to %d member(s), %s", items, len(due), iskString(total))
	}
	for i, d := range due {
		if i == payDueShown {
			rest, restN := 0.0, 0
			for _, x := range due[i:] {
				rest += x.Total
				restN++
			}
			t.Rows = append(t.Rows, []string{p.pg.dim3(fmt.Sprintf("and %d more", restN)), "", "", igbF3(iskString(rest))})
			break
		}
		t.Rows = append(t.Rows, []string{igbF3(esp.IGBText(d.Name)), p.pg.soft(esp.IGBText(d.kindsText())),
			p.pg.soft("since " + igbWhen(d.Since)), igbF3("<b>" + iskString(d.Total) + "</b>")})
	}
	esp.PanelGrid(b, p.pg.pal, [][]esp.Panel{{t}})
	b.WriteString("<br>")
	if total <= 0 {
		return
	}
	bal, _ := evedb.GetCorpBalance(p.ctx, m.db, p.corpID)
	line := "Corporation wallet: " + iskString(bal) + "."
	if bal < total {
		line += " It does not cover everything: the members owed longest are paid first and the rest stay due."
	}
	b.WriteString(p.pg.dim3(esp.IGBText(line)) + "<br>")
	b.WriteString(p.open("paynow") + mgHidden("o", "budget") + p.submit("Process payroll: pay "+iskString(total)))
	b.WriteString("<br>")
}

// processPayroll is the chair's button: pay what is due now.
func (p *mgPage) processPayroll() string {
	if !p.scope.CEO {
		return p.pg.ordersBanner("Only the CEO processes the payroll from here.", true)
	}
	if _, human := humanChaired(p.corpID); !human {
		return p.pg.ordersBanner("This corporation pays by its weekly merit payroll.", true)
	}
	if !useNonce(p.charID, p.q.Get("n")) {
		return p.pg.ordersBanner("That payroll has already been processed.", true)
	}
	n, paid := p.m.treasuryPayroll(p.ctx, p.corpID, p.charID, p.m.officerHat(p.ctx, p.corpID, p.charID))
	_, left := p.m.wagesDue(p.ctx, p.corpID)
	if n > 0 {
		p.m.humanLog(p.ctx, p.corpID, p.charID, "payroll", p.corpID, paid, "%s processed the payroll: %d member(s) paid %s",
			p.m.charNameOr(p.ctx, p.charID), n, iskString(paid))
	}
	p.q.Del("form")
	switch {
	case n == 0 && left > 0:
		return p.pg.ordersBanner("Nothing was paid: the wallet cannot cover the first cheque. "+iskString(left)+" is still due.", true)
	case n == 0:
		return p.pg.ordersBanner("Nothing was due.", false)
	case left > 0:
		return p.pg.ordersBanner(fmt.Sprintf("Paid %d member(s) %s. The wallet ran short: %s is still due.", n, iskString(paid), iskString(left)), true)
	}
	return p.pg.ordersBanner(fmt.Sprintf("Paid %d member(s) %s. Nothing is due.", n, iskString(paid)), false)
}

// pctField words a fraction as a percentage's number, for a form field. Pure.
func pctField(f float64) string {
	return strconv.FormatFloat(math.Round(f*1000)/10, 'f', -1, 64)
}
