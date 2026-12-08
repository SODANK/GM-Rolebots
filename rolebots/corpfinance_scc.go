//go:build scc

package rolebots

// The Finance page's Stock order (corpfinance.go), on the exchange: the form, the mandate it becomes
// and what became of it. A mandate is carried by a Finance pilot (sccMandateDue), never by Sales.

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"

	evedb "gurimoon/db"
	"gurimoon/esp"
)

const (
	stockOrderDaysDefault = 3
	stockOrderDaysMax     = 30
	// stockMarketBuyPad is what a buy at the market promises over the last price, for the commitment.
	stockMarketBuyPad = 1.1
)

// stockChoice is a listing the Stock order may name.
type stockChoice struct {
	CorpID int64
	Ticker string
	Name   string
	Price  float64
	Held   int64
}

// stockChoices is the board as the corporation sees it: every listing but its own, by ticker, with
// what it holds of each.
func (m *Mod) stockChoices(ctx context.Context, corpID int64) []stockChoice {
	held := map[int64]int64{}
	if hs, err := evedb.SCCHoldings(ctx, m.db, corpID); err == nil {
		for _, h := range hs {
			held[h.CorpID] = h.Free
		}
	}
	var out []stockChoice
	for _, r := range m.sccBoard(ctx) {
		if r.CorpID == corpID {
			continue // its own stock is the Shares order's
		}
		out = append(out, stockChoice{CorpID: r.CorpID, Ticker: r.Ticker, Name: r.Name, Price: r.Price, Held: held[r.CorpID]})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Ticker < out[j].Ticker })
	return out
}

// stockCarrier is whose fee the exchange office charges a Finance pilot: the head of Finance, else the
// CEO's standing stands in.
func (m *Mod) stockCarrier(ctx context.Context, corpID int64) int64 {
	if h := m.corpHeads(ctx, corpID)[armFinance]; h.CharID != 0 {
		return h.CharID
	}
	return m.corpCEOID(ctx, corpID)
}

func writeStockForm(p *mgPage, b *strings.Builder, _ corpArm) {
	office := p.m.corpExchangeOffice(p.ctx, p.corpID)
	if office == 0 {
		b.WriteString(p.pg.dim3("The corporation has no office at a station with a Stock Exchange: rent one to trade there.") + "<br>")
		return
	}
	b.WriteString(p.pg.dim3("Exchange office: "+esp.IGBText(p.m.stationLabel(p.ctx, office))) + "<br>")
	if armCount(p.corpID, armFinance) == 0 {
		b.WriteString(p.pg.dim3("Nobody is in Finance: the order waits for a pilot there.") + "<br>")
	}
	choices := p.m.stockChoices(p.ctx, p.corpID)
	if len(choices) == 0 {
		b.WriteString(p.pg.dim3("Nothing else is listed on the exchange.") + "<br>")
		return
	}
	b.WriteString(p.open("stock"))
	cur := p.cur("stock", "target", "")
	b.WriteString(`<font size=3>Stock: </font><select name="target">`)
	for _, c := range choices {
		label := fmt.Sprintf("[%s] %s at %s", c.Ticker, c.Name, iskString(c.Price))
		if c.Held > 0 {
			label += fmt.Sprintf(", %d held", c.Held)
		}
		v := strconv.FormatInt(c.CorpID, 10)
		b.WriteString(selOpt(v, esp.IGBText(label), cur == v))
	}
	b.WriteString(`</select><br>`)
	side := p.cur("stock", "side", "buy")
	b.WriteString(`<font size=3>Side: </font><select name="side">` + selOpt("buy", "buy", side == "buy") +
		selOpt("sell", "sell", side == "sell") + `</select><br>`)
	b.WriteString(mgText("Shares:", "qty", p.cur("stock", "qty", ""), 8, "") + "<br>")
	b.WriteString(mgText("Price:", "price", p.cur("stock", "price", ""), 10, "ISK a share (blank: at the market)") + "<br>")
	b.WriteString(mgText("Stands for", "sdays", p.cur("stock", "sdays", strconv.Itoa(stockOrderDaysDefault)), 3, "day(s) on the book") + "<br>")
	b.WriteString(p.submit("Send to the exchange"))
}

func parseStockForm(p *mgPage, _ corpArm, hidden map[string]string) ([]corpCommand, string, string) {
	if p.m.corpExchangeOffice(p.ctx, p.corpID) == 0 {
		return no("The corporation has no office at a station with a Stock Exchange.")
	}
	target, err := strconv.ParseInt(p.q.Get("target"), 10, 64)
	if err != nil || target <= 0 {
		return no("Pick a stock.")
	}
	var pick *stockChoice
	choices := p.m.stockChoices(p.ctx, p.corpID)
	for i := range choices {
		if choices[i].CorpID == target {
			pick = &choices[i]
		}
	}
	if pick == nil {
		return no("That stock is not listed, or it is the corporation's own: set those on the Shares order.")
	}
	isBuy := p.q.Get("side") != "sell"
	qty, ok := p.count("qty", 1_000_000_000)
	if !ok {
		return no("Give a whole number of shares.")
	}
	var price float64
	if strings.TrimSpace(p.q.Get("price")) != "" {
		if price, ok = p.num("price"); !ok || price < 1 {
			return no("A price is at least 1 ISK a share, or blank for the market.")
		}
	}
	days := int64(stockOrderDaysDefault)
	if strings.TrimSpace(p.q.Get("sdays")) != "" {
		if days, ok = p.count("sdays", stockOrderDaysMax); !ok {
			return no(fmt.Sprintf("An order stands 1 to %d day(s).", stockOrderDaysMax))
		}
	}
	if isBuy {
		est := price
		if est <= 0 {
			est = pick.Price * stockMarketBuyPad
		}
		if why := p.m.afford(p.ctx, p.corpID, float64(qty)*est); why != "" {
			return no(why)
		}
	} else if qty > pick.Held {
		return no(fmt.Sprintf("The corporation holds %d [%s].", pick.Held, pick.Ticker))
	}
	p.keep(hidden, "target", "side", "qty", "price", "sdays")
	pay := cmdStockPayload{TargetCorpID: target, Ticker: pick.Ticker, IsBuy: isBuy, Qty: qty, Price: price, Days: int(days)}
	return one(corpCommand{Kind: cmdKindStock, Payload: encodeCommandPayload(pay)},
		igbF3("At the exchange office: <b>"+esp.IGBText(stockWords(pay))+"</b>.")+"<br>"+
			p.pg.dim3("A Finance pilot carries it there and places it. Withdraw the order before then to call it off."))
}

// sccChairMandate posts a Stock order's mandate. Answers its ID, or 0 and why not.
func (m *Mod) sccChairMandate(ctx context.Context, corpID int64, p cmdStockPayload) (int64, string) {
	if !m.sccBotsOn(ctx) {
		return 0, "the exchange is closed to the corporations' pilots"
	}
	office := m.corpExchangeOffice(ctx, corpID)
	if office == 0 {
		return 0, "the corporation has no office at a station with a Stock Exchange"
	}
	if p.TargetCorpID == corpID {
		return 0, "the corporation's own stock is the Shares order's"
	}
	row, listed := m.sccListed(ctx, p.TargetCorpID)
	if !listed {
		return 0, "[" + p.Ticker + "] is no longer listed"
	}
	if !p.IsBuy {
		if held := evedb.ShareHolding(ctx, m.db, corpID, p.TargetCorpID); held < p.Qty {
			return 0, fmt.Sprintf("the corporation holds only %d [%s]", held, p.Ticker)
		}
	}
	rules := m.sccRules(ctx)
	rate := evedb.SCCDeskOperator(ctx, m.db, m.stockCarrier(ctx, corpID), office, rules.BrokerFee).Rate
	id, err := m.sccPostMandate(ctx, sccMandate{CorpID: corpID, StationID: office, TargetCorpID: p.TargetCorpID,
		IsBuy: p.IsBuy, Qty: p.Qty, Price: p.Price, ExpiryDays: p.Days}, rate)
	if err != nil {
		return 0, "the order could not be written"
	}
	if p.IsBuy && p.Price <= 0 {
		// At the market: promise the last price and a margin, so the other desks do not spend it first.
		_ = m.openCommit(ctx, corpID, sccCommitKind, id, float64(p.Qty)*row.Price*stockMarketBuyPad*(1+rate))
	}
	return id, ""
}

// sccMandateState is what became of a mandate.
func (m *Mod) sccMandateState(ctx context.Context, id int64) (status, note string, charID int64, ok bool) {
	err := m.db.QueryRowContext(ctx, `SELECT status, note, charID FROM rolebot_scc_mandate WHERE mandateID = ?`, id).
		Scan(&status, &note, &charID)
	if err != nil {
		return "", "", 0, false
	}
	return status, note, charID, true
}

// sccWithdrawMandate calls off a mandate not placed yet. Answers why not, "" when done or already moot.
func (m *Mod) sccWithdrawMandate(ctx context.Context, id int64) string {
	status, _, _, ok := m.sccMandateState(ctx, id)
	if !ok || (status != "open" && status != "taken") {
		return ""
	}
	m.sccCloseMandate(ctx, id, "void", "withdrawn by the chair")
	return ""
}
