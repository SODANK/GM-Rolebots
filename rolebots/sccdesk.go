//go:build scc

package rolebots

// Bots at the Stock Exchange desk. A pilot reviews its portfolio only while docked at a
// station offering the Stock Exchange service (bit 256), as a player at the station desk
// does, and pays that desk's operator fee (evedb.SCCDeskOperator). Any bot docked at a
// desk for its own reasons reviews there when its review is due (sccDeskVisit, from the
// dock and the visit home); a trader whose review is overdue flies to one as a trade
// errand (sccDeskTrip, trade.exchange), and a Finance pilot carrying its corporation's
// orders (sccmandate.go) flies to the exchange office ahead of its plan (sccMandateDue). Makers, news reactions, member buys of their own corporation and a
// broke pilot's sale stay remote at the flat fee.

import (
	"context"
	"sort"
	"sync"
	"sync/atomic"

	evedb "gurimoon/db"
)

// sccBuilt is whether this build carries the exchange (false in scc_off.go).
const sccBuilt = true

const (
	// sccDeskStationsTTL is how long the list of exchange stations is kept.
	sccDeskStationsTTL = 3600
	// sccDeskTripMaxJumps is how far a trader flies to reach a desk.
	sccDeskTripMaxJumps = 8
	// sccDeskOverdue is how late a review must be, in review periods, before a trader
	// flies for it rather than waiting to pass a desk.
	sccDeskOverdue = 1.5
	// sccDeskTieStations is how many of the nearest desks are priced against each other.
	sccDeskTieStations = 4
)

var (
	sccDeskMu   sync.Mutex
	sccDeskMemo map[int64]int64 // stationID → solarSystemID
	sccDeskAt   int64

	sccDeskReviews atomic.Int64 // portfolio reviews run at a desk since boot
	sccDeskTrips   atomic.Int64 // trips planned to a desk since boot
)

// sccDeskStations is every station offering the exchange, memoised for an hour.
func (m *Mod) sccDeskStations(ctx context.Context) map[int64]int64 {
	now := clock.Unix()
	sccDeskMu.Lock()
	defer sccDeskMu.Unlock()
	if now-sccDeskAt < sccDeskStationsTTL && sccDeskMemo != nil {
		return sccDeskMemo
	}
	d, err := evedb.SCCDeskStations(ctx, m.db)
	if err != nil {
		return sccDeskMemo
	}
	sccDeskMemo, sccDeskAt = d, now
	return d
}

// sccDeskHere is who runs the desk at stationID and charID's fee there; false when the
// station has no exchange or its access rules turn the pilot away.
func (m *Mod) sccDeskHere(ctx context.Context, charID, stationID int64) (evedb.SCCOperator, bool) {
	if stationID == 0 {
		return evedb.SCCOperator{}, false
	}
	if _, ok := m.sccDeskStations(ctx)[stationID]; !ok {
		return evedb.SCCOperator{}, false
	}
	if why, err := evedb.SCCDeskRefusal(ctx, m.db, charID, stationID); err != nil || why != "" {
		return evedb.SCCOperator{}, false
	}
	return evedb.SCCDeskOperator(ctx, m.db, charID, stationID, m.sccRules(ctx).BrokerFee), true
}

// sccDeskVisit is a docked pilot's business at the desk where it stands: its
// corporation's orders if it carries them for this station, then its own review when one
// is due. It reports whether the pilot could use a desk here. A station action: it never
// moves the pilot or its state.
func (m *Mod) sccDeskVisit(ctx context.Context, b *botRun) bool {
	if b == nil || b.StationID == 0 || !m.sccBotsOn(ctx) {
		return false
	}
	if _, ok := m.sccDeskStations(ctx)[b.StationID]; !ok {
		return false
	}
	// Every dock comes through here: with no review due and no orders to place, the
	// desk's gate and fee are not worth reading.
	traits, _ := m.botTraits(ctx, b)
	period := sccInvestorFor(traits).ReviewHours * 3600
	now := clock.Unix()
	if float64(now-sccReviewSince(b.CharID, now, period)) < period && !m.sccMandateHere(ctx, b.CharID, b.StationID) {
		return true
	}
	desk, ok := m.sccDeskHere(ctx, b.CharID, b.StationID)
	if !ok {
		return false
	}
	m.sccRunMandate(ctx, b, desk)
	m.sccBotReview(ctx, b, desk)
	return true
}

// sccReviewSince is when the pilot last reviewed. A pilot the process has not seen review
// is given a staggered start inside one period, so a restart does not send every trader to
// a desk at once.
func sccReviewSince(charID, now int64, periodSec float64) int64 {
	seed := now - int64(sccRoll(charID, now/86400)*periodSec)
	v, _ := sccLastReview.LoadOrStore(charID, seed)
	return v.(int64)
}

// sccReviewLate is whether a review last run at `last` is overdue enough to fly for. Pure.
func sccReviewLate(last, now int64, reviewHours float64) bool {
	return float64(now-last) >= sccDeskOverdue*reviewHours*3600
}

// sccReviewOverdue is whether the pilot should make a trip to a desk for its own review:
// it is late, and it has a portfolio or the appetite for one.
func (m *Mod) sccReviewOverdue(ctx context.Context, b *botRun) bool {
	traits, _ := m.botTraits(ctx, b)
	inv := sccInvestorFor(traits)
	now := clock.Unix()
	if !sccReviewLate(sccReviewSince(b.CharID, now, inv.ReviewHours*3600), now, inv.ReviewHours) {
		return false
	}
	if inv.StockFrac > 0 {
		return true
	}
	// A pilot that keeps nothing in stocks goes only to look after what it has.
	if h, _ := evedb.SCCHoldings(ctx, m.db, b.CharID); len(h) > 0 {
		return true
	}
	open, _ := evedb.ListShareOrders(ctx, m.db, 0, b.CharID)
	return len(open) > 0
}

// sccDeskSite is one desk a trip could go to.
type sccDeskSite struct {
	StationID, SystemID int64
	Jumps               int
	Rate                float64
}

// sccNearestDesks orders reachable desks nearest first. Pure.
func sccNearestDesks(desks map[int64]int64, reach map[int64]int, skip int64) []sccDeskSite {
	var out []sccDeskSite
	for st, sys := range desks {
		if st == skip {
			continue
		}
		if j, ok := reach[sys]; ok {
			out = append(out, sccDeskSite{StationID: st, SystemID: sys, Jumps: j})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Jumps != out[j].Jumps {
			return out[i].Jumps < out[j].Jumps
		}
		return out[i].StationID < out[j].StationID
	})
	return out
}

// sccPickDesk takes the cheapest desk among the nearest that would serve the pilot: the
// first sccDeskTieStations usable sites at the nearest distance any is usable at. Pure:
// usable prices a site (ok false when it turns the pilot away).
func sccPickDesk(sites []sccDeskSite, usable func(sccDeskSite) (float64, bool)) (sccDeskSite, bool) {
	var best sccDeskSite
	found, priced := false, 0
	for _, s := range sites {
		if found && s.Jumps > best.Jumps {
			break
		}
		if priced >= sccDeskTieStations {
			break
		}
		rate, ok := usable(s)
		if !ok {
			continue
		}
		priced++
		s.Rate = rate
		if !found || s.Rate < best.Rate {
			best, found = s, true
		}
	}
	return best, found
}

// sccDeskTrip is the trader's exchange errand, asked by tradePlan before it looks for a
// run. A trader already at a desk does its business there and moves on. Otherwise it
// returns the station to fly to: its corporation's exchange office when it carries (or
// now takes) the corporation's orders, which only a Finance pilot does, else the nearest
// desk when its own review is overdue. 0 when there is no errand.
func (m *Mod) sccDeskTrip(ctx context.Context, b *botRun) (stationID, systemID int64, why string) {
	if b == nil || !m.sccBotsOn(ctx) {
		return 0, 0, ""
	}
	desks := m.sccDeskStations(ctx)
	if len(desks) == 0 {
		return 0, 0, ""
	}
	usableHere := false
	if _, here := desks[b.StationID]; here && b.StationID != 0 {
		usableHere = m.sccDeskVisit(ctx, b)
	}
	if md, ok := m.sccMandateFor(ctx, b); ok && md.StationID != b.StationID {
		if sys, ok := desks[md.StationID]; ok {
			return md.StationID, sys, "to place its corporation's orders at its exchange office"
		}
	}
	if usableHere || !m.sccReviewOverdue(ctx, b) {
		return 0, 0, ""
	}
	reach, err := m.systemsWithin(ctx, b.SystemID, rulesForBot(b), sccDeskTripMaxJumps)
	if err != nil {
		return 0, 0, ""
	}
	site, ok := sccPickDesk(sccNearestDesks(desks, reach, b.StationID), func(s sccDeskSite) (float64, bool) {
		if m.stationDockRefused(ctx, s.StationID, b.CharID) {
			return 0, false
		}
		why, err := evedb.SCCDeskRefusal(ctx, m.db, b.CharID, s.StationID)
		if err != nil || why != "" {
			return 0, false
		}
		return evedb.SCCDeskOperator(ctx, m.db, b.CharID, s.StationID, m.sccRules(ctx).BrokerFee).Rate, true
	})
	if !ok {
		return 0, 0, ""
	}
	return site.StationID, site.SystemID, "to review its portfolio"
}

// sccMandateDue is plan()'s pre-emption for the corporation's Stock Exchange orders: a Finance
// pilot carrying them, or taking them now, flies to the exchange office; one docked there already
// places them on the spot. Everybody outside Finance pays a map read.
func (m *Mod) sccMandateDue(ctx context.Context, b *botRun) (bool, error) {
	if b == nil || b.State == nil || !sccMandateCarrier(b.CharID, b.CorpID) || !m.sccBotsOn(ctx) {
		return false, nil
	}
	md, ok := m.sccMandateFor(ctx, b)
	if !ok {
		return false, nil
	}
	if md.StationID == b.StationID {
		m.sccDeskVisit(ctx, b)
		return false, nil
	}
	sys, ok := m.sccDeskStations(ctx)[md.StationID]
	if !ok {
		return false, nil
	}
	st := b.State
	st.Activity = ActTrade
	st.Data = idleData(st.Data)
	m.logBot(b.CharID, logInfo, "corp", "heading for the Stock Exchange at %s with the corporation's orders",
		m.stationLabel(ctx, md.StationID))
	sccNoteDeskTrip()
	return true, m.beginTravel(ctx, b, sys, md.StationID, string(TaskTradeExchange))
}

// sccNoteDeskTrip counts a trip planned to a desk, for the admin page.
func sccNoteDeskTrip() { sccDeskTrips.Add(1) }

// sccDeskExchange is the trade.exchange phase: the trader has docked at the desk it flew
// to. The dock already ran the visit (travelDockStep); running it again is cheap and
// covers a trip that began at the door.
func (m *Mod) sccDeskExchange(ctx context.Context, b *botRun) {
	m.sccDeskVisit(ctx, b)
}
