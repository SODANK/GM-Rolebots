//go:build !scc

package rolebots

// Without the SCC module there is no exchange. Every hook the rest of the bots call returns
// "not listed" or does nothing, so share business runs through the treasury desk
// (corpshares.go): issuing, member buys, divesting, selling when short of ISK and dividends.

import (
	"context"
	"strings"
)

// sccBuilt is whether this build carries the exchange (true in sccdesk.go).
const sccBuilt = false

// sccRow is the board row the desk paths read when a corporation is listed. Under the scc tag
// it is evedb.SCCBoardRow.
type sccRow struct {
	Ticker string
	Price  float64
}

func (m *Mod) startSCCBots(context.Context) {}

func (m *Mod) sccListed(context.Context, int64) (sccRow, bool) { return sccRow{}, false }

func (m *Mod) sccCEO(context.Context, *corpCEO, Charter) {}

func (m *Mod) sccChairTreasury(context.Context, shareDeskTerms) {}

func (m *Mod) sccBuyOwn(context.Context, *botRun, sccRow, float64) {}

func (m *Mod) sccSellHolding(context.Context, *botRun, sccRow, int64, bool) int64 { return 0 }

// The Stock Exchange desk (sccdesk.go): no desks, no trips.
func (m *Mod) sccDeskVisit(context.Context, *botRun) bool { return false }

func (m *Mod) sccDeskTrip(context.Context, *botRun) (int64, int64, string) { return 0, 0, "" }

func (m *Mod) sccDeskExchange(context.Context, *botRun) {}

func sccNoteDeskTrip() {}

func (m *Mod) sccMandateDue(context.Context, *botRun) (bool, error) { return false, nil }

// Exchange offices (corpexchangeoffice.go) and corporate holdings (sccmandate.go).
func (m *Mod) ceoExchangeOffice(context.Context, *corpCEO, *CorpFacts, Charter, int64) (bool, error) {
	return false, nil
}

func (m *Mod) sccPortfolioNAV(context.Context, int64) float64 { return 0 }

// The Finance page's Stock order (corpfinance_scc.go): never offered without the exchange.
func writeStockForm(*mgPage, *strings.Builder, corpArm) {}

func parseStockForm(*mgPage, corpArm, map[string]string) ([]corpCommand, string, string) {
	return no("There is no stock exchange.")
}

func (m *Mod) sccChairMandate(context.Context, int64, cmdStockPayload) (int64, string) {
	return 0, "there is no stock exchange"
}

func (m *Mod) sccMandateState(context.Context, int64) (string, string, int64, bool) {
	return "", "", 0, false
}

func (m *Mod) sccWithdrawMandate(context.Context, int64) string { return "" }
