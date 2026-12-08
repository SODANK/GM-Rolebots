package rolebots

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"gurimoon/esp"
)

// The Finance department's orders under a human chair: the corporation's own stock and the stock it
// holds in others. Everything here is Finance's to carry out, never Sales'.
//
// Shares (cmdKindShares) is a held setting, given on the Finance page: whether the treasury sells its
// stock and how dear, whether it buys stock back and at what bid, out of how much a week, and the
// dividend. While it holds, the bot heading Finance runs the share desk in the corporation's name:
// members buy from the treasury and sell back to it (corpshares.go), the treasury keeps its offering
// and its buy-back bid on the SCC Exchange (sccTreasuryRun), IOUs are paid and dividends go out
// (chairShares). With no Shares order in force, or no bot heading Finance, the corporation's stock is
// left to the chair: nothing is sold, bought back or paid for it.
//
// A Stock order (cmdKindStock) buys or sells another corporation's stock on the SCC Exchange: a
// mandate (sccmandate.go) that a Finance pilot carries to the exchange office and places there.

const (
	cmdKindShares = "shares" // the share desk's terms, held
	cmdKindStock  = "stock"  // an order for the Stock Exchange, carried by a Finance pilot

	// chairSharesEverySec is the Finance head's share review, a bot CEO's think's cadence.
	chairSharesEverySec = 2 * 3600
	// shareOfferDayDefault is the share of the issue a treasury offers on the SCC a day.
	shareOfferDayDefault = 0.02

	// The Shares order's bounds.
	sharesPremiumMaxPct = 100.0
	sharesOfferMaxPct   = 10.0
	sharesBidMinPct     = 50.0
	sharesWeeklyMaxPct  = 50.0
	sharesEveryMaxDays  = 90
)

func init() { cmdHoldKinds[cmdKindShares] = true }

// cmdSharesPayload is the Shares order: the terms the treasury trades its own stock on.
type cmdSharesPayload struct {
	Sell       bool    `json:"sell"`       // the treasury sells: to members at the desk, on the SCC once listed
	PremiumPct float64 `json:"premiumPct"` // the most the ask goes over fair value while the stock is in demand
	KeepPct    float64 `json:"keepPct"`    // of the issue the treasury never sells
	OfferPct   float64 `json:"offerPct"`   // of the issue offered on the SCC a day
	Buy        bool    `json:"buy"`        // the treasury buys stock back
	BidPct     float64 `json:"bidPct"`     // its bid, as a share of book value
	WeeklyPct  float64 `json:"weeklyPct"`  // of free capital it spends buying back a week
	PayoutPct  float64 `json:"payoutPct"`  // of earnings paid as a dividend; 0 leaves dividends to the chair
	EveryDays  int     `json:"everyDays"`  // between two dividends
	HoldDays   int     `json:"holdDays"`
}

// cmdStockPayload is a Stock order: buy or sell another corporation's stock at the exchange office.
type cmdStockPayload struct {
	TargetCorpID int64   `json:"targetCorpID"`
	Ticker       string  `json:"ticker"`
	IsBuy        bool    `json:"isBuy"`
	Qty          int64   `json:"qty"`
	Price        float64 `json:"price"` // 0 is at the market
	Days         int     `json:"days"`
}

func (c corpCommand) shares() (cmdSharesPayload, bool) {
	var p cmdSharesPayload
	return p, c.Kind == cmdKindShares && json.Unmarshal([]byte(c.Payload), &p) == nil
}

func (c corpCommand) stock() (cmdStockPayload, bool) {
	var p cmdStockPayload
	return p, c.Kind == cmdKindStock && json.Unmarshal([]byte(c.Payload), &p) == nil
}

// defaultSharesPayload is the Shares form's starting point: what a neutral bot CEO would do. Pure.
func defaultSharesPayload(ch Charter) cmdSharesPayload {
	return cmdSharesPayload{Sell: true, PremiumPct: ch.PremiumMax * 100, KeepPct: ch.ControlFloor * 100,
		OfferPct: shareOfferDayDefault * 100, Buy: true, BidPct: (1 - ch.Haircut) * 100,
		WeeklyPct: ch.BuybackWeekly * 100, EveryDays: int(ch.DividendEverySec / 86400), HoldDays: 30}
}

// shareDeskTerms is who runs a corporation's share desk and on what terms.
type shareDeskTerms struct {
	c        *corpCEO
	ch       Charter
	sell     bool    // the treasury sells its stock
	buy      bool    // the treasury buys stock back
	offerDay float64 // of the issue offered on the SCC a day
}

// terms lays the Shares order over a charter. Pure.
func (p cmdSharesPayload) terms(ch Charter) shareDeskTerms {
	ch.PremiumMax = clampRange(p.PremiumPct/100, 0, sharesPremiumMaxPct/100)
	ch.ControlFloor = clampRange(p.KeepPct/100, 0, 1)
	ch.Haircut = clampRange(1-p.BidPct/100, 0, 1-sharesBidMinPct/100)
	ch.BuybackWeekly = 0
	if p.Buy {
		ch.BuybackWeekly = clampRange(p.WeeklyPct/100, 0, sharesWeeklyMaxPct/100)
	}
	ch.PayoutRatio = clampRange(p.PayoutPct/100, 0, 1)
	if p.EveryDays > 0 {
		ch.DividendEverySec = int64(p.EveryDays) * 86400
	}
	return shareDeskTerms{ch: ch, sell: p.Sell, buy: p.Buy, offerDay: clampRange(p.OfferPct/100, 0, sharesOfferMaxPct/100)}
}

// shareDeskRun reports whether anybody could run a corporation's share desk: a bot CEO, or a human
// chair whose Shares order shareDesk reads. A map read.
func shareDeskRun(corpID int64) bool {
	if _, ok := managedCEO(corpID); ok {
		return true
	}
	_, ok := humanChaired(corpID)
	return ok
}

// shareDesk is who runs a corporation's share desk and on what terms: its bot CEO, or under a human
// chair the bot heading Finance with the Shares order in force. open is false when the desk is shut:
// a paused bot CEO or one with its share power off (t.c is still that CEO, to write to whoever asked),
// or a human chair with no Shares order or no bot heading Finance (t.c is nil).
func (m *Mod) shareDesk(ctx context.Context, corpID int64) (t shareDeskTerms, open bool) {
	if c, err := getCEO(ctx, m.db, corpID); err == nil && c != nil {
		t = shareDeskTerms{c: c, ch: ceoCharterOf(ctx, m, c), sell: true, buy: true, offerDay: shareOfferDayDefault}
		return t, !c.Paused && !c.PowersOff[powerShares]
	}
	p, ok := m.chairSharesOrder(ctx, corpID)
	if !ok {
		return shareDeskTerms{}, false
	}
	h := m.corpHeads(ctx, corpID)[armFinance]
	if h.CharID == 0 || !m.botFlown(h.CharID) {
		return shareDeskTerms{}, false
	}
	t = p.terms(m.humanChairCharter(ctx, corpID))
	t.c = humanChairCEO(corpID, h.CharID)
	return t, true
}

// chairSharesOrder is a human chair's Shares order in force.
func (m *Mod) chairSharesOrder(ctx context.Context, corpID int64) (cmdSharesPayload, bool) {
	if _, ok := humanChaired(corpID); !ok {
		return cmdSharesPayload{}, false
	}
	c := m.humanHold(ctx, corpID, cmdKindShares)
	if c == nil {
		return cmdSharesPayload{}, false
	}
	return c.shares()
}

// sccMandateCarrier is whether the pilot may carry its corporation's orders to the Stock
// Exchange: one in its Finance department (the Treasurer, the head of Finance, or a member the
// chair placed there). A map read.
func sccMandateCarrier(charID, corpID int64) bool {
	s, ok := armOf(charID, corpID)
	return ok && s.Arm == armFinance
}

// shareIsCEO is whether a holder is the corporation's CEO, whom the per-holder cap does not bind. A
// human chair's c.CharID is the bot acting for it, never the CEO.
func (m *Mod) shareIsCEO(ctx context.Context, c *corpCEO, id int64) bool {
	if c.Origin == ceoOriginHuman {
		return id == m.corpCEOID(ctx, c.CorpID)
	}
	return id == c.CharID
}

// chairShares is the Finance head's share desk under a human chair: the day's book value and the
// week's premium, IOUs to holders who sold back, the dividend when the order sets one, and the
// treasury's orders on the SCC Exchange. Nothing without a Shares order in force.
func (m *Mod) chairShares(ctx context.Context, c *corpCEO) error {
	if !sharesEnabled() {
		return nil
	}
	p, ok := m.chairSharesOrder(ctx, c.CorpID)
	if !ok || !deskDue(c.CorpID, "chair.shares", chairSharesEverySec) {
		return nil
	}
	t := p.terms(m.humanChairCharter(ctx, c.CorpID))
	t.c = c
	if _, _, _, err := m.shareReview(ctx, c, t.ch, true); err != nil {
		return err
	}
	m.payRedemptions(ctx, c, t.ch)
	if t.ch.PayoutRatio > 0 {
		if _, err := m.payDividend(ctx, c, t.ch, false); err != nil {
			m.logBot(c.CharID, logError, "ceo", "dividend: %v", err)
		}
	}
	m.sccChairTreasury(ctx, t)
	return nil
}

// ── the order desk ──────────────────────────────────────────────────────────

// sharesWords says a Shares order in a line. Pure.
func sharesWords(p cmdSharesPayload) string {
	var parts []string
	if p.Sell {
		parts = append(parts, fmt.Sprintf("sells up to %.0f%% over fair value, keeps %.0f%% of the issue, offers %.1f%% a day on the exchange",
			p.PremiumPct, p.KeepPct, p.OfferPct))
	} else {
		parts = append(parts, "sells no stock")
	}
	if p.Buy {
		parts = append(parts, fmt.Sprintf("buys back at %.0f%% of book with %.0f%% of free capital a week", p.BidPct, p.WeeklyPct))
	} else {
		parts = append(parts, "buys nothing back")
	}
	if p.PayoutPct > 0 {
		parts = append(parts, fmt.Sprintf("pays %.0f%% of earnings every %d day(s)", p.PayoutPct, p.EveryDays))
	} else {
		parts = append(parts, "dividends by hand")
	}
	return strings.Join(parts, "; ") + fmt.Sprintf(", held %d day(s)", p.HoldDays)
}

// stockWords says a Stock order in a line. Pure.
func stockWords(p cmdStockPayload) string {
	side := "sell"
	if p.IsBuy {
		side = "buy"
	}
	px := "at the market"
	if p.Price > 0 {
		px = "at " + iskString(p.Price)
	}
	return fmt.Sprintf("%s %d [%s] %s, for %d day(s)", side, p.Qty, p.Ticker, px, p.Days)
}

// financeTitle and financeSummary word the Finance orders (orgTitle and orgSummary ask them first).
func (c corpCommand) financeTitle() (string, bool) {
	switch c.Kind {
	case cmdKindShares:
		return "Shares", true
	case cmdKindStock:
		return "Stock order", true
	}
	return "", false
}

func (c corpCommand) financeSummary() (string, bool) {
	switch c.Kind {
	case cmdKindShares:
		if p, ok := c.shares(); ok {
			return sharesWords(p), true
		}
	case cmdKindStock:
		if p, ok := c.stock(); ok {
			return stockWords(p), true
		}
	}
	return "", false
}

// takeStockCommand posts a Stock order's mandate for a Finance pilot to carry.
func (m *Mod) takeStockCommand(ctx context.Context, c corpCommand) {
	p, ok := c.stock()
	if !ok || p.TargetCorpID == 0 || p.Qty <= 0 {
		m.refuseCommand(ctx, c, "the order could not be read")
		return
	}
	id, why := m.sccChairMandate(ctx, c.CorpID, p)
	if id == 0 {
		m.refuseCommand(ctx, c, why)
		return
	}
	_ = m.claimCommand(ctx, c.CommandID, c.PosterID, sccCommitKindStock, id, "waiting for a Finance pilot to carry it")
	_ = m.setCommandStatus(ctx, c.CommandID, cmdLive, "waiting for a Finance pilot to carry it")
	m.humanLog(ctx, c.CorpID, c.PosterID, "stock", p.TargetCorpID, float64(p.Qty)*p.Price, "%s ordered the Stock Exchange: %s",
		m.charNameOr(ctx, c.PosterID), stockWords(p))
}

// sccCommitKindStock is a Stock order's refKind: its refID is the mandate.
const sccCommitKindStock = "sccmandate"

// followStockCommand moves a Stock order along with its mandate.
func (m *Mod) followStockCommand(ctx context.Context, c corpCommand) {
	status, note, carrier, ok := m.sccMandateState(ctx, c.RefID)
	if !ok {
		_ = m.setCommandStatus(ctx, c.CommandID, cmdRefused, "the order left the exchange desk")
		return
	}
	set := func(result string) {
		if c.Status != cmdLive || c.Result != result {
			_ = m.setCommandStatus(ctx, c.CommandID, cmdLive, result)
		}
	}
	switch status {
	case "open":
		set("waiting for a Finance pilot to carry it")
	case "taken":
		set(m.charNameOr(ctx, carrier) + " is carrying it to the exchange")
	case "done":
		_ = m.setCommandStatus(ctx, c.CommandID, cmdDone, "placed at the exchange: "+note)
		m.mailCommandOutcome(ctx, c, "Done: "+c.Title(m, ctx), esp.IGBText(stockWords(mustStock(c))+" — placed: "+note)+".")
	default:
		_ = m.setCommandStatus(ctx, c.CommandID, cmdRefused, note)
		m.mailCommandOutcome(ctx, c, "Not done: "+c.Title(m, ctx), esp.IGBText(note)+".")
	}
}

func mustStock(c corpCommand) cmdStockPayload {
	p, _ := c.stock()
	return p
}

// ── the forms ───────────────────────────────────────────────────────────────

// financeForms is the Finance page's own orders.
func financeForms() []mgForm {
	out := []mgForm{
		{Form: "shares", Icon: uiTile("07_12"), Title: "Shares", Short: "selling, buyback, dividends", Arms: []corpArm{armFinance}, CEOOnly: true,
			Note: "How the corporation trades its own stock, held for the days you say. The bot heading Finance runs it: members buy " +
				"from the treasury and sell back to it, the treasury keeps its offering and its buy-back bid on the SCC Exchange once " +
				"listed, and the dividend is paid. With no bot heading Finance nothing is done.",
			Write: writeSharesForm, Parse: parseSharesForm},
	}
	if sccBuilt {
		out = append(out, mgForm{Form: "stock", Icon: uiTile("18_01"), Title: "Stock order", Short: "buy or sell on the exchange",
			Arms: []corpArm{armFinance},
			Note: "Another corporation's stock, bought or sold in the corporation's name. A pilot of the Finance department carries " +
				"the order to the corporation's exchange office and places it there; Sales never does.",
			Write: writeStockForm, Parse: parseStockForm})
	}
	return out
}

func yesNoSelect(name, cur, yes, no string) string {
	return `<select name="` + name + `">` + selOpt("1", yes, cur == "1") + selOpt("0", no, cur != "1") + `</select>`
}

func numField(f float64) string { return strconv.FormatFloat(f, 'f', -1, 64) }

func writeSharesForm(p *mgPage, b *strings.Builder, _ corpArm) {
	d := defaultSharesPayload(p.m.humanChairCharter(p.ctx, p.corpID))
	if c := p.m.humanHold(p.ctx, p.corpID, cmdKindShares); c != nil {
		if cur, ok := c.shares(); ok {
			d = cur
		}
	}
	if h := p.m.corpHeads(p.ctx, p.corpID)[armFinance]; h.CharID == 0 || !p.m.botFlown(h.CharID) {
		b.WriteString(p.pg.dim3("No bot heads Finance: appoint one, or this order waits.") + "<br>")
	}
	b.WriteString(p.heldLine(cmdKindShares) + p.open("shares"))
	b.WriteString(payrollSubhead(p, "Selling", "the treasury's stock"))
	b.WriteString(`<font size=3>Sell: </font>` + yesNoSelect("sell", p.cur("shares", "sell", boolField(d.Sell)), "on", "off") + "<br>")
	b.WriteString(mgText("Premium up to", "premium", p.cur("shares", "premium", numField(d.PremiumPct)), 4,
		"% over fair value while the stock is in demand") + "<br>")
	b.WriteString(mgText("Keep", "keep", p.cur("shares", "keep", numField(d.KeepPct)), 4, "% of the issue in the treasury, never sold") + "<br>")
	b.WriteString(mgText("Offer", "offer", p.cur("shares", "offer", numField(d.OfferPct)), 4,
		"% of the issue a day on the SCC Exchange, once listed, never under 1.05 x book") + "<br><br>")
	b.WriteString(payrollSubhead(p, "Buying back", "stock members sell to the treasury"))
	b.WriteString(`<font size=3>Buy back: </font>` + yesNoSelect("buy", p.cur("shares", "buy", boolField(d.Buy)), "on", "off") + "<br>")
	b.WriteString(mgText("Bid", "bid", p.cur("shares", "bid", numField(d.BidPct)), 4, "% of book value a share") + "<br>")
	b.WriteString(mgText("Spend up to", "weekly", p.cur("shares", "weekly", numField(d.WeeklyPct)), 4, "% of free capital a week") + "<br><br>")
	b.WriteString(payrollSubhead(p, "Dividend", "what the owners are paid"))
	b.WriteString(mgText("Pay", "payout", p.cur("shares", "payout", numField(d.PayoutPct)), 4,
		"% of earnings (0: you pay dividends yourself)") + "<br>")
	b.WriteString(mgText("every", "every", p.cur("shares", "every", strconv.Itoa(d.EveryDays)), 3, "day(s)") + "<br>")
	b.WriteString(holdField(p.cur("shares", "days", ""), "30") + p.renewField("shares") + `<br>` + p.submit("Set shares"))
}

func parseSharesForm(p *mgPage, _ corpArm, hidden map[string]string) ([]corpCommand, string, string) {
	bad := ""
	num := func(field string, def, least, most float64) float64 {
		v := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(p.q.Get(field)), "%"))
		if v == "" {
			return def
		}
		f, err := strconv.ParseFloat(v, 64)
		if err != nil || !(f >= least && f <= most) {
			bad = fmt.Sprintf("Premium is up to %.0f%%, keep up to 100%%, offer up to %.0f%% a day, bid %.0f%% to 100%% of book, "+
				"buyback up to %.0f%% of free capital a week, dividend up to 100%% every 1 to %d day(s).",
				sharesPremiumMaxPct, sharesOfferMaxPct, sharesBidMinPct, sharesWeeklyMaxPct, sharesEveryMaxDays)
			return 0
		}
		hidden[field] = v
		return f
	}
	d := defaultSharesPayload(p.m.humanChairCharter(p.ctx, p.corpID))
	pay := cmdSharesPayload{
		Sell:       p.q.Get("sell") == "1",
		PremiumPct: num("premium", d.PremiumPct, 0, sharesPremiumMaxPct),
		KeepPct:    num("keep", d.KeepPct, 0, 100),
		OfferPct:   num("offer", d.OfferPct, 0, sharesOfferMaxPct),
		Buy:        p.q.Get("buy") == "1",
		BidPct:     num("bid", d.BidPct, sharesBidMinPct, 100),
		WeeklyPct:  num("weekly", d.WeeklyPct, 0, sharesWeeklyMaxPct),
		PayoutPct:  num("payout", 0, 0, 100),
		EveryDays:  int(num("every", float64(max(1, d.EveryDays)), 1, sharesEveryMaxDays)),
	}
	if bad != "" {
		return nil, "", bad
	}
	days, bad := p.parseHold(hidden, 30)
	if bad != "" {
		return nil, "", bad
	}
	pay.HoldDays = days
	hidden["sell"], hidden["buy"] = p.q.Get("sell"), p.q.Get("buy")
	return []corpCommand{{Kind: cmdKindShares, Payload: encodeCommandPayload(pay)}},
		p.settingPreview("Shares: <b>"+esp.IGBText(sharesWords(pay))+"</b>.",
			"The bot heading Finance runs the share desk on these terms for the hold."), ""
}
