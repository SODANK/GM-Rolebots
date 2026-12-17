package rolebots

import (
	"context"
	"fmt"
	"math"
	"math/rand"
	"sort"
	"strings"
	"time"
)

// The fleet watch: every corporation with the pilots for it keeps a fleet out.
//
// The formation sweep (gangform.go) draws idle commanders from the whole shard, so any one
// corporation waits for its number to come up, and a refused commander ends its turn. The watch
// asks the question from the corporation's side instead: each one owes up to two duties, a mining
// op and a Security fleet (a patrol, hunt, roam or raid, as its doctrine flies), and a duty with no
// fleet standing is dark. After each sweep the dark duties are worked, the longest untried first, and
// for each a few of the corporation's own free pilots are tried as commander until one sails: its
// seated commanders first, then the duty's division, then anybody free.
//
// It covers bot CEOs, NPC corporations and human chairs alike. Under a human chair the division
// needs no bot head: a standing patrol or mining op is what members do between orders, it follows
// whatever the chair's standing order says, and a chair's fleet order that is waiting for a
// commander has the pilots first.
//
// No corporation is emptied by it: its fleets together may hold dialFleetShare percent of the
// members it has online (fleetCrewRoom). The sweep's own fleets are held to the same share. A
// chair's order and a call to arms are not.

const (
	// fleetWatchSpend is when a pass stops starting formations, a tenth of the sweep's five
	// minutes: a try costs about a third of a second whether a fleet sails or not, and duties no
	// commander can fill would otherwise be tried without end. The timeout behind it only ends one
	// that hangs.
	fleetWatchSpend   = 30 * time.Second
	fleetWatchTimeout = 90 * time.Second
	// fleetWatchFormMax bounds the fleets one pass raises, fleetWatchTries the commanders tried
	// for one duty before the next corporation gets its turn.
	fleetWatchFormMax = 20
	fleetWatchTries   = 4
	// fleetWatchMinOnline is the smallest online roster that owes a fleet.
	fleetWatchMinOnline = 4
	// fleetWatchPilotHold is how long a commander turned down for its own ship or fit is passed
	// over, fleetWatchDutyHold how long a duty waits when the corporation could not crew it.
	fleetWatchPilotHold = 20 * 60
	fleetWatchDutyHold  = 10 * 60
)

var (
	dialFleetWatch = &pvpDial{key: "rolebots.gang.watch", def: 1, lo: 0, hi: 1, step: 1,
		label: "Fleet watch: every corporation keeps a mining op and a Security fleet out (1 = on, 0 = off)"}
	dialFleetShare = &pvpDial{key: "rolebots.gang.rosterSharePct", def: 40, lo: 5, hi: 100, step: 5,
		label: "Share of a corporation's online members its own fleets may hold at once (%)"}
)

// fleetWatchDials is every dial in this file, appended to pvpDials() for the loader.
func fleetWatchDials() []*pvpDial { return []*pvpDial{dialFleetWatch, dialFleetShare} }

// fleetDuty is a kind of fleet a corporation keeps standing.
type fleetDuty string

const (
	dutyMining   fleetDuty = "mining"
	dutySecurity fleetDuty = "security"
)

var fleetDuties = []fleetDuty{dutyMining, dutySecurity}

// dutyOf is the duty a fleet activity answers, "" for none. Pure.
func dutyOf(activity string) fleetDuty {
	switch armOfSeatActivity(activity) {
	case armMining:
		return dutyMining
	case armSecurity:
		return dutySecurity
	}
	return ""
}

// floor is the smallest fleet worth raising for the duty.
func (d fleetDuty) floor() int {
	if d == dutyMining {
		return formFloor(ActMining, false)
	}
	return formFloor(ActSecurity, false)
}

// fleetStands reports whether a fleet still answers its duty: one winding down or past its time is
// on its way home, and the next may already muster. Nor does one with nobody online (crewed): its
// members logged off, or a restart left its row behind, and it flies nothing until they are back. Pure.
func fleetStands(opPhase string, expiresAt, now int64, crewed bool) bool {
	return crewed && opPhase != gangOpWindDown && (expiresAt <= 0 || expiresAt > now)
}

// fleetCrewRoom is how many more members a corporation may put in fleets. Pure.
func fleetCrewRoom(online, committed int, pct float64) int {
	if online < fleetWatchMinOnline {
		return 0
	}
	return max(0, int(math.Ceil(float64(online)*pct/100))-committed)
}

// dutyCrew is the crew one dark duty may take of the room: all of it, less what the other dark duty
// needs to sail at all when there is enough for both. 0 when the room is under the duty's floor. Pure.
func dutyCrew(room, floor, otherFloor int) int {
	if room < floor {
		return 0
	}
	if room-otherFloor >= floor {
		return room - otherFloor
	}
	return room
}

// ── the roster ──────────────────────────────────────────────────────────────

// fleetPilot is an online member free to command: enabled, not halted and in no fleet.
type fleetPilot struct {
	charID int64
	seat   string // the activity it holds a commander's seat for, "" for none
	arm    corpArm
}

// fleetCorp is one corporation as a formation pass sees it.
type fleetCorp struct {
	corpID    int64
	online    int
	committed int // online members in any fleet
	free      []fleetPilot
	owes      map[fleetDuty]bool
	stands    map[fleetDuty]bool
}

// room is how many more of its members the corporation may put in fleets.
func (c *fleetCorp) room() int { return fleetCrewRoom(c.online, c.committed, dialFleetShare.Get()) }

// dark reports whether the corporation owes the duty and has no fleet on it.
func (c *fleetCorp) dark(d fleetDuty) bool { return c.owes[d] && !c.stands[d] }

// crewFor is the crew a fleet for a dark duty may have.
func (c *fleetCorp) crewFor(d fleetDuty) int {
	other := 0
	for _, o := range fleetDuties {
		if o != d && c.dark(o) {
			other = o.floor()
		}
	}
	return dutyCrew(c.room(), d.floor(), other)
}

// fleetRoster is every corporation with pilots online, read once per pass.
type fleetRoster struct {
	corps  map[int64]*fleetCorp
	corpOf map[int64]int64 // online member -> corporation
}

func (r *fleetRoster) corp(id int64) *fleetCorp {
	if r == nil {
		return nil
	}
	return r.corps[id]
}

// take counts pilots as in a fleet, so later formations of the pass see them gone.
func (r *fleetRoster) take(ids []int64) {
	for _, id := range ids {
		c := r.corp(r.corpOf[id])
		if c == nil {
			continue
		}
		c.committed++
		for i, p := range c.free {
			if p.charID == id {
				c.free = append(c.free[:i], c.free[i+1:]...)
				break
			}
		}
	}
}

// loadFleetRoster reads who is online, who is in a fleet and which duties have one out.
func (m *Mod) loadFleetRoster(ctx context.Context) (*fleetRoster, error) {
	r := &fleetRoster{corps: map[int64]*fleetCorp{}, corpOf: map[int64]int64{}}
	corp := func(id int64) *fleetCorp {
		c := r.corps[id]
		if c == nil {
			c = &fleetCorp{corpID: id, owes: map[fleetDuty]bool{}, stands: map[fleetDuty]bool{}}
			r.corps[id] = c
		}
		return c
	}
	rows, err := m.db.QueryContext(ctx, `
		SELECT b.characterID, c.corporationID, COALESCE(k.activity, ''), COALESCE(s.halted, 0),
		       EXISTS (SELECT 1 FROM rolebot_gang_members gm WHERE gm.characterID = b.characterID)
		  FROM rolebot_characters b
		  JOIN character_ c ON c.characterID = b.characterID
		  LEFT JOIN rolebot_corp_ranks k ON k.characterID = b.characterID AND k.corporationID = c.corporationID
		  LEFT JOIN rolebot_state s ON s.characterID = b.characterID
		 WHERE b.enabled = 1 AND c.corporationID <> 0`)
	if err != nil {
		return nil, fmt.Errorf("loadFleetRoster: %w", err)
	}
	for rows.Next() {
		var p fleetPilot
		var corpID int64
		var halted, inFleet bool
		if rows.Scan(&p.charID, &corpID, &p.seat, &halted, &inFleet) != nil {
			continue
		}
		if s, ok := armOf(p.charID, corpID); ok {
			p.arm = s.Arm
		}
		// A duty is owed by the whole roster: a division or a commander's seat that is asleep now is
		// still the corporation's work.
		c := corp(corpID)
		for _, a := range []corpArm{armOfSeatActivity(p.seat), p.arm} {
			switch a {
			case armMining:
				c.owes[dutyMining] = true
			case armSecurity:
				c.owes[dutySecurity] = true
			}
		}
		if popIsOffline(p.charID) {
			continue
		}
		c.online++
		r.corpOf[p.charID] = corpID
		switch {
		case inFleet:
			c.committed++
		case !halted && !tzShortHours(p.charID):
			c.free = append(c.free, p)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("loadFleetRoster: %w", err)
	}

	crewed, err := m.crewedFleets(ctx)
	if err != nil {
		return nil, fmt.Errorf("loadFleetRoster crews: %w", err)
	}
	now := clock.Unix()
	grows, err := m.db.QueryContext(ctx, `
		SELECT gangID, corpID, activity, expiresAt, COALESCE(JSON_UNQUOTE(JSON_EXTRACT(NULLIF(state, ''), '$.opPhase')), '')
		  FROM rolebot_gangs WHERE enabled = 1 AND corpID <> 0`)
	if err != nil {
		return nil, fmt.Errorf("loadFleetRoster fleets: %w", err)
	}
	defer grows.Close()
	for grows.Next() {
		var gangID, corpID, expires int64
		var activity, phase string
		if grows.Scan(&gangID, &corpID, &activity, &expires, &phase) != nil {
			continue
		}
		if c := r.corps[corpID]; c != nil && fleetStands(phase, expires, now, crewed[gangID]) {
			c.stands[dutyOf(activity)] = true
		}
	}
	return r, grows.Err()
}

// crewedFleets is every fleet with at least one member online.
func (m *Mod) crewedFleets(ctx context.Context) (map[int64]bool, error) {
	rows, err := m.db.QueryContext(ctx, `SELECT gangID, characterID FROM rolebot_gang_members`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]bool{}
	for rows.Next() {
		var gangID, charID int64
		if rows.Scan(&gangID, &charID) == nil && !popIsOffline(charID) {
			out[gangID] = true
		}
	}
	return out, rows.Err()
}

// fleetCrewOf is everybody in the fleet a commander has just taken out.
func (m *Mod) fleetCrewOf(ctx context.Context, leaderID int64) []int64 {
	rows, err := m.db.QueryContext(ctx, `
		SELECT x.characterID FROM rolebot_gang_members gm
		  JOIN rolebot_gang_members x ON x.gangID = gm.gangID
		 WHERE gm.characterID = ?`, leaderID)
	if err != nil {
		return []int64{leaderID}
	}
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var id int64
		if rows.Scan(&id) == nil {
			out = append(out, id)
		}
	}
	return out
}

// ── the pass ────────────────────────────────────────────────────────────────

type dutyKey struct {
	corpID int64
	duty   fleetDuty
}

type pilotDuty struct {
	charID int64
	duty   fleetDuty
}

var (
	// The watch's memory, touched only by the sweep's goroutine (gangFormBusy). A restart forgetting
	// it costs a few repeated tries.
	watchTriedAt   = map[dutyKey]int64{}   // last time the duty was worked
	watchDarkSince = map[dutyKey]int64{}   // first pass that saw it dark
	watchDutyHold  = map[dutyKey]int64{}   // not worked before this
	watchPilotHold = map[pilotDuty]int64{} // not tried as commander before this
)

// runFleetWatch is the watch's turn after the sweep, on the sweep's goroutine: the two never form at
// once, so neither works from a count of pilots the other is changing.
func (m *Mod) runFleetWatch() {
	if dialFleetWatch.Get() < 0.5 {
		return
	}
	defer loopSpan("rolebot-fleet-watch")()
	ctx, cancel := context.WithTimeout(context.Background(), fleetWatchTimeout)
	defer cancel()
	m.fleetWatchPass(ctx)
}

// darkDuty is one duty the pass may work.
type darkDuty struct {
	corp *fleetCorp
	duty fleetDuty
}

// sortDarkDuties orders the work: the duty untried longest first, then the one dark longest. Pure.
func sortDarkDuties(due []darkDuty, tried, since map[dutyKey]int64) {
	sort.SliceStable(due, func(i, j int) bool {
		a, b := dutyKey{due[i].corp.corpID, due[i].duty}, dutyKey{due[j].corp.corpID, due[j].duty}
		if tried[a] != tried[b] {
			return tried[a] < tried[b]
		}
		return since[a] < since[b]
	})
}

// commandersFor is the free pilots to try for a duty, best claim first: its seated commanders, its
// division, then anybody whose own seat or division is not the other duty's. Order inside a group is
// the caller's. Pure.
func commandersFor(free []fleetPilot, duty fleetDuty, held func(int64) bool) []fleetPilot {
	arm := armSecurity
	if duty == dutyMining {
		arm = armMining
	}
	var groups [3][]fleetPilot
	for _, p := range free {
		if held(p.charID) {
			continue
		}
		seatDuty := dutyOf(p.seat)
		switch {
		case seatDuty == duty:
			groups[0] = append(groups[0], p)
		case seatDuty != "":
		case p.arm == arm:
			groups[1] = append(groups[1], p)
		case p.arm != armMining && p.arm != armSecurity:
			groups[2] = append(groups[2], p)
		}
	}
	return append(append(groups[0], groups[1]...), groups[2]...)
}

// watchActivity is what a commander's fleet flies for a duty: its seat's activity, else what the
// corporation's doctrine sends its guns out to do. Pure given roll.
func watchActivity(p fleetPilot, duty fleetDuty, doctrine Doctrine, roll func(int) int) string {
	if duty == dutyMining {
		return ActMining
	}
	if dutyOf(p.seat) == dutySecurity {
		return p.seat
	}
	switch doctrine {
	case DoctrinePredation, DoctrineMercenary:
		return ActCombat
	case DoctrineSecurity:
		if roll(2) == 0 {
			return ActCombat
		}
	}
	return ActSecurity
}

// pendingFleetOrders is the duties a chair's fleet order is still looking for a commander for: the
// order has the pilots first.
func (m *Mod) pendingFleetOrders(ctx context.Context) (map[dutyKey]bool, error) {
	rows, err := m.db.QueryContext(ctx, `
		SELECT `+cmdCols+` FROM rolebot_corp_commands WHERE status = ? AND kind = ?`, cmdPending, cmdKindFleet)
	if err != nil {
		return nil, fmt.Errorf("pendingFleetOrders: %w", err)
	}
	defer rows.Close()
	out := map[dutyKey]bool{}
	for rows.Next() {
		c, err := scanCommand(rows)
		if err != nil {
			continue
		}
		if p, ok := c.fleet(); ok {
			out[dutyKey{c.CorpID, dutyOf(p.Activity)}] = true
		}
	}
	return out, rows.Err()
}

// fleetWatchPass raises fleets for the dark duties. Runs on the sweep's goroutine only.
func (m *Mod) fleetWatchPass(ctx context.Context) {
	start, now := time.Now(), clock.Unix()
	forms := fleetWatchFormMax
	if MaxGangs() > 0 {
		total, err := countGangs(ctx, m.db)
		if err != nil {
			rlogf("rolebots: fleet watch: %v", err)
			return
		}
		forms = min(forms, MaxGangs()-total)
	}
	roster, err := m.loadFleetRoster(ctx)
	if err != nil {
		rlogf("rolebots: fleet watch: %v", err)
		return
	}
	ordered, err := m.pendingFleetOrders(ctx)
	if err != nil {
		rlogf("rolebots: fleet watch: %v", err)
		return
	}
	sweepWatchMemory(roster, now)
	// A person's corporation with no divisions and no seated commanders still owes what its tags say
	// it is for.
	for _, corpID := range humanChairCorpIDs() {
		c := roster.corp(corpID)
		if c == nil || len(c.owes) > 0 {
			continue
		}
		facts, err := getAnyCorpFacts(ctx, m.db, corpID)
		if err != nil || facts == nil {
			continue
		}
		for _, act := range corpFleetActivities(facts.Policy) {
			c.owes[dutyOf(act)] = true
		}
	}

	var due []darkDuty
	owed, standing := 0, 0
	for _, c := range roster.corps {
		if c.online < fleetWatchMinOnline {
			continue
		}
		for _, d := range fleetDuties {
			if !c.owes[d] {
				continue
			}
			owed++
			k := dutyKey{c.corpID, d}
			if c.stands[d] {
				standing++
				delete(watchDarkSince, k)
				continue
			}
			if watchDarkSince[k] == 0 {
				watchDarkSince[k] = now
			}
			if !ordered[k] && watchDutyHold[k] <= now {
				due = append(due, darkDuty{c, d})
			}
		}
	}
	rand.Shuffle(len(due), func(i, j int) { due[i], due[j] = due[j], due[i] })
	sortDarkDuties(due, watchTriedAt, watchDarkSince)

	tally := formTally{}
	formed, worked := 0, 0
	for _, d := range due {
		if formed >= forms || ctx.Err() != nil || time.Since(start) > fleetWatchSpend {
			break
		}
		crew := d.corp.crewFor(d.duty)
		if crew == 0 || len(d.corp.free) == 0 {
			continue // its members are out already, or too few are on
		}
		worked++
		if m.watchDuty(ctx, roster, d, crew, &tally) {
			formed++
		}
	}
	if worked > 0 {
		m.logBot(tally.reporter, logInfo, "gang", "fleet watch: %d of %d corporation duties had a fleet out; "+
			"worked %d of %d dark, formed %s; refused %s",
			standing, owed, worked, len(due), tallyList(tally.formed), tallyList(tally.refused))
	}
}

// watchDuty tries a few commanders for one dark duty and reports whether a fleet sailed.
func (m *Mod) watchDuty(ctx context.Context, roster *fleetRoster, d darkDuty, crew int, tally *formTally) bool {
	corpID, now := d.corp.corpID, clock.Unix()
	k := dutyKey{corpID, d.duty}
	watchTriedAt[k] = now
	if d.duty == dutySecurity {
		// A siege takes the whole wing (siegefleet.go): no patrol is raised out from under it.
		if sysID, _ := m.siegeOrderFor(ctx, corpID); sysID != 0 {
			watchDutyHold[k] = now + fleetWatchDutyHold
			return false
		}
	}
	free := append([]fleetPilot(nil), d.corp.free...)
	rand.Shuffle(len(free), func(i, j int) { free[i], free[j] = free[j], free[i] })
	cands := commandersFor(free, d.duty, func(id int64) bool { return watchPilotHold[pilotDuty{id, d.duty}] > now })
	doctrine := m.corpDoctrineFor(ctx, corpID)
	tries := 0
	for _, p := range cands {
		if tries >= fleetWatchTries || ctx.Err() != nil {
			return false
		}
		if !m.botFlown(p.charID) {
			continue
		}
		tries++
		seat := fcSeat{corpID: corpID, charID: p.charID, maxCrew: crew,
			activity: watchActivity(p, d.duty, doctrine, rand.Intn)}
		ok, why, err := m.formFleetAround(ctx, seat, nil)
		switch {
		case err != nil:
			m.logBot(p.charID, logError, "gang", "forming a fleet: %v", err)
			watchPilotHold[pilotDuty{p.charID, d.duty}] = now + fleetWatchPilotHold
		case ok:
			tally.form(seat)
			d.corp.stands[d.duty] = true
			roster.take(m.fleetCrewOf(ctx, p.charID))
			delete(watchDarkSince, k)
			return true
		default:
			short, _, _ := strings.Cut(why, " (")
			tally.refuse(seat, short)
			if !commanderRefusal(why) {
				// Short of crew, no hauler, a back-off: the next commander would hear the same.
				watchDutyHold[k] = now + fleetWatchDutyHold
				return false
			}
			watchPilotHold[pilotDuty{p.charID, d.duty}] = now + fleetWatchPilotHold
		}
	}
	return false
}

// sweepWatchMemory drops lapsed holds and what is remembered of corporations that are gone.
func sweepWatchMemory(r *fleetRoster, now int64) {
	for k, until := range watchPilotHold {
		if until <= now {
			delete(watchPilotHold, k)
		}
	}
	for k, until := range watchDutyHold {
		if until <= now {
			delete(watchDutyHold, k)
		}
	}
	for _, mm := range []map[dutyKey]int64{watchTriedAt, watchDarkSince} {
		for k := range mm {
			if r.corps[k.corpID] == nil {
				delete(mm, k)
			}
		}
	}
}
