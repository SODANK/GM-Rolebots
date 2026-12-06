//go:build scc

package rolebots

// Exchange offices: an office a corporation keeps at a station with a Stock Exchange.
// A listed corporation runs its treasury's offering and buy-back only while it holds one
// (sccTreasury), and a trade corporation invests through one (sccmandate.go), so both
// keep one: the estate power rents it beside the trading posts (corptradepost.go), at the
// busiest exchange within reach of the headquarters. Rent goes through ceoTryRentOffice.

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"sync"

	evedb "gurimoon/db"
)

const (
	// exchangeOfficeEverySec is how often a corporation may open an exchange office.
	exchangeOfficeEverySec = 2 * 24 * 3600
	// exchangeOfficeRetrySec is how long a hunt that found nowhere to rent waits.
	exchangeOfficeRetrySec = 6 * 3600
	// exchangeOfficeTries is how many of the best exchanges a hunt tries.
	exchangeOfficeTries = 12
	// exchangeOfficeMaxFee is the dearest desk, in multiples of the base broker fee, a
	// CEO will set up at.
	exchangeOfficeMaxFee = 2.0
	// sccTreasuryGatedLogSec is how often a gated treasury is noted on the CEO's log.
	sccTreasuryGatedLogSec = 86400
)

var (
	// exchangeOfficeTryAt holds the time of the last hunt per corporation that found
	// nothing. In memory only.
	exchangeOfficeTryAt sync.Map // corpID → unix seconds
	// sccTreasuryGatedAt holds when a listed corporation's treasury was last noted as
	// waiting for an exchange office. In memory only.
	sccTreasuryGatedAt sync.Map // corpID → unix seconds
)

func init() {
	registerCorpForget("exchangeOfficeTryAt", func(id int64) { exchangeOfficeTryAt.Delete(id) })
	registerCorpForget("sccTreasuryGatedAt", func(id int64) { sccTreasuryGatedAt.Delete(id) })
}

// corpExchangeOffice is the corporation's office at a Stock Exchange station: the
// headquarters' when it is one, else the lowest station ID. 0 when it has none.
func (m *Mod) corpExchangeOffice(ctx context.Context, corpID int64) int64 {
	desks := m.sccDeskStations(ctx)
	if len(desks) == 0 {
		return 0
	}
	stations, err := int64Column(ctx, m, `SELECT stationID FROM crpoffices WHERE corporationID = ? ORDER BY stationID`, corpID)
	if err != nil {
		return 0
	}
	var hq int64
	_ = m.db.QueryRowContext(ctx, `SELECT COALESCE(stationID, 0) FROM corporation WHERE corporationID = ?`, corpID).Scan(&hq)
	return pickExchangeOffice(stations, desks, hq)
}

// pickExchangeOffice chooses among a corporation's office stations the one at an exchange:
// the headquarters first, else the first in order. Pure.
func pickExchangeOffice(offices []int64, desks map[int64]int64, hq int64) int64 {
	var first int64
	for _, s := range offices {
		if _, ok := desks[s]; !ok {
			continue
		}
		if s == hq {
			return s
		}
		if first == 0 {
			first = s
		}
	}
	return first
}

// exchangeOfficeSite is one exchange station an office could open at.
type exchangeOfficeSite struct {
	StationID int64
	SystemID  int64
	Liquidity float64 // decayed ISK traded in the system (liquidity.go)
	Security  float64
	FromHQ    int
}

// rankExchangeOfficeSites keeps the exchanges in reach of the headquarters at or above
// the security floor, busiest system first, then nearest. Pure.
func rankExchangeOfficeSites(sites []exchangeOfficeSite, secFloor float64, maxJumps int) []exchangeOfficeSite {
	var out []exchangeOfficeSite
	for _, s := range sites {
		if s.FromHQ < 0 || s.FromHQ > maxJumps || s.Security < secFloor {
			continue
		}
		out = append(out, s)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Liquidity != out[j].Liquidity {
			return out[i].Liquidity > out[j].Liquidity
		}
		if out[i].FromHQ != out[j].FromHQ {
			return out[i].FromHQ < out[j].FromHQ
		}
		return out[i].StationID < out[j].StationID
	})
	return out
}

// ceoExchangeOffice is the estate power's exchange-office step: a listed or trade-tagged
// corporation with no office at a Stock Exchange rents one. It reports whether it did.
func (m *Mod) ceoExchangeOffice(ctx context.Context, c *corpCEO, facts *CorpFacts, ch Charter, hq int64) (bool, error) {
	if facts == nil || hq == 0 || !m.sccBotsOn(ctx) {
		return false, nil
	}
	_, listed := m.sccListed(ctx, c.CorpID)
	if !listed && !tradeDeskTagged(facts.Policy.Tags) {
		return false, nil
	}
	if m.corpExchangeOffice(ctx, c.CorpID) != 0 {
		return false, nil
	}
	now := clock.Unix()
	if now-m.lastCEOActionAt(ctx, c.CorpID, "exchangeoffice") < exchangeOfficeEverySec {
		return false, nil
	}
	if v, ok := exchangeOfficeTryAt.Load(c.CorpID); ok && now-v.(int64) < exchangeOfficeRetrySec {
		return false, nil
	}
	fromHQ, err := m.corpJumpMap(ctx, m.stationSystemID(ctx, hq))
	if err != nil {
		return false, err
	}
	u, err := m.universe(ctx)
	if err != nil {
		return false, err
	}
	liq := m.liquidity(ctx).System
	var sites []exchangeOfficeSite
	for st, sys := range m.sccDeskStations(ctx) {
		d, ok := fromHQ[sys]
		if !ok {
			continue
		}
		sites = append(sites, exchangeOfficeSite{StationID: st, SystemID: sys, Liquidity: liq[sys],
			Security: u.meta[sys].Security, FromHQ: d})
	}
	ranked := rankExchangeOfficeSites(sites, ch.HQSecFloor, tradePostMaxJumps)
	if len(ranked) > exchangeOfficeTries {
		ranked = ranked[:exchangeOfficeTries]
	}
	base := m.sccRules(ctx).BrokerFee
	for _, s := range ranked {
		// The CEO trades the treasury under the desk's rules too: an owner that turns it
		// away, or would charge it a punishing fee, is no place for the office.
		if why, err := evedb.SCCDeskRefusal(ctx, m.db, c.CharID, s.StationID); err != nil || why != "" {
			continue
		}
		op := evedb.SCCDeskOperator(ctx, m.db, c.CharID, s.StationID, base)
		if base > 0 && op.Rate > exchangeOfficeMaxFee*base {
			continue
		}
		at := estateCandidate{StationID: s.StationID, Name: stationNameOf(ctx, m, s.StationID),
			RegionID: u.meta[s.SystemID].RegionID, Security: s.Security}
		why := fmt.Sprintf("an exchange office — the Stock Exchange there charges it %.2f%%, %d jump(s) from the headquarters",
			op.Rate*100, s.FromHQ)
		// A listed corporation's treasury cannot trade without it: essential, as the first
		// office is. A trade corporation's is a want.
		rented, err := m.ceoTryRentOffice(ctx, c, facts, ch, at, false, listed, why)
		if errors.Is(err, evedb.ErrNoFreeOffices) {
			continue
		}
		if err != nil {
			return false, err
		}
		if !rented {
			exchangeOfficeTryAt.Store(c.CorpID, now)
			return false, nil
		}
		exchangeOfficeTryAt.Delete(c.CorpID)
		m.ceoLog(ctx, c, powerEstate, "exchangeoffice", at.StationID, 0,
			"opened an office at %s so the corporation can trade shares at its Stock Exchange", at.Name)
		return true, nil
	}
	exchangeOfficeTryAt.Store(c.CorpID, now)
	return false, nil
}

// sccTreasuryGated notes, once a day, that a listed corporation's treasury is waiting
// for an exchange office.
func (m *Mod) sccTreasuryGated(ctx context.Context, c *corpCEO) {
	now := clock.Unix()
	if v, ok := sccTreasuryGatedAt.Load(c.CorpID); ok && now-v.(int64) < sccTreasuryGatedLogSec {
		return
	}
	sccTreasuryGatedAt.Store(c.CorpID, now)
	m.ceoLog(ctx, c, powerShares, "scctreasurywait", 0, 0,
		"holds no office at a Stock Exchange; the treasury's offering and buy-back wait for one")
}

// sccExchangeOfficeCount is how many corporations hold an office at a Stock Exchange
// (the admin page).
func (m *Mod) sccExchangeOfficeCount(ctx context.Context) int {
	desks := m.sccDeskStations(ctx)
	if len(desks) == 0 {
		return 0
	}
	rows, err := m.db.QueryContext(ctx, `SELECT corporationID, stationID FROM crpoffices`)
	if err != nil {
		return 0
	}
	defer rows.Close()
	corps := map[int64]bool{}
	for rows.Next() {
		var corp, st int64
		if rows.Scan(&corp, &st) == nil {
			if _, ok := desks[st]; ok {
				corps[corp] = true
			}
		}
	}
	return len(corps)
}

// sccGatedCount is how many listed treasuries wait for an exchange office now.
func sccGatedCount() int {
	n := 0
	sccTreasuryGatedAt.Range(func(any, any) bool { n++; return true })
	return n
}
