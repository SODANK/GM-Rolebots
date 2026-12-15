package rolebots

import (
	"math"
	"strings"
	"testing"
)

var (
	tOre      = hangarItem{TypeID: 1, GroupID: 462, CatID: catAsteroid}
	tMineral  = hangarItem{TypeID: 34, GroupID: groupMineral, CatID: 4}
	tPart     = hangarItem{TypeID: 3, GroupID: componentGroup, CatID: 17}
	tShip     = hangarItem{TypeID: 4, GroupID: 25, CatID: catShip}
	tModule   = hangarItem{TypeID: 5, GroupID: 53, CatID: catModule}
	tTrinket  = hangarItem{TypeID: 6, GroupID: 280, CatID: 17}
	tOriginal = hangarItem{TypeID: 7, GroupID: 105, CatID: catBlueprint}
	tCopy     = hangarItem{TypeID: 7, GroupID: 105, CatID: catBlueprint, Copy: true}
)

const tBase, tHangarOffice = int64(60000001), int64(900)

func tBook(human bool) *hangarBook {
	return &hangarBook{Human: human, Asked: map[[2]int64]int64{}, Trade: map[[2]int64]bool{},
		Yard: map[int64]int64{tModule.TypeID: 5}, Parts: map[int64]bool{}, Input: map[int64]bool{tPart.TypeID: true},
		Work: func(int64) stationWork {
			return stationWork{Uses: map[int64]bool{tPart.TypeID: true}, Short: map[int64]int64{tPart.TypeID: 30}}
		}}
}

func TestHangarForItem(t *testing.T) {
	asked := tBook(false)
	asked.Asked[[2]int64{tBase, tTrinket.TypeID}] = corpDivStarbase
	for _, c := range []struct {
		name string
		b    *hangarBook
		it   hangarItem
		held int64
		want int64
	}{
		{"an original", tBook(false), tOriginal, 0, corpDivOriginals},
		{"a copy", tBook(false), tCopy, 0, corpDivCopies},
		{"ore", tBook(false), tOre, 0, corpDivIndustry},
		{"minerals", tBook(false), tMineral, 0, corpDivIndustry},
		{"a part the builders are short of", tBook(false), tPart, 0, corpDivIndustry},
		{"a module the Yard is short of", tBook(false), tModule, 4, corpDivYard},
		{"a module the Yard has enough of", tBook(false), tModule, 5, corpDivSales},
		{"a ship no kit flies", tBook(false), tShip, 0, corpDivSales},
		{"anything else", tBook(false), tTrinket, 0, corpDivSales},
		{"something a requisition asks for", asked, tTrinket, 0, corpDivStarbase},
	} {
		if got := hangarForItem(c.b, c.it, tBase, c.held); got != c.want {
			t.Errorf("%s: hangar %d, want %d", c.name, flagDiv(got), flagDiv(c.want))
		}
	}
}

func TestHangarResort(t *testing.T) {
	trade := tBook(false)
	trade.Trade[[2]int64{tBase, tOriginal.TypeID}] = true
	trade.Trade[[2]int64{tBase, tMineral.TypeID}] = true
	for _, c := range []struct {
		name  string
		b     *hangarBook
		it    hangarItem
		flag  int64
		to    int64
		units int64
	}{
		{"ore leaves Sales", tBook(false), tOre, corpDivSales, corpDivIndustry, 100},
		{"a part leaves Sales as far as it is short", tBook(false), tPart, corpDivSales, corpDivIndustry, 30},
		{"a module stays for sale", tBook(false), tModule, corpDivSales, corpDivSales, 0},
		{"trade stock stays", trade, tMineral, corpDivSales, corpDivSales, 0},
		{"a print bought to resell stays", trade, tOriginal, corpDivSales, corpDivSales, 0},
		{"any other print is shelved", tBook(false), tOriginal, corpDivSales, corpDivOriginals, 100},
		{"a copy among the originals", tBook(false), tCopy, corpDivOriginals, corpDivCopies, 100},
		{"work in progress stays in Industry", tBook(false), tPart, corpDivIndustry, corpDivIndustry, 0},
		{"a finished ship goes to Sales", tBook(false), tShip, corpDivIndustry, corpDivSales, 100},
		{"a kit's module goes to the Yard", tBook(false), tModule, corpDivIndustry, corpDivYard, 100},
		{"a ship no kit flies leaves the Yard", tBook(false), tShip, corpDivYard, corpDivSales, 100},
		{"nothing leaves a person's Yard", tBook(true), tShip, corpDivYard, corpDivYard, 0},
		{"nor a person's Industry", tBook(true), tShip, corpDivIndustry, corpDivIndustry, 0},
		{"but a print does", tBook(true), tCopy, corpDivYard, corpDivCopies, 100},
		{"Logistics is left alone", tBook(false), tShip, corpDivStarbase, corpDivStarbase, 0},
	} {
		to, units := hangarResort(c.b, c.it, c.flag, tBase, 100)
		if to != c.to || units != c.units {
			t.Errorf("%s: %d to hangar %d, want %d to hangar %d", c.name, units, flagDiv(to), c.units, flagDiv(c.to))
		}
	}
}

func tStack(id int64, it hangarItem, flag, qty int64) officeStack {
	return officeStack{StationID: tBase, OfficeID: tHangarOffice, ItemID: id, Qty: qty, Flag: flag, hangarItem: it}
}

func TestPlanHangarSort(t *testing.T) {
	stacks := []officeStack{
		tStack(1, tPart, corpDivSales, 20), tStack(2, tPart, corpDivSales, 20), // 30 short: 20, then 10
		tStack(3, tOre, corpDivSales, 100),
		tStack(4, tCopy, corpDivOriginals, 1),
	}
	held := map[divisionHold]int64{{tHangarOffice, corpDivSales, tOre.TypeID}: 60}
	got := planHangarSort(tBook(false), stacks, held, 0)
	want := []struct{ item, units, to int64 }{{1, 20, corpDivIndustry}, {2, 10, corpDivIndustry}, {3, 40, corpDivIndustry}, {4, 1, corpDivCopies}}
	if len(got) != len(want) {
		t.Fatalf("%d moves, want %d: %+v", len(got), len(want), got)
	}
	for i, w := range want {
		if got[i].ItemID != w.item || got[i].Units != w.units || got[i].To != w.to {
			t.Errorf("move %d: item %d, %d to %d; want %+v", i, got[i].ItemID, got[i].Units, got[i].To, w)
		}
	}
	if held[divisionHold{tHangarOffice, corpDivSales, tOre.TypeID}] != 60 {
		t.Error("the caller's holds were changed")
	}
	if got := planHangarSort(tBook(false), stacks, nil, 2); len(got) != 2 {
		t.Errorf("limit 2 gave %d moves", len(got))
	}
}

func TestSortedHangarsStaySorted(t *testing.T) {
	// Where a thing is delivered is where the sorter leaves it, or the two would pass it back and forth.
	for _, human := range []bool{false, true} {
		for _, it := range []hangarItem{tOre, tMineral, tPart, tShip, tModule, tTrinket, tOriginal, tCopy} {
			b := tBook(human)
			to := hangarForItem(b, it, tBase, math.MaxInt32)
			if next, units := hangarResort(b, it, to, tBase, 10); units != 0 {
				t.Errorf("type %d delivered to %d is sent on to %d", it.TypeID, flagDiv(to), flagDiv(next))
			}
			for _, from := range []int64{corpDivSales, corpDivOriginals, corpDivCopies, corpDivIndustry, corpDivYard} {
				mid, units := hangarResort(b, it, from, tBase, 10)
				if units == 0 {
					continue
				}
				if next, again := hangarResort(b, it, mid, tBase, 10); again != 0 && !(mid == corpDivSales && it == tPart) {
					t.Errorf("type %d goes %d to %d and on to %d", it.TypeID, flagDiv(from), flagDiv(mid), flagDiv(next))
				}
			}
		}
	}
}

func TestPickSalesLotsLeavesClaimedGoods(t *testing.T) {
	stacks := []officeStack{tStack(1, tModule, corpDivSales, 10), tStack(2, tShip, corpDivYard, 1), tStack(3, tPart, corpDivSales, 10)}
	key := [2]int64{tBase, tModule.TypeID}
	pick := func(b *hangarBook, unfiled, kits int64) []salesLot {
		return pickSalesLots(b, stacks, nil, nil, map[[2]int64]int64{key: unfiled}, map[int64]int64{tModule.TypeID: kits})
	}
	if got := pick(tBook(false), 0, 0); len(got) != 1 || got[0].ItemID != 1 || got[0].Qty != 10 {
		t.Fatalf("lots %+v, want the module stack alone", got)
	}
	if got := pick(tBook(false), 4, 3); len(got) != 1 || got[0].Qty != 3 {
		t.Errorf("4 not filed and 3 for kits leaves 3 to sell, got %+v", got)
	}
	if got := pick(tBook(false), 10, 0); len(got) != 0 {
		t.Errorf("a purchase nobody has filed was put up for sale: %+v", got)
	}
	b := tBook(false)
	b.Asked[key] = corpDivYard
	if got := pick(b, 0, 0); len(got) != 0 {
		t.Errorf("goods a requisition waits for were put up for sale: %+v", got)
	}
}

func TestHangarNameChanges(t *testing.T) {
	old := map[int]string{1: "[IND] Materials", 2: "[RND] Blueprint Library", 3: "[IND] Production",
		4: "[SEC] Armory & Spoils", 5: "My Stuff", 6: "Logistics", 7: "[MIN] Fleet Yard"}
	got := hangarNameChanges(old, false)
	want := map[int]string{1: "Sales", 2: "Blueprint Originals", 3: "Blueprint Copies", 4: "Industry", 7: ""}
	if len(got) != len(want) {
		t.Errorf("changes %v, want %v", got, want)
	}
	for d, n := range want {
		if v, ok := got[d]; !ok || v != n {
			t.Errorf("hangar %d: %q %v, want %q", d, v, ok, n)
		}
	}
	if got := hangarNameChanges(old, true); got[5] != "Fleet Yard" {
		t.Errorf("the button leaves the CEO's own name: %v", got)
	}
	if got := hangarNameChanges(map[int]string{7: "Dad's"}, true); got[7] != "" || len(got) != 6 {
		t.Errorf("hangar 7 is the CEO's own: %v", got)
	} else if _, ok := got[7]; ok {
		t.Error("the CEO's own name on hangar 7 was taken off")
	}
	for _, n := range hangarNames {
		if strings.ContainsAny(n, "[]") {
			t.Errorf("a tag in %q", n)
		}
	}
}

func TestHangarPlanRows(t *testing.T) {
	names := map[int]string{}
	for d, n := range hangarNames {
		names[d] = n
	}
	if p := (hangarPlan{Rows: hangarPlanRows(names, nil)}); p.pending() {
		t.Error("a corporation in order has something pending")
	}
	if p := (hangarPlan{Rows: hangarPlanRows(names, nil), Off: 1}); !p.pending() {
		t.Error("a member short of its roles is not pending")
	}
	rows := hangarPlanRows(map[int]string{1: "Materials"}, []hangarMove{{officeStack: tStack(1, tOre, corpDivSales, 5), To: corpDivIndustry, Units: 5}})
	if len(rows) != 7 || !rows[0].Change || rows[0].Misplaced != 1 || rows[6].Change {
		t.Errorf("rows %+v", rows)
	}
}

// ── the migration ────────────────────────────────────────────────────────────

func tOld(it hangarItem) oldStack {
	return oldStack{hangarItem: it, Input: it == tPart || it == tMineral}
}

// oldLayoutsSeen is every way the live corporations had lent their hangars out.
func oldLayoutsSeen() []map[int][]oldUse {
	var out []map[int][]oldUse
	uses := []oldUse{oldArmory, oldYard, oldSpoils}
	slots := []int{0, 2, 3, 4, 5, 7}
	for _, a := range slots {
		for _, y := range slots {
			for _, s := range slots {
				l := map[int][]oldUse{}
				for i, d := range []int{a, y, s} {
					if d != 0 {
						l[d] = append(l[d], uses[i])
					}
				}
				out = append(out, l)
			}
		}
	}
	return out
}

func TestMigrationOnEveryOldLayout(t *testing.T) {
	items := []hangarItem{tOre, tMineral, tPart, tShip, tModule, tTrinket, tOriginal, tCopy}
	for _, lent := range oldLayoutsSeen() {
		l := oldLayoutOf(lent)
		for div := 1; div <= 7; div++ {
			for _, it := range items {
				to := newHangarFor(l, div, tOld(it))
				if div == 6 || (div == 7 && len(lent[7]) == 0) {
					if to != 0 {
						t.Fatalf("%v: hangar %d is not the module's, moved to %d", lent, div, flagDiv(to))
					}
					continue
				}
				if d := flagDiv(to); d < 1 || d > 5 {
					t.Fatalf("%v: type %d from hangar %d goes to %d", lent, it.TypeID, div, d)
				}
				trade := div == 5 && len(lent[5]) == 0
				if it.Print() && !trade && to != printDivision(it.Copy) {
					t.Errorf("%v: a print from hangar %d goes to %d", lent, div, flagDiv(to))
				}
				fleet := l.fleet(div)
				if it == tShip && fleet {
					s := tOld(it)
					s.Assembled = true
					if got := newHangarFor(l, div, s); got != corpDivYard {
						t.Errorf("%v: an assembled ship from the fleet's hangar %d goes to %d", lent, div, flagDiv(got))
					}
				}
				if it == tModule && !fleet && to == corpDivYard {
					t.Errorf("%v: a module from hangar %d goes to the Yard", lent, div)
				}
			}
		}
	}
}

func TestMigrationPlacement(t *testing.T) {
	l := oldLayoutOf(map[int][]oldUse{4: {oldArmory, oldSpoils}, 7: {oldYard}})
	fitted := tOld(tModule)
	fitted.Fitted = true
	for _, c := range []struct {
		name string
		div  int
		s    oldStack
		want int64
	}{
		{"materials", 1, tOld(tMineral), corpDivIndustry},
		{"a module stuck in Materials", 1, tOld(tModule), corpDivSales},
		{"a component in Production", 3, tOld(tPart), corpDivIndustry},
		{"a finished ship in Production", 3, tOld(tShip), corpDivSales},
		{"trade goods", 5, tOld(tMineral), corpDivSales},
		{"a kit's module in a shared hangar", 4, fitted, corpDivYard},
		{"loot in a shared hangar", 4, tOld(tModule), corpDivSales},
		{"a module in the Yard", 7, tOld(tModule), corpDivYard},
	} {
		if got := newHangarFor(l, c.div, c.s); got != c.want {
			t.Errorf("%s: hangar %d, want %d", c.name, flagDiv(got), flagDiv(c.want))
		}
	}
	for _, c := range []struct {
		name string
		flag int64
		it   hangarItem
		want int64
	}{
		{"a module for the Armory", 118, tModule, corpDivYard},
		{"a module for the builders", 4, tModule, corpDivIndustry},
		{"a print for the library", 116, tOriginal, corpDivOriginals},
		{"goo for Production", 117, tPart, corpDivIndustry},
		{"trade goods", 119, tTrinket, corpDivSales},
		{"tower fuel", 120, tTrinket, 120},
		{"the member's own hangar", 0, tTrinket, 0},
	} {
		if got := newOrderFlag(l, c.flag, tOld(c.it)); got != c.want {
			t.Errorf("order: %s: flag %d, want %d", c.name, got, c.want)
		}
	}
}

func TestMigrationHaulFlags(t *testing.T) {
	l := oldLayoutOf(map[int][]oldUse{5: {oldArmory}})
	st := func(it haulItem) oldStack { return tOld(map[int64]hangarItem{4: tShip, 3: tPart}[it.TypeID]) }
	items := []haulItem{{TypeID: 4, Qty: 1, Flag: 117}}
	from, to := haulFlags(l, true, 117, 119, items, st)
	if from != corpDivSales || items[0].Flag != corpDivSales || to != corpDivYard {
		t.Errorf("a hull from Production to the Armory: from %d, line %d, to %d", from, items[0].Flag, to)
	}
	items = []haulItem{{TypeID: 3, Qty: 2000, Flag: -1}}
	from, to = haulFlags(l, false, 0, 117, items, st)
	if from != 0 || items[0].Flag != -1 || to != corpDivIndustry {
		t.Errorf("tower output: from %d, line %d, to %d", from, items[0].Flag, to)
	}
}

func TestHangarLetterBody(t *testing.T) {
	s := hangarLetterBody(map[int]string{1: "Sales"}, map[[2]int64]int{{4, 118}: 3, {118, 119}: 1})
	for _, w := range []string{"1. <b>Sales</b>", "3 stacks from hangar 1 to hangar 4", "1 stack from hangar 4 to hangar 5", "Set up hangars"} {
		if !strings.Contains(s, w) {
			t.Errorf("letter lacks %q", w)
		}
	}
}

// ── kits and copies ──────────────────────────────────────────────────────────

func TestKitHullGone(t *testing.T) {
	const now = int64(100 * 86400)
	for _, c := range []struct {
		name            string
		lines, open     int
		doneAt, planned int64
		want            bool
	}{
		{"a hull on order", 1, 1, 0, 0, false},
		{"the order was cancelled", 1, 0, 0, now, true},
		{"delivered just now", 1, 0, now, 0, false},
		{"delivered long ago and gone", 1, 0, 1, 0, true},
		{"planned on a hull just taken", 0, 0, 0, now, false},
		{"planned on a hull long gone", 0, 0, 0, 1, true},
	} {
		if got := kitHullGone(c.lines, c.open, c.doneAt, c.planned, now); got != c.want {
			t.Errorf("%s: %v", c.name, got)
		}
	}
}

func TestCopyKeep(t *testing.T) {
	if n := copyKeep(0, 0, 0); n != corpCopyShelfFloor+copyBatchMin {
		t.Errorf("a type nobody asks for: %d", n)
	}
	if n := copyKeep(corpCopyShelfMax, 1e18, 1e6); n > corpCopyShelfMax+copyStockTargetSelling {
		t.Errorf("no ceiling: %d", n)
	}
	const corpID = 99000001
	defer copyKeeps.Delete(int64(corpID))
	noteCopyKeep(corpID, map[int64]int{7: 40})
	noteCopyKeep(corpID, map[int64]int{8: 12})
	if copyKeepOf(corpID, 7) != 40 || copyKeepOf(corpID, 8) != 12 || copyKeepOf(corpID, 9) != copyKeep(0, 0, 0) {
		t.Error("keeps of two bases do not add up")
	}
}

func TestHangarRolesHeld(t *testing.T) {
	want := armOwnRoles(armMining)
	if hangarRolesHeld(want&^divTakeBit(5), want) || !hangarRolesHeld(want, want) || !hangarRolesHeld(1, want) {
		t.Error("hangarRolesHeld")
	}
}
