package rolebots

import (
	"math"
	"testing"
)

// The corporation's stock is Finance's: only a Finance pilot carries the exchange orders.
func TestSCCMandateCarrierIsFinanceOnly(t *testing.T) {
	old := armIndex.Load()
	defer armIndex.Store(old)
	idx := map[int64]armSeat{
		1: {CorpID: 10, Arm: armFinance, Tier: armTierHead},
		2: {CorpID: 10, Arm: armFinance, Tier: armTierMember},
		3: {CorpID: 10, Arm: armSales, Tier: armTierHead},
		4: {CorpID: 10, Arm: armSales},
		5: {CorpID: 11, Arm: armFinance},
	}
	armIndex.Store(&idx)
	for _, c := range []struct {
		name   string
		charID int64
		corpID int64
		want   bool
	}{
		{"the head of Finance", 1, 10, true},
		{"a Finance member", 2, 10, true},
		{"the head of Sales", 3, 10, false},
		{"a Sales trader", 4, 10, false},
		{"Finance of another corporation", 5, 10, false},
		{"nobody's", 6, 10, false},
	} {
		if got := sccMandateCarrier(c.charID, c.corpID); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}

func TestPlanLadderCarriesStockOrdersAfterDispatch(t *testing.T) {
	names := planLadderNames()
	at := map[string]int{}
	for i, n := range names {
		at[n] = i
	}
	s, ok := at["scc-mandate"]
	if !ok {
		t.Fatalf("no scc-mandate rung in %v", names)
	}
	if at["dispatch"] != s-1 {
		t.Fatalf("scc-mandate rung out of place: %v", names)
	}
}

func TestSharesOrderTerms(t *testing.T) {
	base := Charter{PremiumMax: 0.3, ControlFloor: 0.51, Haircut: 0.2, BuybackWeekly: 0.1, PayoutRatio: 0.4, DividendEverySec: 7 * 86400}
	near := func(a, b float64) bool { return math.Abs(a-b) < 1e-9 }

	tm := cmdSharesPayload{Sell: true, PremiumPct: 15, KeepPct: 60, OfferPct: 1.5, Buy: true, BidPct: 90, WeeklyPct: 20,
		PayoutPct: 25, EveryDays: 14}.terms(base)
	if !tm.sell || !tm.buy || !near(tm.offerDay, 0.015) {
		t.Errorf("switches: %+v", tm)
	}
	if !near(tm.ch.PremiumMax, 0.15) || !near(tm.ch.ControlFloor, 0.6) || !near(tm.ch.Haircut, 0.1) ||
		!near(tm.ch.BuybackWeekly, 0.2) || !near(tm.ch.PayoutRatio, 0.25) || tm.ch.DividendEverySec != 14*86400 {
		t.Errorf("charter: %+v", tm.ch)
	}

	off := cmdSharesPayload{Sell: false, Buy: false, WeeklyPct: 30, BidPct: 10, PremiumPct: 500}.terms(base)
	if off.sell || off.buy {
		t.Errorf("switches off: %+v", off)
	}
	if off.ch.BuybackWeekly != 0 {
		t.Errorf("buyback off spends nothing, got %v", off.ch.BuybackWeekly)
	}
	if !near(off.ch.Haircut, 1-sharesBidMinPct/100) || !near(off.ch.PremiumMax, sharesPremiumMaxPct/100) {
		t.Errorf("bounds: haircut %v premium %v", off.ch.Haircut, off.ch.PremiumMax)
	}
	if off.ch.DividendEverySec != base.DividendEverySec || off.ch.PayoutRatio != 0 {
		t.Errorf("dividend: %+v", off.ch)
	}
}

func TestFinanceDeskRunsTheShares(t *testing.T) {
	names := chairDeskNames(corpHead{Arm: armFinance})
	if len(names) != 1 || names[0] != "shares" {
		t.Errorf("Finance head: %v", names)
	}
	names = chairDeskNames(corpHead{Arm: armFinance, Flags: headFlagStipend})
	if len(names) != 2 || names[0] != "shares" || names[1] != "stipends" {
		t.Errorf("Finance head with stipends: %v", names)
	}
	for _, d := range chairDeskNames(corpHead{Arm: armSales, Flags: headFlagListStock}) {
		if d == "shares" {
			t.Errorf("Sales runs the shares")
		}
	}
}

func TestFinanceFormsAreOnTheFinancePage(t *testing.T) {
	for _, c := range []struct {
		name  string
		scope commandScope
		form  string
		arm   corpArm
		want  bool
	}{
		{"the CEO sets the shares", ceoScope, "shares", armFinance, true},
		{"a head of Finance does not", headScope(armFinance), "shares", armFinance, false},
		{"not from Sales", ceoScope, "shares", armSales, false},
		{"not from the corporation page", ceoScope, "shares", "", false},
		{"a head of Finance sends stock orders", headScope(armFinance), "stock", armFinance, sccBuilt},
		{"Sales does not", headScope(armSales), "stock", armSales, false},
	} {
		if got := manageFormFor(c.scope, c.form, c.arm) != nil; got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
	if !cmdHoldKinds[cmdKindShares] || cmdHoldKinds[cmdKindStock] {
		t.Errorf("Shares holds, a Stock order does not")
	}
}
