package rolebots

// The war fund: an alliance raises a war before it declares it.
//
// The executor fronts an alliance war's fee and weekly bills (alliancewar.go), so without a fund the
// bloc could afford no more war than its executor alone. When the best war case clears the executor's
// WarAt but its chest cannot carry fee and runway, allianceWeighWars opens a fund
// (rolebot_alliance_warfund) for the shortfall, split into 'warfund' ledger rows payable to the executor
// by pilots among the bot members (sovPledgeShares: the executor and human-run members excepted). A
// member pays its row on its own think unless it is friendly with the target (it declines; a decline is
// not a refusal). The executor holds what came in under an 'allwarfund' commitment, declares once its
// chest and the fund together carry the war, and draws the fund down by the fee and each weekly bill
// before tithing the members for the rest. A fund that expires, loses its executor or its target, or
// outlives its war repays what is left to its payers pro rata.

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"

	evedb "gurimoon/db"
)

const (
	titheKindWarFund = "warfund" // rolebot_alliance_ledger.kind
	// titheStatusDeclined is a war fund share its member would not pay: it is friendly with the target.
	// Unlike a refusal, it never counts against the member.
	titheStatusDeclined = "declined"
	warFundCommit       = "allwarfund" // rolebot_corp_commit.refKind on the executor, refID = fundID

	warFundOpen     = "open"     // raising money
	warFundDeclared = "declared" // the war is declared; the fund pays its bills
	warFundExpired  = "expired"  // never raised in time; repaid
	warFundVoid     = "void"     // executor changed or target gone; repaid
	warFundClosed   = "closed"   // the war ended; what was left repaid

	// warFundTTLSec is how long a fund raises money before it lapses.
	warFundTTLSec = allianceWarRequestTTLSec
	// warFundMembersPerSlot is how many bot member corporations buy the alliance one war slot over the
	// executor's own MaxWars: a bloc carries more wars than one corporation.
	warFundMembersPerSlot = 3
)

// warFund is one rolebot_alliance_warfund row.
type warFund struct {
	ID, AllianceID, Executor, Target int64
	Need, Shortfall, Spent           float64
	Status                           string
	WarID, CreatedAt, ExpiresAt      int64
}

const warFundCols = `fundID, allianceID, executorCorpID, targetID, need, shortfall, spent, status, warID, createdAt, expiresAt`

func scanWarFund(sc interface{ Scan(...any) error }) (*warFund, error) {
	f := &warFund{}
	if err := sc.Scan(&f.ID, &f.AllianceID, &f.Executor, &f.Target, &f.Need, &f.Shortfall, &f.Spent,
		&f.Status, &f.WarID, &f.CreatedAt, &f.ExpiresAt); err != nil {
		return nil, err
	}
	return f, nil
}

// warFundsOf lists an alliance's funds in the given statuses.
func (m *Mod) warFundsOf(ctx context.Context, allianceID int64, statuses ...string) []*warFund {
	if len(statuses) == 0 {
		return nil
	}
	q := `SELECT ` + warFundCols + ` FROM rolebot_alliance_warfund WHERE allianceID = ? AND status IN (` +
		placeholders(len(statuses)) + `) ORDER BY fundID`
	args := []any{allianceID}
	for _, s := range statuses {
		args = append(args, s)
	}
	rows, err := m.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []*warFund
	for rows.Next() {
		if f, err := scanWarFund(rows); err == nil {
			out = append(out, f)
		}
	}
	return out
}

// warFundByID reads one fund; nil when there is none.
func (m *Mod) warFundByID(ctx context.Context, fundID int64) *warFund {
	f, err := scanWarFund(m.db.QueryRowContext(ctx, `SELECT `+warFundCols+` FROM rolebot_alliance_warfund WHERE fundID = ?`, fundID))
	if err != nil {
		if !errors.Is(err, sql.ErrNoRows) {
			rlogf("rolebots: war fund %d: %v", fundID, err)
		}
		return nil
	}
	return f
}

// warFundForWar is the declared fund paying a war's bills, nil with none.
func (m *Mod) warFundForWar(ctx context.Context, warID int64) *warFund {
	if warID == 0 {
		return nil
	}
	f, err := scanWarFund(m.db.QueryRowContext(ctx, `
		SELECT `+warFundCols+` FROM rolebot_alliance_warfund WHERE warID = ? AND status = ? LIMIT 1`, warID, warFundDeclared))
	if err != nil {
		return nil
	}
	return f
}

// warFundPaidIn is what the members have paid into a fund.
func (m *Mod) warFundPaidIn(ctx context.Context, fundID int64) float64 {
	var paid float64
	_ = m.db.QueryRowContext(ctx, `
		SELECT COALESCE(SUM(amount), 0) FROM rolebot_alliance_ledger
		 WHERE kind = ? AND refID = ? AND status IN (?, ?)`, titheKindWarFund, fundID, titheStatusPaid, titheStatusRepaid).Scan(&paid)
	return paid
}

// warFundBalance is what a fund still holds: paid in, less what the war has drawn. Pure.
func warFundBalance(paidIn, spent float64) float64 {
	return math.Max(0, paidIn-spent)
}

// warFundDrawOf is how much of a bill the fund covers, given what it holds. Pure.
func warFundDrawOf(balance, bill float64) float64 {
	return math.Max(0, math.Min(balance, bill))
}

// warFundShortfall is what the executor's chest and the fund already raised leave uncovered of a
// war's fee and runway, whole ISK, never below 0. Pure.
func warFundShortfall(fee, runway, chest, pledged float64) float64 {
	return math.Max(0, math.Ceil(fee+runway-math.Max(chest, 0)-math.Max(pledged, 0)))
}

// warFundSlots is the war slots an alliance carries over its executor's MaxWars: one per
// warFundMembersPerSlot bot members besides the executor. Pure.
func warFundSlots(botMembers int) int {
	if botMembers <= 1 {
		return 0
	}
	return (botMembers - 1) / warFundMembersPerSlot
}

// refreshWarFundCommit sets the executor's commitment to what the fund holds, so the money members paid
// in is not spent on anything else.
func (m *Mod) refreshWarFundCommit(ctx context.Context, f *warFund) {
	if f == nil {
		return
	}
	if f.Status != warFundOpen && f.Status != warFundDeclared {
		m.closeCommit(ctx, warFundCommit, f.ID)
		return
	}
	_ = m.openCommit(ctx, f.Executor, warFundCommit, f.ID, warFundBalance(m.warFundPaidIn(ctx, f.ID), f.Spent))
}

// warFundDraw takes up to amount from a declared fund toward a war's fee or bill and answers what it
// covered.
func (m *Mod) warFundDraw(ctx context.Context, f *warFund, amount float64) float64 {
	if f == nil || amount <= 0 {
		return 0
	}
	use := warFundDrawOf(warFundBalance(m.warFundPaidIn(ctx, f.ID), f.Spent), amount)
	if use <= 0 {
		return 0
	}
	f.Spent += use
	_, _ = m.db.ExecContext(ctx, `UPDATE rolebot_alliance_warfund SET spent = ? WHERE fundID = ?`, f.Spent, f.ID)
	m.refreshWarFundCommit(ctx, f)
	return use
}

// warFundsPledged is, per target, what the alliance's open funds have raised.
func (m *Mod) warFundsPledged(ctx context.Context, allianceID int64) (map[int64]float64, map[int64]*warFund) {
	pledged := map[int64]float64{}
	open := map[int64]*warFund{}
	for _, f := range m.warFundsOf(ctx, allianceID, warFundOpen) {
		open[f.Target] = f
		pledged[f.Target] += m.warFundPaidIn(ctx, f.ID)
	}
	return pledged, open
}

// openWarFund raises the shortfall of a war on target among the members. No fund opens when no bot
// member could pay a share.
func (m *Mod) openWarFund(ctx context.Context, c *corpCEO, seat *allianceSeat, members []allianceMemberFacts,
	target int64, need, shortfall float64, why string) error {
	shares := sovPledgeShares(members, c.CorpID, shortfall)
	if len(shares) == 0 {
		return nil
	}
	now := clock.Unix()
	res, err := m.db.ExecContext(ctx, `
		INSERT INTO rolebot_alliance_warfund
		  (allianceID, executorCorpID, targetID, need, shortfall, status, createdAt, expiresAt, note)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		seat.AllianceID, c.CorpID, target, need, shortfall, warFundOpen, now, now+warFundTTLSec, truncate(why, 255))
	if err != nil {
		return fmt.Errorf("openWarFund: %w", err)
	}
	fundID, _ := res.LastInsertId()
	name := ownerNameOf(ctx, m.db, target)
	if err := m.titheIssue(ctx, seat.AllianceID, c.CorpID, shares, titheKindWarFund, fundID, "war fund against "+name); err != nil {
		return err
	}
	line := fmt.Sprintf("opens a war fund against %s: %s of %s to raise among %d members — %s",
		name, iskString(shortfall), iskString(need), len(shares), why)
	m.ceoLog(ctx, c, powerAlliance, "warfund", target, shortfall, "%s", line)
	m.allianceBook(ctx, seat.AllianceID, c.CorpID, "warfund", target, shortfall, "%s %s", seat.Name, line)
	m.allianceBulletin(ctx, seat.AllianceID, c.CharID, fmt.Sprintf("%s: a war fund against %s", seat.Name, name),
		fmt.Sprintf("The members ask for war on %s, and the executor's chest cannot carry it alone. Each member corporation's share of %s is in the alliance ledger; the executor declares once the fund and its own chest cover the fee and %s of bills. A corporation friendly with %s may decline its share. What the war does not spend is repaid.",
			name, iskString(shortfall), iskString(need), name))
	return nil
}

// warFundDeclines reports whether a member declines its share of a fund: it holds the target (or the
// target alliance's executor) at its FriendAt line or better.
func (m *Mod) warFundDeclines(ctx context.Context, c *corpCEO, ch Charter, fundID int64) (bool, string) {
	f := m.warFundByID(ctx, fundID)
	if f == nil {
		return false, ""
	}
	to := f.Target
	if exec := m.allianceExecutor(ctx, f.Target); exec != 0 {
		to = exec
	}
	if v := relCorpStanding(c.CorpID, to); v >= ch.FriendAt {
		return true, fmt.Sprintf("we hold %s at %+.1f, a friend", ownerNameOf(ctx, m.db, f.Target), v)
	}
	return false, ""
}

// settleWarFunds closes what is finished: an open fund past expiry, one whose executor lost the seat or
// whose target is already fought, and a declared one whose war has ended. Each repays what it still holds.
func (m *Mod) settleWarFunds(ctx context.Context, c *corpCEO, seat *allianceSeat) {
	funds := m.warFundsOf(ctx, seat.AllianceID, warFundOpen, warFundDeclared)
	if len(funds) == 0 {
		return
	}
	now := clock.Unix()
	var busy map[int64]bool
	for _, f := range funds {
		name := ownerNameOf(ctx, m.db, f.Target)
		switch {
		case f.Executor != seat.ExecutorCorpID:
			m.closeWarFund(ctx, f, warFundVoid, "the executor seat changed hands")
		case f.Status == warFundOpen && now >= f.ExpiresAt:
			m.closeWarFund(ctx, f, warFundExpired, "the members did not raise it in time")
			m.allianceBook(ctx, f.AllianceID, f.Executor, "warfund", f.Target, 0,
				"the war fund against %s lapsed unraised; what came in is repaid", name)
		case f.Status == warFundOpen:
			if busy == nil {
				busy = m.warBusyOwners(ctx, c.CorpID)
			}
			if busy[f.Target] {
				m.closeWarFund(ctx, f, warFundVoid, "already at war with them")
			}
		case f.Status == warFundDeclared:
			if _, live := warActive(ctx, m.db, f.WarID); !live {
				m.closeWarFund(ctx, f, warFundClosed, "the war is over")
				m.allianceBook(ctx, f.AllianceID, f.Executor, "warfund", f.Target, f.Spent,
					"the war on %s is over; its fund spent %s and repays the rest", name, iskString(f.Spent))
			}
		}
	}
}

// closeWarFund ends a fund: unpaid shares void, the commitment closes and what the fund still holds goes
// back to its payers pro rata, as far as the executor can carry it.
func (m *Mod) closeWarFund(ctx context.Context, f *warFund, status, why string) {
	_, _ = m.db.ExecContext(ctx, `
		UPDATE rolebot_alliance_ledger SET status = ?, reason = LEFT(CONCAT(reason, ' — ', ?), 255)
		 WHERE kind = ? AND refID = ? AND status = ?`,
		titheStatusVoid, why, titheKindWarFund, f.ID, titheStatusPending)
	_, _ = m.db.ExecContext(ctx, `
		UPDATE rolebot_alliance_warfund SET status = ?, closedAt = ?, note = LEFT(CONCAT(note, ' — ', ?), 255)
		 WHERE fundID = ?`, status, clock.Unix(), why, f.ID)
	f.Status = status
	m.closeCommit(ctx, warFundCommit, f.ID)
	m.repayWarFund(ctx, f)
}

// warFundRepayShares splits what a fund still holds back over its payers, in proportion to what each
// paid, whole ISK. Pure.
func warFundRepayShares(paid map[int64]float64, left float64) map[int64]float64 {
	out := map[int64]float64{}
	var total float64
	for _, v := range paid {
		total += v
	}
	if total <= 0 || left <= 0 {
		return out
	}
	frac := math.Min(1, left/total)
	for id, v := range paid {
		if s := math.Floor(v * frac); s > 0 {
			out[id] = s
		}
	}
	return out
}

// repayWarFund returns what the fund still holds to its payers; a share the executor cannot cover today
// stays with it.
func (m *Mod) repayWarFund(ctx context.Context, f *warFund) {
	rows, err := m.db.QueryContext(ctx, `
		SELECT titheID, debtorCorpID, amount FROM rolebot_alliance_ledger
		 WHERE kind = ? AND refID = ? AND status = ?`, titheKindWarFund, f.ID, titheStatusPaid)
	if err != nil {
		return
	}
	paid := map[int64]float64{}
	ids := map[int64][]int64{}
	for rows.Next() {
		var id, debtor int64
		var amt float64
		if rows.Scan(&id, &debtor, &amt) == nil {
			paid[debtor] += amt
			ids[debtor] = append(ids[debtor], id)
		}
	}
	rows.Close()
	var total float64
	for _, v := range paid {
		total += v
	}
	back := warFundRepayShares(paid, warFundBalance(total, f.Spent))
	name := ownerNameOf(ctx, m.db, f.Target)
	for _, debtor := range allianceSortedIDs(back) {
		amt := back[debtor]
		reason := evedb.JournalReason("Alliance war fund repaid — " + name)
		if _, _, err := m.corpWithdraw(ctx, f.Executor, debtor, amt, reason); err != nil {
			continue
		}
		m.corpBook(ctx, f.Executor, lineTithe, -amt, debtor, reason)
		m.corpBook(ctx, debtor, lineTithe, amt, f.Executor, reason)
		m.allianceBook(ctx, f.AllianceID, f.Executor, "repaid", debtor, amt, "%s repaid %s %s from the war fund against %s",
			ownerNameOf(ctx, m.db, f.Executor), ownerNameOf(ctx, m.db, debtor), iskString(amt), name)
		for _, id := range ids[debtor] {
			_, _ = m.db.ExecContext(ctx, `UPDATE rolebot_alliance_ledger SET status = ? WHERE titheID = ?`, titheStatusRepaid, id)
		}
	}
}
