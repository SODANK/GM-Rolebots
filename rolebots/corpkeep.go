package rolebots

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	evedb "gurimoon/db"
	"gurimoon/esp"
)

// Orders that look after themselves, so a human chair sets a policy once instead of giving it again
// every few days (rolebot_corp_commands, corpcommanddesk.go):
//
//   - renew: a held setting (the directive, identity, budget, ore drop-off, ore desk) holds again for
//     as long as it was first held each time its hold runs out, until the chair withdraws it. A hold
//     that is not renewed is warned of a day ahead, and its poster is told when it lapses.
//   - repeatSec: a fleet, standing order, survey, haul, trade run or buy order is given again once it
//     has closed and that long has passed since it was given. A fleet order that ran out of tries
//     counts as closed: nobody free to command it today says nothing about tomorrow.
//   - stockTarget: a requisition keeps that many on hand: once it has closed, the hangar is looked at
//     every hour and a new requisition is given for whatever is short of the target.
//
// The three ride in the order's payload beside the kind's own fields (cmdPersist), so a follow-on
// carries them on. What the desk did about an order is noted in rolebot_corp_command_notice: the
// day-ahead warning once, and that a follow-on was given (or the chair stopped them) once. Every
// follow-on is a fresh order from the same poster, taken through the same rank check (chairAllowed):
// a poster who has lost the rank ends the chain.

const (
	holdWarnSec       = 24 * 3600
	noticeWarned      = "warned"
	noticeFollowed    = "followed"
	stockCheckEvery   = 3600
	followOnLookback  = 30 * 86400
	followOnMinSpan   = 3600
	followOnMaxSpan   = 30 * 86400
	repeatDailySec    = 86400
	repeatWeeklySec   = 7 * 86400
	persistKeyRenew   = "renew"
	persistKeyRepeat  = "repeatSec"
	persistKeyStock   = "stockTarget"
	persistKeyHoldDay = "holdDays"
)

// cmdPersist is what any order's payload may carry beside its kind's own fields. HoldDays is the
// held kinds' own field, read here to renew them by.
type cmdPersist struct {
	Renew       bool  `json:"renew,omitempty"`
	RepeatSec   int64 `json:"repeatSec,omitempty"`
	StockTarget int64 `json:"stockTarget,omitempty"`
	HoldDays    int   `json:"holdDays,omitempty"`
}

// any reports whether the order looks after itself at all. Pure.
func (k cmdPersist) any() bool { return k.Renew || k.RepeatSec > 0 || k.StockTarget > 0 }

func (c corpCommand) persist() cmdPersist {
	var k cmdPersist
	_ = json.Unmarshal([]byte(c.Payload), &k)
	return k
}

// retiredKinds are orders the page no longer gives: the corp-wide Fleet ore and Ore desk settings
// (a fleet order names its own drop-off; the Directive holds the ore share) and the standing order.
// One already in force runs out as given, renewed, repeated and given again no more.
var retiredKinds = map[string]bool{cmdKindOreDrop: true, cmdKindOreDesk: true, cmdKindStanding: true}

// renewable, repeatKinds and stockable are the kinds each instruction applies to.
func renewable(kind string) bool {
	return !retiredKinds[kind] && (kind == cmdKindDirective || cmdHoldKinds[kind])
}

var repeatKinds = map[string]bool{
	cmdKindFleet: true, cmdKindSurvey: true, cmdKindHaul: true, cmdKindTrade: true, cmdKindBid: true,
}

func stockable(kind string) bool { return kind == cmdKindReq }

// withPersist sets the instructions on a payload, leaving the kind's own fields as they are. Numbers
// are kept as written, so an item ID is never rounded through a float. Pure.
func withPersist(payload string, k cmdPersist) string {
	fields := map[string]json.RawMessage{}
	if strings.TrimSpace(payload) != "" {
		if err := json.Unmarshal([]byte(payload), &fields); err != nil || fields == nil {
			fields = map[string]json.RawMessage{}
		}
	}
	delete(fields, persistKeyRenew)
	delete(fields, persistKeyRepeat)
	delete(fields, persistKeyStock)
	if k.Renew {
		fields[persistKeyRenew] = json.RawMessage("true")
	}
	if k.RepeatSec > 0 {
		fields[persistKeyRepeat] = json.RawMessage(strconv.FormatInt(k.RepeatSec, 10))
	}
	if k.StockTarget > 0 {
		fields[persistKeyStock] = json.RawMessage(strconv.FormatInt(k.StockTarget, 10))
	}
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if enc.Encode(fields) != nil {
		return payload
	}
	return strings.TrimSpace(b.String())
}

// carryPersist is a payload rewritten by the desk with the instructions the old one held. Pure.
func carryPersist(newPayload, oldPayload string) string {
	var k cmdPersist
	_ = json.Unmarshal([]byte(oldPayload), &k)
	if !k.any() {
		return newPayload
	}
	return withPersist(newPayload, k)
}

// persistWords says what an order does by itself, "" for nothing. Pure.
func persistWords(k cmdPersist) string {
	var out []string
	if k.Renew {
		out = append(out, "renews itself until withdrawn")
	}
	switch k.RepeatSec {
	case 0:
	case repeatDailySec:
		out = append(out, "given again daily")
	case repeatWeeklySec:
		out = append(out, "given again weekly")
	default:
		out = append(out, "given again every "+fmtDuration(k.RepeatSec))
	}
	if k.StockTarget > 0 {
		out = append(out, "keeps "+fmtUnits(k.StockTarget)+" on hand")
	}
	return strings.Join(out, ", ")
}

// holdEnd is when a live held setting's hold runs out, 0 for an order that holds nothing.
func holdEnd(c corpCommand) int64 {
	switch {
	case c.Kind == cmdKindDirective:
		if p, ok := c.directive(); ok && c.ClaimedAt > 0 {
			return c.ClaimedAt + int64(p.HoldDays)*86400
		}
	case cmdHoldKinds[c.Kind]:
		return c.ExpiresAt
	}
	return 0
}

// ── the notices ─────────────────────────────────────────────────────────────

// noticeOnce notes something done about an order; false when it was noted before.
func (m *Mod) noticeOnce(ctx context.Context, id int64, kind string) bool {
	res, err := m.db.ExecContext(ctx, `
		INSERT IGNORE INTO rolebot_corp_command_notice (commandID, kind, at) VALUES (?, ?, ?)`, id, kind, clock.Unix())
	if err != nil {
		return false
	}
	n, err := res.RowsAffected()
	return err == nil && n > 0
}

func (m *Mod) clearNotice(ctx context.Context, id int64, kind string) {
	_, _ = m.db.ExecContext(ctx, `DELETE FROM rolebot_corp_command_notice WHERE commandID = ? AND kind = ?`, id, kind)
}

// ── the desk: held settings ─────────────────────────────────────────────────

// followHold is a live held setting's turn before its own follow: renewed when the chair asked for
// that, warned of a day ahead when not. Reports whether it was renewed, the hold going on.
func (m *Mod) followHold(ctx context.Context, c corpCommand) bool {
	end := holdEnd(c)
	if end == 0 || c.Status != cmdLive {
		return false
	}
	now := clock.Unix()
	k := c.persist()
	if now >= end {
		if !k.Renew {
			return false
		}
		why := m.renewHold(ctx, c, c.PosterID)
		if why == "" {
			return true
		}
		m.logBot(0, logInfo, "order", "order #%d of corporation %d not renewed: %s", c.CommandID, c.CorpID, why)
		return false
	}
	if !k.Renew && end-now <= holdWarnSec && m.noticeOnce(ctx, c.CommandID, noticeWarned) {
		m.mailCommandOutcome(ctx, c, "Setting ends soon: "+c.Title(m, ctx),
			esp.IGBText(c.Title(m, ctx)+" — "+c.Summary(m, ctx))+" runs out in "+fmtDuration(end-now)+
				". After that the corporation goes back to its own leaning.<br><br>"+
				igbLink(holdActionPath("renew", c), "Hold it again")+" for as long again, or set it to renew itself next time you give it.")
	}
	return false
}

// holdActionPath is the Management address that opens an action on one order.
func holdActionPath(form string, c corpCommand) string {
	return managePath + "?form=" + form + "&id=" + strconv.FormatInt(c.CommandID, 10) + "&div=" + mgDivOf(c)
}

// mgDivOf is the Management page an order is on. Pure.
func mgDivOf(c corpCommand) string {
	if c.Arm != "" {
		return c.Arm
	}
	if c.Kind == cmdKindDirective || cmdHoldKinds[c.Kind] {
		return mgCorp
	}
	return mgDesk
}

// mailHoldLapsed tells the poster a held setting ran out.
func (m *Mod) mailHoldLapsed(ctx context.Context, c corpCommand) {
	m.mailCommandOutcome(ctx, c, "Setting lapsed: "+c.Title(m, ctx),
		esp.IGBText(c.Title(m, ctx)+" — "+c.Summary(m, ctx))+" ran out, and the corporation is back to its own leaning.<br><br>"+
			igbLink(holdActionPath("again", c), "Give it again"))
}

// renewHold holds a live setting again for as long as it was first held. by is who renewed it: the
// poster, by their standing instruction, or the chair by hand. Answers why not, "" when done.
func (m *Mod) renewHold(ctx context.Context, c corpCommand, by int64) string {
	if why, err := m.chairAllowed(ctx, c); err != nil {
		return "the desk could not check the poster's rank"
	} else if why != "" {
		return why
	}
	if retiredKinds[c.Kind] {
		return "that setting is no longer given"
	}
	k := c.persist()
	days := k.HoldDays
	if days <= 0 {
		days = 1
	}
	now := clock.Unix()
	until := now + int64(days)*86400
	switch {
	case c.Kind == cmdKindDirective:
		if _, err := m.db.ExecContext(ctx,
			`UPDATE rolebot_corp_directive SET holdUntil = ? WHERE corporationID = ? AND setBy = 'human'`, until, c.CorpID); err != nil {
			return "the directive could not be written"
		}
		if _, err := m.db.ExecContext(ctx,
			`UPDATE rolebot_corp_commands SET claimedAt = ?, result = ? WHERE commandID = ?`,
			now, clampText("renewed, in force until "+esp_YC(until), 255), c.CommandID); err != nil {
			return "the order could not be written"
		}
		forgetCorpDirective(c.CorpID)
	case cmdHoldKinds[c.Kind]:
		if _, err := m.db.ExecContext(ctx,
			`UPDATE rolebot_corp_commands SET expiresAt = ?, result = ? WHERE commandID = ?`,
			until, clampText("renewed, in force until "+esp_YC(until), 255), c.CommandID); err != nil {
			return "the order could not be written"
		}
	default:
		return "that order holds nothing"
	}
	m.clearNotice(ctx, c.CommandID, noticeWarned)
	how := "by standing instruction"
	if by != c.PosterID || !k.Renew {
		how = "by " + m.charNameOr(ctx, by)
	}
	m.humanLog(ctx, c.CorpID, by, "renew", c.CommandID, 0, "%s held again %d day(s), %s", c.Title(m, ctx), days, how)
	return ""
}

// ── the desk: follow-ons ────────────────────────────────────────────────────

// commandFollowOnPass gives again the closed orders that repeat or keep a stock. Run after the open
// orders' pass.
func (m *Mod) commandFollowOnPass(ctx context.Context) {
	now := clock.Unix()
	rows, err := m.db.QueryContext(ctx, `
		SELECT `+cmdCols+` FROM rolebot_corp_commands c
		 WHERE (c.status IN ('done','expired') OR (c.status = 'refused' AND c.kind = 'fleet' AND c.attempts > 0))
		   AND c.closedAt > ?
		   AND (c.payload LIKE '%"repeatSec"%' OR c.payload LIKE '%"stockTarget"%')
		   AND NOT EXISTS (SELECT 1 FROM rolebot_corp_command_notice n WHERE n.commandID = c.commandID AND n.kind = ?)
		 ORDER BY c.corporationID, c.closedAt`, now-followOnLookback, noticeFollowed)
	if err != nil {
		rlogf("rolebots: order follow-ons: %v", err)
		return
	}
	var due []corpCommand
	for rows.Next() {
		if c, err := scanCommand(rows); err == nil {
			due = append(due, c)
		}
	}
	rows.Close()
	for _, c := range due {
		if ctx.Err() != nil {
			return
		}
		lk := corpOpLock(c.CorpID)
		if !lk.TryLock() {
			continue
		}
		func() {
			defer lk.Unlock()
			m.followOn(withOpLockHeld(ctx), c)
		}()
	}
}

// followOn is one closed order's turn: given again when due, else left for a later pass.
func (m *Mod) followOn(ctx context.Context, c corpCommand) {
	k := c.persist()
	now := clock.Unix()
	switch {
	case k.StockTarget > 0 && stockable(c.Kind):
		if !deskDue(c.CorpID, "stock."+strconv.FormatInt(c.CommandID, 10), stockCheckEvery) {
			return
		}
		p, ok := c.board()
		if !ok {
			m.noticeOnce(ctx, c.CommandID, noticeFollowed)
			return
		}
		short, gone := m.stockShort(ctx, c.CorpID, p, k.StockTarget)
		if gone {
			// The office is gone: nothing to stock.
			m.noticeOnce(ctx, c.CommandID, noticeFollowed)
			return
		}
		if short <= 0 {
			return
		}
		p.Qty = short
		m.postFollowOn(ctx, c, withPersist(encodeCommandPayload(p), k),
			fmt.Sprintf("restock: %s short of %s", fmtUnits(short), fmtUnits(k.StockTarget)))
	case k.RepeatSec > 0 && repeatKinds[c.Kind]:
		if now < c.PostedAt+k.RepeatSec {
			return
		}
		if c.Status == cmdRefused && m.fleetOrderSuperseded(ctx, c) {
			m.noticeOnce(ctx, c.CommandID, noticeFollowed)
			return
		}
		m.postFollowOn(ctx, c, c.Payload, "given again")
	default:
		m.noticeOnce(ctx, c.CommandID, noticeFollowed)
	}
}

// fleetOrderSuperseded reports whether the chair has given another fleet order of the same activity
// since a refused one: the chair's later word stands in for the repeat. Unreadable counts as
// superseded, so a repeat is never doubled.
func (m *Mod) fleetOrderSuperseded(ctx context.Context, c corpCommand) bool {
	p, ok := c.fleet()
	if !ok {
		return true
	}
	rows, err := m.db.QueryContext(ctx, `
		SELECT `+cmdCols+` FROM rolebot_corp_commands
		 WHERE corporationID = ? AND kind = ? AND commandID > ?`, c.CorpID, cmdKindFleet, c.CommandID)
	if err != nil {
		return true
	}
	defer rows.Close()
	for rows.Next() {
		later, err := scanCommand(rows)
		if err != nil {
			return true
		}
		if q, ok := later.fleet(); ok && q.Activity == p.Activity {
			return true
		}
	}
	return rows.Err() != nil
}

// stockShort is how many of a requisition's type its hangar lacks of the target, and whether the
// office is gone.
func (m *Mod) stockShort(ctx context.Context, corpID int64, p cmdBoardPayload, target int64) (short int64, gone bool) {
	office := m.officeAt(ctx, corpID, p.StationID)
	if office == 0 {
		return 0, true
	}
	have, err := evedb.GetMaterialQuantityAt(ctx, m.db, corpID, office, p.Flag, p.TypeID)
	if err != nil {
		return 0, false
	}
	return target - have, false
}

// followOnSpan is how long a follow-on stands before it lapses untaken: as long as its first did. Pure.
func followOnSpan(c corpCommand) int64 {
	span := c.ExpiresAt - c.PostedAt
	return min(max(span, followOnMinSpan), followOnMaxSpan)
}

// postFollowOn gives an order again from the same poster, noting the old one followed first so two
// passes never give it twice.
func (m *Mod) postFollowOn(ctx context.Context, c corpCommand, payload, why string) {
	if !m.noticeOnce(ctx, c.CommandID, noticeFollowed) {
		return
	}
	nc := corpCommand{CorpID: c.CorpID, PosterID: c.PosterID, PosterHat: c.PosterHat, Kind: c.Kind, Payload: payload,
		Note: clampText(fmt.Sprintf("%s (after #%d)", why, c.CommandID), 255), ExpiresAt: clock.Unix() + followOnSpan(c),
		Arm: c.Arm, PosterCEO: c.PosterCEO}
	id, err := m.postCorpCommand(ctx, nc)
	if err != nil {
		rlogf("rolebots: order follow-on of #%d: %v", c.CommandID, err)
		m.clearNotice(ctx, c.CommandID, noticeFollowed)
		return
	}
	m.humanLog(ctx, c.CorpID, c.PosterID, "repeat", id, 0, "%s %s by standing instruction (#%d after #%d)",
		c.Title(m, ctx), why, id, c.CommandID)
}

// ── the page ────────────────────────────────────────────────────────────────

// renewField is a held setting's checkbox: renew it until withdrawn.
func (p *mgPage) renewField(form string) string {
	checked := ""
	if p.cur(form, "renew", "") == "1" {
		checked = " checked"
	}
	return `<br><input type="checkbox" name="renew" value="1"` + checked + `><font size=3> renew it by itself until I withdraw it</font>`
}

// repeatField is a repeatable order's choice: once, daily or weekly.
func (p *mgPage) repeatField(form string) string {
	cur := p.cur(form, "repeat", "")
	return `<br><font size=3>Give it </font><select name="repeat">` + selOpt("", "once", cur == "") +
		selOpt("day", "again daily", cur == "day") + selOpt("week", "again weekly", cur == "week") + `</select><br>`
}

// stockField is a requisition's choice: once, or keep that many on hand.
func (p *mgPage) stockField() string {
	cur := p.cur("req", "stock", "")
	return p.lineHTML("Once or always", `<select name="stock">`+selOpt("", "this once", cur == "")+
		selOpt("1", "keep this many on hand", cur == "1")+`</select>`,
		"Kept on hand: whenever the hangar runs short, a new requisition is given for what is missing.")
}

// persistFromForm puts the form's standing instructions on the order it files: the preview's line,
// or why not.
func (p *mgPage) persistFromForm(cmds []corpCommand, hidden map[string]string) (string, string) {
	if len(cmds) != 1 {
		return "", ""
	}
	c := &cmds[0]
	k := c.persist()
	k.Renew, k.RepeatSec, k.StockTarget = false, 0, 0
	if p.q.Get("renew") == "1" && renewable(c.Kind) {
		k.Renew = true
		hidden["renew"] = "1"
	}
	switch p.q.Get("repeat") {
	case "":
	case "day", "week":
		if !repeatKinds[c.Kind] {
			return "", "That order cannot be repeated."
		}
		k.RepeatSec = repeatDailySec
		if p.q.Get("repeat") == "week" {
			k.RepeatSec = repeatWeeklySec
		}
		hidden["repeat"] = p.q.Get("repeat")
	default:
		return "", "Give it once, daily or weekly."
	}
	if p.q.Get("stock") == "1" && stockable(c.Kind) {
		b, ok := c.board()
		if !ok || b.Qty <= 0 {
			return "", "Give how many to keep on hand."
		}
		k.StockTarget = b.Qty
		hidden["stock"] = "1"
	}
	if !k.any() {
		return "", ""
	}
	c.Payload = withPersist(c.Payload, k)
	return p.pg.dim3("Standing instruction: it "+esp.IGBText(persistWords(k))+". Withdraw it, or stop it from the Briefing, to end that.") + "<br><br>", ""
}

// orderOfMine is an order of this corporation the pilot may act on, nil with why not.
func (p *mgPage) orderOfMine() (*corpCommand, string) {
	id, _ := strconv.ParseInt(p.q.Get("id"), 10, 64)
	c, err := p.m.getCorpCommand(p.ctx, id)
	if err != nil || c == nil || c.CorpID != p.corpID || !mayCancelCommand(p.scope, *c) {
		return nil, "No such order of yours."
	}
	return c, ""
}

// renewOrder holds a live setting again by hand.
func (p *mgPage) renewOrder() string {
	c, why := p.orderOfMine()
	if why != "" {
		return p.pg.ordersBanner(why, true)
	}
	if c.Status != cmdLive || holdEnd(*c) == 0 {
		return p.pg.ordersBanner("Only a setting in force can be held again. Give a lapsed one again instead.", true)
	}
	days := c.persist().HoldDays
	if p.q.Get("n") == "" {
		preview := igbF3(fmt.Sprintf("Hold <b>%s</b> — %s — for another <b>%d</b> day(s) from now?",
			esp.IGBText(c.Title(p.m, p.ctx)), esp.IGBText(c.Summary(p.m, p.ctx)), max(days, 1))) + "<br>"
		return p.askOnce("Hold it again?", preview, "renew", map[string]string{"id": strconv.FormatInt(c.CommandID, 10)}, "Hold it again")
	}
	if !useNonce(p.charID, p.q.Get("n")) {
		return p.pg.ordersBanner("That setting has already been held again.", true)
	}
	lk := corpOpLock(p.corpID)
	if !lockWithin(lk, 5*time.Second) {
		return p.pg.ordersBanner("The desk is busy with the corporation's orders. Try again in a minute.", true)
	}
	defer lk.Unlock()
	if why := p.m.renewHold(withOpLockHeld(p.ctx), *c, p.charID); why != "" {
		return p.pg.ordersBanner("It could not be held again: "+esp.IGBText(why)+".", true)
	}
	p.q.Del("form")
	return p.pg.ordersBanner("Held again.", false)
}

// giveAgain files a copy of an order, open or closed, as a new order from this pilot.
func (p *mgPage) giveAgain() string {
	c, why := p.orderOfMine()
	if why != "" {
		return p.pg.ordersBanner(why, true)
	}
	if !againable(c.Kind) {
		return p.pg.ordersBanner("That kind of order is given afresh from its form.", true)
	}
	nc := corpCommand{CorpID: p.corpID, PosterID: p.charID, PosterCEO: p.scope.CEO, PosterHat: p.m.officerHat(p.ctx, p.corpID, p.charID),
		Kind: c.Kind, Payload: c.Payload, Arm: c.Arm, ExpiresAt: clock.Unix() + followOnSpan(*c)}
	if !p.scope.CEO && (nc.Arm == "" || !p.scope.Commands(corpArm(nc.Arm))) {
		return p.pg.ordersBanner("That order is not one you can give.", true)
	}
	if why := p.m.overruled(p.ctx, p.scope, []corpCommand{nc}); why != "" {
		return p.pg.ordersBanner(why, true)
	}
	if p.q.Get("n") == "" {
		preview := igbF3("Give again: <b>"+esp.IGBText(c.Title(p.m, p.ctx))+"</b> — "+esp.IGBText(c.Summary(p.m, p.ctx))+".") + "<br>"
		if w := persistWords(c.persist()); w != "" {
			preview += p.pg.dim3("It "+esp.IGBText(w)+", as before.") + "<br>"
		}
		return p.askOnce("Give it again?", preview, "again", map[string]string{"id": strconv.FormatInt(c.CommandID, 10)}, "Give the order")
	}
	if !useNonce(p.charID, p.q.Get("n")) {
		return p.pg.ordersBanner("That order has already been given.", true)
	}
	id, err := p.m.postCorpCommand(p.ctx, nc)
	if err != nil {
		rlogf("rolebots: give order again: %v", err)
		return p.pg.ordersBanner("The order could not be filed. Try again shortly.", true)
	}
	p.m.logBot(0, logInfo, "order", "%s gave order #%d again as #%d for corporation %d", p.m.charNameOr(p.ctx, p.charID), c.CommandID, id, p.corpID)
	after := p.m.takeCommandsNow(p.ctx, p.corpID, []int64{id})
	p.q.Del("form")
	return p.outcomeBanner(after, "")
}

// againable is the kinds a copy of can be given: not placements, chat lines or orders bound to one
// item that has since moved. Pure.
func againable(kind string) bool {
	switch kind {
	case cmdKindChat, cmdKindHead, cmdKindSeat, cmdKindArm, cmdKindPosting, cmdKindMove, cmdKindSale, cmdKindFactory, cmdKindHangars, cmdKindHangarSetup:
		return false
	}
	return !retiredKinds[kind]
}

// stopFollowOn ends an order's standing instructions: an open one runs its course as given once, and
// a closed one is given again no more.
func (p *mgPage) stopFollowOn() string {
	c, why := p.orderOfMine()
	if why != "" {
		return p.pg.ordersBanner(why, true)
	}
	k := c.persist()
	if !k.any() {
		return p.pg.ordersBanner("That order has no standing instruction.", true)
	}
	if p.q.Get("n") == "" {
		preview := igbF3("Stop <b>"+esp.IGBText(c.Title(p.m, p.ctx))+"</b> — it "+esp.IGBText(persistWords(k))+"?") + "<br>" +
			p.pg.dim3("An order in hand runs its course as given; nothing is given again after it.") + "<br>"
		return p.askOnce("Stop the standing instruction?", preview, "stop", map[string]string{"id": strconv.FormatInt(c.CommandID, 10)}, "Stop it")
	}
	if !useNonce(p.charID, p.q.Get("n")) {
		return p.pg.ordersBanner("That has already been stopped.", true)
	}
	if _, err := p.m.db.ExecContext(p.ctx, `UPDATE rolebot_corp_commands SET payload = ? WHERE commandID = ?`,
		withPersist(c.Payload, cmdPersist{}), c.CommandID); err != nil {
		return p.pg.ordersBanner("It could not be stopped. Try again shortly.", true)
	}
	p.m.noticeOnce(p.ctx, c.CommandID, noticeFollowed)
	p.m.humanLog(p.ctx, p.corpID, p.charID, "stop", c.CommandID, 0, "%s stopped %s from %s", p.m.charNameOr(p.ctx, p.charID),
		c.Title(p.m, p.ctx), persistWords(k))
	p.q.Del("form")
	return p.pg.ordersBanner("Stopped.", false)
}
