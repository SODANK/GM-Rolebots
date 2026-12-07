package rolebots

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"gurimoon/esp"
)

// The dispatch desk's pages: the Logistics board's two forms (send a pilot on a courier
// contract, hand a haul leg to a pilot) and the department page's list of dispatches
// (corpdispatch.go). Withdrawing a dispatch order on the board releases the contract.

const dispatchFormMax = 25

// dispatchOfferLabel is one contract as the form lists it.
func (m *Mod) dispatchOfferLabel(ctx context.Context, from, to int64, m3, reward, collateral float64, madeOut bool) string {
	s := fmt.Sprintf("%s to %s, %.0f m3, %s reward, %s collateral", m.stationLabel(ctx, from), m.stationLabel(ctx, to),
		m3, iskString(reward), iskString(collateral))
	if madeOut {
		s = "[ours] " + s
	}
	return s
}

// logisticsPilotSelect is a select of the corporation's Logistics bots, with "any" when anyLabel is set.
func (p *mgPage) logisticsPilotSelect(name, cur, anyLabel string) (string, int) {
	ids := p.m.logisticsBots(p.ctx, p.corpID)
	var b strings.Builder
	b.WriteString(`<select name="` + name + `">`)
	if anyLabel != "" {
		b.WriteString(selOpt("", anyLabel, cur == ""))
	}
	for _, id := range ids {
		v := strconv.FormatInt(id, 10)
		b.WriteString(selOpt(v, p.m.charNameOr(p.ctx, id), cur == v))
	}
	b.WriteString(`</select>`)
	return b.String(), len(ids)
}

func writeDispatchForm(p *mgPage, b *strings.Builder, a corpArm) {
	offers, roster, err := p.m.dispatchOffers(p.ctx, p.corpID)
	if err != nil || len(offers) == 0 {
		b.WriteString(p.pg.dim3("No courier contract is open to the corporation right now.") + "<br>")
		return
	}
	pilots, n := p.logisticsPilotSelect("pilot", p.cur("dispatch", "pilot", ""), "the best free Logistics pilot")
	if n == 0 {
		b.WriteString(p.pg.dim3("Logistics has no bot pilot to send.") + "<br>")
		return
	}
	cur := p.cur("dispatch", "contract", "")
	var sel strings.Builder
	sel.WriteString(`<select name="contract">`)
	for i, l := range offers {
		if i >= dispatchFormMax {
			break
		}
		v := strconv.FormatInt(l.MissionID, 10)
		sel.WriteString(selOpt(v, p.m.dispatchOfferLabel(p.ctx, l.PickupStationID, l.DropStationID,
			l.Volume, l.TotalReward, l.Collateral, dispatchMadeOut(l, p.corpID, roster)), cur == v))
	}
	sel.WriteString(`</select>`)
	b.WriteString(p.open("dispatch") + "<br>")
	b.WriteString(p.lineHTML("Contract", sel.String(),
		"Contracts made out to the corporation ([ours]) come first. The pilot pays the collateral and keeps the reward."))
	b.WriteString(p.lineHTML("Pilot", pilots, "A tower leg it could take still goes first."))
	b.WriteString(p.submit("Preview dispatch"))
}

func parseDispatchForm(p *mgPage, a corpArm, hidden map[string]string) ([]corpCommand, string, string) {
	mission, err := strconv.ParseInt(p.q.Get("contract"), 10, 64)
	if err != nil || mission <= 0 {
		return no("Pick a contract.")
	}
	var carrier int64
	if v := strings.TrimSpace(p.q.Get("pilot")); v != "" {
		if carrier, err = strconv.ParseInt(v, 10, 64); err != nil {
			return no("Pick a pilot.")
		}
		ok := false
		for _, id := range p.m.logisticsBots(p.ctx, p.corpID) {
			ok = ok || id == carrier
		}
		if !ok {
			return no("That pilot is not in Logistics.")
		}
	}
	offers, roster, err := p.m.dispatchOffers(p.ctx, p.corpID)
	if err != nil {
		return no("The contracts could not be read. Try again shortly.")
	}
	var label string
	for _, l := range offers {
		if l.MissionID == mission {
			label = p.m.dispatchOfferLabel(p.ctx, l.PickupStationID, l.DropStationID,
				l.Volume, l.TotalReward, l.Collateral, dispatchMadeOut(l, p.corpID, roster))
		}
	}
	if label == "" {
		return no("That contract is no longer open to the corporation.")
	}
	who := "the best free Logistics pilot"
	if carrier != 0 {
		who = p.m.charNameOr(p.ctx, carrier)
	}
	p.keep(hidden, "contract", "pilot")
	return one(corpCommand{Kind: cmdKindDispatch, Payload: encodeCommandPayload(cmdBoardPayload{MissionID: mission, CharID: carrier})},
		igbF3("Send <b>"+esp.IGBText(who)+"</b> on courier contract "+strconv.FormatInt(mission, 10)+": "+esp.IGBText(label)+".")+"<br>"+
			p.pg.dim3("The pilot pays the collateral and keeps the reward. Withdraw the order to take the contract back before pickup."))
}

func writeHaulAssignForm(p *mgPage, b *strings.Builder, a corpArm) {
	legs, err := p.m.queryHauls(p.ctx, `WHERE corporationID = ? AND status IN ('open', 'claimed') AND COALESCE(carrying, '') = ''
		ORDER BY deadline LIMIT 30`, p.corpID)
	if err != nil || len(legs) == 0 {
		b.WriteString(p.pg.dim3("No haul leg is waiting.") + "<br>")
		return
	}
	pilots, n := p.logisticsPilotSelect("pilot", p.cur("haulassign", "pilot", ""), "")
	if n == 0 {
		b.WriteString(p.pg.dim3("Logistics has no bot pilot to hand it to.") + "<br>")
		return
	}
	cur := p.cur("haulassign", "leg", "")
	var sel strings.Builder
	sel.WriteString(`<select name="leg">`)
	for _, l := range legs {
		v := strconv.FormatInt(l.LegID, 10)
		who := "waiting"
		if l.CarrierID != 0 {
			who = p.m.charNameOr(p.ctx, l.CarrierID)
		}
		sel.WriteString(selOpt(v, fmt.Sprintf("%s, %s to %s, %.0f m3 (%s)", l.Kind, p.m.stationLabel(p.ctx, l.FromStationID),
			p.m.stationLabel(p.ctx, l.ToStationID), l.M3, who), cur == v))
	}
	sel.WriteString(`</select>`)
	b.WriteString(p.open("haulassign") + "<br>")
	b.WriteString(p.lineHTML("Leg", sel.String(), "A leg nobody has loaded yet."))
	b.WriteString(p.lineHTML("Pilot", pilots, "It flies the leg at its next errand, before any courier contract."))
	b.WriteString(p.submit("Preview hand-over"))
}

func parseHaulAssignForm(p *mgPage, a corpArm, hidden map[string]string) ([]corpCommand, string, string) {
	leg, err := strconv.ParseInt(p.q.Get("leg"), 10, 64)
	if err != nil || leg <= 0 {
		return no("Pick a leg.")
	}
	carrier, err := strconv.ParseInt(p.q.Get("pilot"), 10, 64)
	if err != nil || carrier <= 0 {
		return no("Pick a pilot.")
	}
	l, err := p.m.loadHaul(p.ctx, leg)
	if err != nil || l == nil || l.CorpID != p.corpID || (l.Status != "open" && l.Status != "claimed") || l.carryingAny() {
		return no("That leg is no longer waiting.")
	}
	ok := false
	for _, id := range p.m.logisticsBots(p.ctx, p.corpID) {
		ok = ok || id == carrier
	}
	if !ok {
		return no("That pilot is not in Logistics.")
	}
	p.keep(hidden, "leg", "pilot")
	return one(corpCommand{Kind: cmdKindHaulTo, Payload: encodeCommandPayload(cmdBoardPayload{LegID: leg, CharID: carrier})},
		igbF3(fmt.Sprintf("Hand the %s leg from %s to %s (%.0f m3) to <b>%s</b>.", esp.IGBText(l.Kind),
			esp.IGBText(p.m.stationLabel(p.ctx, l.FromStationID)), esp.IGBText(p.m.stationLabel(p.ctx, l.ToStationID)), l.M3,
			esp.IGBText(p.m.charNameOr(p.ctx, carrier)))))
}

// dispatchPanel is the Logistics page's list of the latest dispatches.
func (m *Mod) dispatchPanel(ctx context.Context, pg igbPage, corpID int64) (esp.Panel, int) {
	panel := esp.Panel{Title: "Courier dispatches", Align: []string{"", "", "right"}, Width: []string{"", "150", "120"},
		Empty: "Nobody has been sent on a courier contract."}
	live := 0
	for _, d := range m.recentDispatches(ctx, corpID, 15) {
		if d.live() {
			live++
		}
		by := "the desk"
		if d.AssignedBy != 0 {
			by = m.charNameOr(ctx, d.AssignedBy)
		}
		what := igbF3(fmt.Sprintf("contract %d", d.MissionID)) + "<br>" + pg.soft("sent by "+esp.IGBText(by)+" "+igbAgo(d.AssignedAt))
		status := esp.IGBText(d.Status)
		if d.Note != "" && !d.live() {
			status += "<br>" + pg.soft(esp.IGBText(d.Note))
		}
		panel.Rows = append(panel.Rows, []string{what, igbF3(esp.IGBText(m.charNameOr(ctx, d.CarrierID))), igbF3(status)})
	}
	return panel, live
}
