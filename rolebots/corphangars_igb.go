package rolebots

import (
	"strings"

	"gurimoon/esp"
)

// The Hangars form of the Management page: the CEO's two switches over what the bots do in the
// hangars by themselves (corphangars.go). The layout itself is fixed, and the button that applies it
// is on the Corporation page (corphangarsetup.go).

func onOff(v bool) string {
	if v {
		return "on"
	}
	return "off"
}

func writeHangarsForm(p *mgPage, b *strings.Builder, _ corpArm) {
	b.WriteString(p.open("hangars"))
	row := func(label, name string, cur bool, on, off string) {
		v := p.cur("hangars", name, onOff(cur))
		b.WriteString(`<font size=3>` + esp.IGBText(label) + `: </font><select name="` + name + `">` +
			selOpt("on", on, v == "on") + selOpt("off", off, v != "on") + `</select><br>`)
	}
	row("Sorting", "sort", p.m.sortsHangars(p.ctx, p.corpID), "bots put goods in the right hangar", "leave goods where they are")
	row("Cheap loot", "melt", p.m.meltsLoot(p.ctx, p.corpID), "reprocess it into minerals", "keep it")
	b.WriteString(p.submit("Save"))
}

func parseHangarsForm(p *mgPage, _ corpArm, hidden map[string]string) ([]corpCommand, string, string) {
	read := func(name string) (bool, bool) {
		v := p.q.Get(name)
		hidden[name] = v
		return v == "on", v == "on" || v == "off"
	}
	sort, ok1 := read("sort")
	melt, ok2 := read("melt")
	if !ok1 || !ok2 {
		return nil, "", "Choose on or off for both."
	}
	if sort == p.m.sortsHangars(p.ctx, p.corpID) && melt == p.m.meltsLoot(p.ctx, p.corpID) {
		return nil, "", "That is how it already stands."
	}
	lines := []string{"Bots leave goods where members put them. What the corporation buys stays in Sales unless it was bought for an order."}
	if sort {
		lines[0] = "Bots keep goods in the hangar they belong in. They take only blueprints out of the Fleet Yard, and leave Logistics and hangar 7 alone."
	}
	if melt {
		lines = append(lines, "Loot in Sales worth under "+iskString(spoilsListMinValue)+
			" a stack, with nobody bidding a fair price, is reprocessed into minerals for Industry. <b>The items are destroyed.</b>")
	} else {
		lines = append(lines, "Loot too cheap to list stays in Sales.")
	}
	return []corpCommand{{Kind: cmdKindHangars, Payload: encodeCommandPayload(cmdHangarsPayload{Sort: &sort, Melt: &melt})}},
		igbF3(strings.Join(lines, "<br>")) + "<br><br>", ""
}
