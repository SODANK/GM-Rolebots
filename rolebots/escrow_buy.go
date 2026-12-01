package rolebots

// Bot escrow buying: integrated into existing procurement.
//
// Entry point: checkEscrowForBPO, called from industry BPO purchasing. Before buying a BPO from the market it
// checks whether this station's escrow board has a blueprint (usually a researcher's copy) worth taking
// instead. Ships are bought through escrow_ship.go. Both call db.ClaimEscrowMission, the same one-step TX
// players use.

import (
	"context"
	"fmt"
	"sync"
	"time"

	evedb "gurimoon/db"
)

// ── who is flying for which listing ─────────────────────────────────────────
// Every builder reads the same cached list of escrow prints (escrowBPOListings), so without a claim
// they all fly to the cheapest copy and all but one find it gone ("the escrowed blueprint it came for
// was gone again"). The claims board (claims.go claimedEscrows) carries each project's picked
// listings once its state is saved; escrowPrintHolds covers the moment between the pick and that save,
// since pilots plan on parallel workers (escrow_ship.go holds hull listings the same way), and keeps a listing already claimed or lost off the list
// until the listings snapshot catches up (markEscrowGone).

// escrowHoldTTL is how long a pick's hold stands: past the saveState that puts the pick on the claims
// board, and past the listings snapshot (tradeScanTTL) that would still offer a claimed listing.
const escrowHoldTTL = 10 * time.Minute

// escrowGoneHolder is the holder of a listing that was claimed or lost: nobody may pick it.
const escrowGoneHolder = -1

type escrowPrintHold struct {
	holder int64
	at     time.Time
}

var escrowPrintHolds = struct {
	mu sync.Mutex
	by map[int64]escrowPrintHold
}{by: map[int64]escrowPrintHold{}}

func init() {
	registerCharForget("escrowPrintHolds", releaseEscrowsOf)
	registerSweep("escrowPrintHolds", sweepEscrowHolds)
}

// holdEscrow takes listing id for holder. False when a fresh hold by someone else stands (or the
// listing is gone).
func holdEscrow(id, holder int64, now time.Time) bool {
	if id == 0 || holder == 0 {
		return false
	}
	escrowPrintHolds.mu.Lock()
	defer escrowPrintHolds.mu.Unlock()
	if h, ok := escrowPrintHolds.by[id]; ok && h.holder != holder && now.Sub(h.at) < escrowHoldTTL {
		return false
	}
	escrowPrintHolds.by[id] = escrowPrintHold{holder: holder, at: now}
	return true
}

// releaseEscrow drops holder's hold on id, if it is holder's.
func releaseEscrow(id, holder int64) {
	escrowPrintHolds.mu.Lock()
	defer escrowPrintHolds.mu.Unlock()
	if h, ok := escrowPrintHolds.by[id]; ok && h.holder == holder {
		delete(escrowPrintHolds.by, id)
	}
}

// markEscrowGone takes a listing off everyone's list after a claim on it, won or lost: either way it
// is no longer for sale. It survives releaseEscrowsOf and expires with the hold TTL.
func markEscrowGone(id int64, now time.Time) {
	if id == 0 {
		return
	}
	escrowPrintHolds.mu.Lock()
	escrowPrintHolds.by[id] = escrowPrintHold{holder: escrowGoneHolder, at: now}
	escrowPrintHolds.mu.Unlock()
}

// releaseEscrowsOf drops every hold of holder (a cleared project, a forgotten pilot).
func releaseEscrowsOf(holder int64) {
	escrowPrintHolds.mu.Lock()
	defer escrowPrintHolds.mu.Unlock()
	for id, h := range escrowPrintHolds.by {
		if h.holder == holder {
			delete(escrowPrintHolds.by, id)
		}
	}
}

func sweepEscrowHolds() {
	cut := clock.Now().Add(-escrowHoldTTL)
	escrowPrintHolds.mu.Lock()
	defer escrowPrintHolds.mu.Unlock()
	for id, h := range escrowPrintHolds.by {
		if h.at.Before(cut) {
			delete(escrowPrintHolds.by, id)
		}
	}
}

// heldEscrowsBy is every listing with a fresh hold by someone other than self (gone listings
// included), as of now.
func heldEscrowsBy(self int64, now time.Time) map[int64]bool {
	out := map[int64]bool{}
	escrowPrintHolds.mu.Lock()
	defer escrowPrintHolds.mu.Unlock()
	for id, h := range escrowPrintHolds.by {
		if h.holder != self && now.Sub(h.at) < escrowHoldTTL {
			out[id] = true
		}
	}
	return out
}

// takenEscrows is every listing self must not pick: on another pilot's project (claims board) or
// held by another pick, or claimed or lost already.
func (m *Mod) takenEscrows(ctx context.Context, self int64) map[int64]bool {
	out := heldEscrowsBy(self, clock.Now())
	for id := range m.claimedEscrows(ctx, self) {
		out[id] = true
	}
	return out
}

// ── BPO buying ──────────────────────────────────────────────────────────────

// checkEscrowForBPO looks for a blueprint of bpTypeID on escrow at the given station, a copy or an original,
// judged by the rules the planner's hunt uses (bestEscrowBPO) so the two agree on a print's worth. Returns
// the escrow listing's ID if one here is worth buying, or 0.
func (m *Mod) checkEscrowForBPO(ctx context.Context, b *botRun,
	bpTypeID int64, stationID int64) int64 {

	if !escrowBuyingEnabled(ctx, m.db) {
		return 0
	}
	sysID, err := evedb.GetSolarSystemForStation(ctx, m.db, stationID)
	if err != nil || sysID == 0 {
		return 0
	}
	want := 1
	if b.State != nil && b.State.Data.IndRuns > 0 {
		want = b.State.Data.IndRuns
	}
	es := m.bestEscrowBPO(ctx, b, bpTypeID, map[int64]int{sysID: 0}, nil, want)
	if es == nil || es.StationID != stationID {
		return 0
	}
	// A corporation purchase order takes a copy only when it says it may (a shipyard's hull order,
	// postLibraryPurchase). Every other order buys the library an original, which research needs.
	if es.Copy && b.State != nil && b.State.Data.IndCorpPO != 0 {
		if po, _ := m.openPOFor(ctx, b.CharID); po == nil || !po.AllowCopy {
			return 0
		}
	}
	return es.EscrowID
}

// claimEscrowListing claims an escrow listing for the bot.
func (m *Mod) claimEscrowListing(ctx context.Context, b *botRun, escrowID int64) error {
	corpID, _ := evedb.GetCharCorpID(ctx, m.db, b.CharID)
	_, err := evedb.ClaimEscrowMission(ctx, m.db, escrowID, b.CharID, corpID, b.StationID, true)
	markEscrowGone(escrowID, clock.Now())
	if err != nil {
		return fmt.Errorf("claim escrow %d: %w", escrowID, err)
	}
	m.logBot(b.CharID, logInfo, "escrow",
		"claimed escrow listing %d at %s", escrowID, m.stationLabel(ctx, b.StationID))
	return nil
}

// ── step function ───────────────────────────────────────────────────────────

// escrowBuyStep advances an escrow buy task. Like escrowListStep, the actual
// claim happens at the entry point; this is the dwell.
func (m *Mod) escrowBuyStep(ctx context.Context, b *botRun) (bool, error) {
	st := b.State
	st.Activity, st.Phase = "", string(TaskIdle)
	st.Data = idleData(st.Data)
	st.Data.LegEndsAt = clock.Unix() + m.stationDwell(b)
	return false, saveState(ctx, m.db, st)
}
