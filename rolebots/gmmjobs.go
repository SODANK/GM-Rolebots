//go:build gmmordu

package rolebots

// Freelance Job: the roster on the freelance board (modules/GMMordu-mod).
//
// The board credits a signed-on pilot from the core's world-event bus (worldevents.go). This lane
// signs working pilots on to open jobs their trade can actually work, leaves a job the moment it
// stops paying them, collects banked pay in one Collect-all, and steers the planners toward the
// work (the pulls), worth what the job still pays:
//
//   - destroy_npc (combat, security): only ground where the job's pirate faction spawns; the hunt
//     picks it (gmmCombatSite).
//   - mine (mining, ice, indmining): the belt search and the ice pick price its systems cheaper.
//   - sell_npc (mining, ice): only a pilot holding the job's ore at a station in its scope signs on;
//     the ore-bid gate counts the premium (gmmSellPremium) so the rock is sold, not refined.
//   - agent_mission (combat, security, out of a gang): only a pilot who may use one of the poster's
//     agents within mission reach; the agent pick prefers them and the mission tactic weighs more
//     (gmmMissionPull).
//   - destroy_capsuleer (combat, security, piracy): never against the pilot's own side; the
//     contract's targets become hunt marks (gmmHuntMarks) and roam ground (gmmRoamPull).
//
// A pilot leaves a job when: its trade no longer works it, the ground is out of reach, its
// personal cap is full, the roster's share of the quota is full (gmm.botQuotaShare), or it has
// been signed on gmmBotStaleSec without adding a unit. A stale leave keeps the pilot off that job
// for gmmBotSkipSec, so it does not sign straight back on (which would re-stamp acceptedAt).
// Logged-off pilots are left alone. Bot sign-ons per job are capped at what the roster share pays.

import (
	"context"
	"errors"
	"math"
	"math/rand"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	evedb "gurimoon/db"
)

const (
	gmmBotPassTicks  = 300      // 5 min
	gmmBotCollectMin = 250000.0 // ISK banked across jobs before a bot collects

	// Reach in jumps from the pilot. Beyond gmmSignOnJumps a job is not worth signing
	// on to; beyond gmmLeaveJumps it is let go. The gap stops a pilot on the edge from
	// signing on and off every pass.
	gmmSignOnJumps = 8
	gmmLeaveJumps  = 12

	// A job's pull on the planners: one jump per gmmPullISKPerJump the job still pays
	// this pilot, at most gmmPullMaxJumps. At the board's default 3M earn target a
	// fresh job is worth the full ten jumps.
	gmmPullISKPerJump = 300000.0
	gmmPullMaxJumps   = 10.0

	// gmmBotStaleSec is how long a pilot stays signed on without adding a unit before it lets
	// the job go; gmmBotSkipSec how long it then leaves that job alone.
	gmmBotStaleSec = 4 * 3600
	gmmBotSkipSec  = 24 * 3600
)

var gmmBotPassBusy atomic.Bool

// gmmMethodsFor is what a working activity can contribute to, best first.
func gmmMethodsFor(activity string) []string {
	switch activity {
	case ActMining, ActIce:
		return []string{evedb.GMMMine, evedb.GMMSellNPC}
	case ActIndMining:
		return []string{evedb.GMMMine} // the haul goes to the commander, never to a bid
	case ActCombat, ActSecurity:
		return []string{evedb.GMMDestroyNPC, evedb.GMMAgentMission, evedb.GMMDestroyCapsuleer}
	case ActPiracy:
		return []string{evedb.GMMDestroyCapsuleer}
	}
	return nil
}

func (m *Mod) startGMMJobs(_ context.Context) {
	m.registerPeriodic("rolebot-gmm-jobs", gmmBotPassTicks, func(uint64) bool {
		if !Master() || !gmmBotPassBusy.CompareAndSwap(false, true) {
			return true
		}
		goSafe("gmm jobs", func() {
			defer gmmBotPassBusy.Store(false)
			defer loopSpan("rolebot-gmm-jobs")()
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
			defer cancel()
			if err := m.gmmBotPass(ctx); err != nil {
				rlogf("rolebots: gmm jobs: %v", err)
			}
		})
		return true
	})
	m.startGMMCorpPosting()
}

// ── the pulls the planners read ─────────────────────────────────────────────

// gmmPull is one signed-on job's draw on a pilot: its trade, its ground and what it is worth
// flying for. agentCorp is a mission job's poster; typeID and premium a sale job's ore and pay
// per unit; target and reward a kill contract's quarry and pay per ship.
type gmmPull struct {
	method    string
	systems   map[int64]bool
	jumps     float64
	agentCorp int64
	typeID    int64
	premium   float64
	target    int64
	reward    float64
}

// gmmPullSet is every bot's pulls, plus where each hunter's contract targets are out in space,
// rebuilt whole by each pass and swapped in, so a planner reads it without a lock or a query.
type gmmPullSet struct {
	byChar map[int64][]gmmPull
	quarry map[int64]map[int64]int // hunter → system → contract targets out in space there
}

var gmmPulls atomic.Pointer[gmmPullSet]

func gmmPullsFor(charID int64, method string) []gmmPull {
	p := gmmPulls.Load()
	if p == nil {
		return nil
	}
	var out []gmmPull
	for _, g := range p.byChar[charID] {
		if g.method == method {
			out = append(out, g)
		}
	}
	return out
}

// gmmMinePull is how many jumps cheaper a belt system is to this pilot for
// lying in a mine job's ground: the strongest such job's pull.
func gmmMinePull(charID, sysID int64) float64 {
	best := 0.0
	for _, g := range gmmPullsFor(charID, evedb.GMMMine) {
		if g.systems[sysID] && g.jumps > best {
			best = g.jumps
		}
	}
	return best
}

// gmmMinePullMax is the largest pull any system can carry for this pilot, which
// the belt search's pruning floor must allow for.
func gmmMinePullMax(charID int64) float64 {
	best := 0.0
	for _, g := range gmmPullsFor(charID, evedb.GMMMine) {
		best = max(best, g.jumps)
	}
	return best
}

// gmmMissionPull is how many jumps cheaper an agent of agentCorp in sysID is to this pilot for
// a signed-on mission job; agentCorp 0 asks for the strongest mission pull at all.
func gmmMissionPull(charID, agentCorp, sysID int64) float64 {
	best := 0.0
	for _, g := range gmmPullsFor(charID, evedb.GMMAgentMission) {
		if agentCorp != 0 && (g.agentCorp != agentCorp || (len(g.systems) > 0 && !g.systems[sysID])) {
			continue
		}
		best = max(best, g.jumps)
	}
	return best
}

// gmmSellPremium is what a signed-on sale job pays on top of the bid for one unit of typeID sold
// at stationSys, 0 when none does. The ore-bid gate counts it, so contract ore is sold, not refined.
func gmmSellPremium(charID, typeID, stationSys int64) float64 {
	best := 0.0
	for _, g := range gmmPullsFor(charID, evedb.GMMSellNPC) {
		if g.typeID == typeID && (len(g.systems) == 0 || g.systems[stationSys]) {
			best = max(best, g.premium)
		}
	}
	return best
}

// gmmHuntTargets is the corporations and alliances this pilot's signed-on kill contracts name,
// with what a ship of theirs pays.
func gmmHuntTargets(charID int64) map[int64]float64 {
	out := map[int64]float64{}
	for _, g := range gmmPullsFor(charID, evedb.GMMDestroyCapsuleer) {
		out[g.target] = max(out[g.target], g.reward)
	}
	return out
}

// gmmRoamPull is how many of this pilot's contract targets are out in space in sysID, which a
// roam weighs as prey.
func gmmRoamPull(charID, sysID int64) int {
	p := gmmPulls.Load()
	if p == nil {
		return 0
	}
	return p.quarry[charID][sysID]
}

// gmmCombatSite is a kill job's ground for a hunter: of the systems a signed-on
// destroy_npc job covers within gmmSignOnJumps, the one weigh accepts with the
// best pull net of the flying. 0 = no job, or nowhere in its ground this pilot
// would fight.
func (m *Mod) gmmCombatSite(ctx context.Context, b *botRun, u *universe, weigh func(sysID int64) (ok, engage bool)) int64 {
	pulls := gmmPullsFor(b.CharID, evedb.GMMDestroyNPC)
	if len(pulls) == 0 || u == nil {
		return 0
	}
	reach := gangReachMap(u, b.SystemID, gmmSignOnJumps)
	var best int64
	bestNet := math.Inf(-1)
	for _, g := range pulls {
		for sysID := range g.systems {
			j, ok := reach[sysID]
			if !ok {
				continue
			}
			net := g.jumps - float64(j)
			if net <= bestNet {
				continue
			}
			if ok, engage := weigh(sysID); !ok || !engage {
				continue
			}
			best, bestNet = sysID, net
		}
	}
	if best != 0 {
		m.logBot(b.CharID, logInfo, "gmm", "hunting %s for a Freelance Job contract", m.nameOfSystem(ctx, best))
	}
	return best
}

// gmmHuntMarks are hunt marks for a fleet led by lb: roster pilots out in space, online, whose
// corporation or alliance a kill contract the leader is signed on to names, within maxJumps
// (0 = 20), richest contract first. The hunt's own checks (legality, kin, the odds) still apply.
func (m *Mod) gmmHuntMarks(ctx context.Context, lb *botRun, maxJumps int) [][2]int64 {
	targets := gmmHuntTargets(lb.CharID)
	if len(targets) == 0 {
		return nil
	}
	u, err := m.universe(ctx)
	if err != nil || u == nil {
		return nil
	}
	if maxJumps <= 0 {
		maxJumps = 20
	}
	reach := gangReachMap(u, lb.SystemID, maxJumps)
	rows, err := m.db.QueryContext(ctx, `
		SELECT c.characterID, c.solarSystemID, c.corporationID, COALESCE(co.allianceID, 0)
		FROM character_ c
		JOIN rolebot_characters rb ON rb.characterID = c.characterID AND rb.enabled = 1
		LEFT JOIN corporation co ON co.corporationID = c.corporationID
		WHERE COALESCE(c.stationID, 0) = 0 AND c.characterID <> ?`, lb.CharID)
	if err != nil {
		return nil
	}
	defer rows.Close()
	type mark struct {
		charID, sysID int64
		pay           float64
		jumps         int
	}
	var marks []mark
	for rows.Next() {
		var charID, sysID, corpID, allyID int64
		if rows.Scan(&charID, &sysID, &corpID, &allyID) != nil || popIsOffline(charID) {
			continue
		}
		pay, ok := targets[corpID]
		if !ok && allyID != 0 {
			pay, ok = targets[allyID]
		}
		if !ok {
			continue
		}
		j, in := reach[sysID]
		if !in {
			continue
		}
		marks = append(marks, mark{charID, sysID, pay, j})
	}
	sort.SliceStable(marks, func(a, b int) bool {
		if marks[a].pay != marks[b].pay {
			return marks[a].pay > marks[b].pay
		}
		return marks[a].jumps < marks[b].jumps
	})
	out := make([][2]int64, 0, len(marks))
	for _, mk := range marks {
		out = append(out, [2]int64{mk.charID, mk.sysID})
	}
	return out
}

// ── staleness ───────────────────────────────────────────────────────────────

// gmmSeen remembers, per (pilot, job), the contribution last seen and since when it has not
// moved; gmmSkip the jobs a pilot let go for staleness, until when. In memory: a restart only
// restarts the clocks.
var gmmSeen = struct {
	sync.Mutex
	at   map[[2]int64]gmmSeenAt
	skip map[[2]int64]int64
}{at: map[[2]int64]gmmSeenAt{}, skip: map[[2]int64]int64{}}

type gmmSeenAt struct {
	contribution, since int64
}

// gmmStaleSince is when this pilot's contribution to this job last moved (the first time it
// is seen counts as moving).
func gmmStaleSince(charID, jobID, contribution, now int64) int64 {
	gmmSeen.Lock()
	defer gmmSeen.Unlock()
	k := [2]int64{charID, jobID}
	s, ok := gmmSeen.at[k]
	if !ok || s.contribution != contribution {
		s = gmmSeenAt{contribution, now}
		gmmSeen.at[k] = s
	}
	return s.since
}

func gmmNoteSkip(charID, jobID, until int64) {
	gmmSeen.Lock()
	defer gmmSeen.Unlock()
	gmmSeen.skip[[2]int64{charID, jobID}] = until
	delete(gmmSeen.at, [2]int64{charID, jobID})
}

func gmmSkipped(charID, jobID, now int64) bool {
	gmmSeen.Lock()
	defer gmmSeen.Unlock()
	until, ok := gmmSeen.skip[[2]int64{charID, jobID}]
	if ok && until <= now {
		delete(gmmSeen.skip, [2]int64{charID, jobID})
		return false
	}
	return ok
}

// gmmForget drops the clocks of jobs that are no longer open.
func gmmForget(open map[int64]*gmmBotJob) {
	gmmSeen.Lock()
	defer gmmSeen.Unlock()
	for k := range gmmSeen.at {
		if open[k[1]] == nil {
			delete(gmmSeen.at, k)
		}
	}
}

// Why a pilot leaves a job (gmmLeaveReason); "" keeps it.
const (
	gmmLeaveTrade = "another trade"
	gmmLeaveFar   = "out of reach"
	gmmLeaveCap   = "personal quota filled"
	gmmLeaveRoom  = "the roster's share is filled"
	gmmLeaveStale = "nothing counted in hours"
)

// gmmLeaveReason is why a signed-on pilot should let a job go, "" to keep it. Pure.
func gmmLeaveReason(hasMethod, near bool, contribution, perPilotCap, botRoom, staleSince, now int64) string {
	switch {
	case !hasMethod:
		return gmmLeaveTrade
	case !near:
		return gmmLeaveFar
	case perPilotCap > 0 && contribution >= perPilotCap:
		return gmmLeaveCap
	case botRoom <= 0:
		return gmmLeaveRoom
	case now-staleSince >= gmmBotStaleSec:
		return gmmLeaveStale
	}
	return ""
}

// ── the pass ────────────────────────────────────────────────────────────────

type gmmBotJob struct {
	job      *evedb.GMMJob
	systems  map[int64]bool // the ground bots work it in; nil = anywhere
	agents   []missionAgent // agent_mission: the poster's agents in scope
	botRoom  int64          // units the roster may still fill
	botSlots int            // bot sign-ons the job takes, in all
	bots     int            // bot sign-ons now
}

type gmmSigned struct {
	jobID, contribution int64
}

type gmmBotAtWork struct {
	charID, systemID, corpID, allyID int64
	methods                          []string
}

func (m *Mod) gmmBotPass(ctx context.Context) error {
	rules := evedb.LoadGMMRules(ctx, m.db)
	if !rules.Enabled || rules.BotQuotaShare <= 0 {
		gmmPulls.Store(nil)
		m.gmmBotLeaveAll(ctx)
		return nil
	}
	m.gmmBotCollect(ctx, rules)
	u, err := m.universe(ctx)
	if err != nil {
		return err
	}
	now := time.Now().Unix()

	jobs, err := m.gmmBotJobs(ctx, u, rules)
	if err != nil {
		return err
	}
	gmmForget(jobs)

	// Who on the roster is signed on to what, how far into its cap, and at what trade now.
	signed := map[int64][]gmmSigned{}
	activity := map[int64]string{}
	rows, err := m.db.QueryContext(ctx, `
		SELECT p.charID, p.jobID, p.contribution, COALESCE(s.activity, ''), COALESCE(s.halted, 0)
		FROM gmmParticipants p
		JOIN gmmJobs j ON j.jobID = p.jobID
		JOIN rolebot_characters rb ON rb.characterID = p.charID AND rb.enabled = 1
		LEFT JOIN rolebot_state s ON s.characterID = p.charID
		WHERE j.state = 'open' AND p.leftAt = 0`)
	if err != nil {
		return err
	}
	for rows.Next() {
		var charID int64
		var s gmmSigned
		var act string
		var halted int
		if rows.Scan(&charID, &s.jobID, &s.contribution, &act, &halted) == nil {
			signed[charID] = append(signed[charID], s)
			if halted == 0 {
				activity[charID] = act
			}
			if bj := jobs[s.jobID]; bj != nil {
				bj.bots++
			}
		}
	}
	rows.Close()

	// Bots at a trade the board pays for, and where.
	rows, err = m.db.QueryContext(ctx, `
		SELECT s.characterID, s.activity, c.solarSystemID, c.corporationID, COALESCE(co.allianceID, 0)
		FROM rolebot_state s
		JOIN rolebot_characters rb ON rb.characterID = s.characterID AND rb.enabled = 1
		JOIN character_ c ON c.characterID = s.characterID
		LEFT JOIN corporation co ON co.corporationID = c.corporationID
		WHERE s.halted = 0 AND s.activity IN (?, ?, ?, ?, ?, ?)`,
		ActMining, ActIce, ActIndMining, ActCombat, ActSecurity, ActPiracy)
	if err != nil {
		return err
	}
	var working []gmmBotAtWork
	atWork := map[int64]bool{}
	for rows.Next() {
		var w gmmBotAtWork
		var act string
		// A logged-off pilot signs on and off nothing (timezone.go).
		if rows.Scan(&w.charID, &act, &w.systemID, &w.corpID, &w.allyID) == nil && !popIsOffline(w.charID) {
			w.methods = gmmMethodsFor(act)
			working = append(working, w)
			atWork[w.charID] = true
		}
	}
	rows.Close()

	var joined, left int
	leave := func(charID int64, bj *gmmBotJob, why string) {
		if err := evedb.GMMLeave(ctx, m.db, bj.job.ID, charID); err != nil {
			return
		}
		bj.bots--
		left++
		if why == gmmLeaveStale {
			gmmNoteSkip(charID, bj.job.ID, now+gmmBotSkipSec)
		}
		m.logBot(charID, logInfo, "gmm", "signed off Freelance Job contract (%s): %s", why, bj.job.Title)
	}

	// Signed-on pilots that are not at a paying trade any more (an idle, a trader, a halted
	// pilot): their jobs are let go now, unless the pilot is merely logged off.
	for charID, list := range signed {
		if atWork[charID] || popIsOffline(charID) {
			continue
		}
		methods := gmmMethodsFor(activity[charID])
		for _, s := range list {
			bj := jobs[s.jobID]
			if bj == nil {
				continue
			}
			why := gmmLeaveReason(gmmHasMethod(methods, bj.job.Method), true, s.contribution, bj.job.PerPilotCap, bj.botRoom,
				gmmStaleSince(charID, s.jobID, s.contribution, now), now)
			if why != "" {
				leave(charID, bj, why)
			}
		}
	}

	// A different order every pass, so the same pilots do not take every
	// bot slot on the board pass after pass.
	rand.Shuffle(len(working), func(i, j int) { working[i], working[j] = working[j], working[i] })

	set := &gmmPullSet{byChar: map[int64][]gmmPull{}, quarry: map[int64]map[int64]int{}}
	addPull := func(charID int64, bj *gmmBotJob, contribution int64) {
		j := bj.job
		left := min(j.PerPilotCap-contribution, bj.botRoom)
		jumps := gmmPullJumps(left, j.RewardPerUnit)
		if jumps <= 0 {
			return
		}
		p := gmmPull{method: j.Method, systems: bj.systems, jumps: jumps}
		switch j.Method {
		case evedb.GMMAgentMission:
			p.agentCorp = j.PosterID
		case evedb.GMMSellNPC:
			p.typeID, p.premium = j.TargetTypeID, j.RewardPerUnit
		case evedb.GMMDestroyCapsuleer:
			p.target, p.reward = j.TargetOwnerID, j.RewardPerUnit
		}
		set.byChar[charID] = append(set.byChar[charID], p)
	}

	for _, w := range working {
		reach := gangReachMap(u, w.systemID, gmmLeaveJumps)
		// Leave what this pilot no longer works.
		var keep []int64
		for _, s := range signed[w.charID] {
			bj := jobs[s.jobID]
			if bj == nil {
				keep = append(keep, s.jobID) // closed this pass; nothing to leave
				continue
			}
			near := bj.systems == nil
			if !near {
				_, near = gmmNearest(bj.systems, reach)
			}
			why := gmmLeaveReason(gmmHasMethod(w.methods, bj.job.Method), near, s.contribution, bj.job.PerPilotCap, bj.botRoom,
				gmmStaleSince(w.charID, s.jobID, s.contribution, now), now)
			if why == "" {
				keep = append(keep, s.jobID)
				addPull(w.charID, bj, s.contribution)
				continue
			}
			leave(w.charID, bj, why)
		}
		free := rules.MaxActive - len(keep)
		if free <= 0 {
			continue
		}
		for _, bj := range gmmBotCandidates(w, jobs, keep, reach, now) {
			if free <= 0 {
				break
			}
			if !m.gmmBotCanWork(ctx, u, w, bj) {
				continue
			}
			err := evedb.GMMAccept(ctx, m.db, bj.job.ID, w.charID, rules.MaxActive)
			if errors.Is(err, evedb.ErrGMMTooMany) {
				break
			}
			if err != nil {
				continue
			}
			bj.bots++
			free--
			joined++
			keep = append(keep, bj.job.ID)
			gmmStaleSince(w.charID, bj.job.ID, 0, now)
			addPull(w.charID, bj, 0)
			m.logBot(w.charID, logInfo, "gmm", "signed on to Freelance Job contract: %s", bj.job.Title)
		}
	}
	m.gmmQuarry(ctx, set)
	gmmPulls.Store(set)
	if joined+left > 0 {
		rlogf("rolebots: gmm jobs: %d sign-on(s), %d sign-off(s) across %d working pilot(s)", joined, left, len(working))
	}
	return nil
}

// gmmBotLeaveAll signs every roster pilot off every open job: the board is closed to them
// (gm.enabled 0 or gmm.botQuotaShare 0), so a signed-on bot would hold a slot it can never fill.
func (m *Mod) gmmBotLeaveAll(ctx context.Context) {
	_, _ = m.db.ExecContext(ctx, `UPDATE gmmParticipants p
		JOIN gmmJobs j ON j.jobID = p.jobID
		JOIN rolebot_characters rb ON rb.characterID = p.charID
		SET p.leftAt = ?
		WHERE j.state = 'open' AND p.leftAt = 0`, time.Now().Unix())
	evedb.GMMInvalidate()
}

// gmmBotJobs is the open board as the roster sees it: each job with the ground bots can work it
// in, what the roster may still fill and how many bot sign-ons it takes. A job no bot can work
// (a kill job where its pirates never spawn, a mission job with no agent in scope) is left out.
func (m *Mod) gmmBotJobs(ctx context.Context, u *universe, rules evedb.GMMRules) (map[int64]*gmmBotJob, error) {
	list, err := evedb.GMMListJobs(ctx, m.db, evedb.GMMJobFilter{Limit: 500})
	if err != nil {
		return nil, err
	}
	agents, _ := m.missionAgentRows(ctx)
	spawns := map[int64]map[int64]float64{} // pirate faction → region → maxSec
	spawnsOf := func(faction int64) map[int64]float64 {
		if s, ok := spawns[faction]; ok {
			return s
		}
		s := map[int64]float64{}
		if rows, err := m.db.QueryContext(ctx, `SELECT regionID, maxSec FROM npcRegionSpawns WHERE factionID = ?`, faction); err == nil {
			for rows.Next() {
				var region int64
				var maxSec float64
				if rows.Scan(&region, &maxSec) == nil {
					s[region] = max(s[region], maxSec)
				}
			}
			rows.Close()
		}
		spawns[faction] = s
		return s
	}
	jobs := make(map[int64]*gmmBotJob, len(list))
	for _, j := range list {
		slots := 1
		if j.PerPilotCap > 0 {
			slots = max(1, int(math.Ceil(rules.BotQuotaShare*float64(j.Quota)/float64(j.PerPilotCap))))
		}
		bj := &gmmBotJob{job: j, botSlots: slots}
		var scope map[int64]bool
		if j.ScopeKind != evedb.GMMScopeAny {
			scope = map[int64]bool{}
			for _, s := range evedb.GMMScopeSystems(ctx, m.db, j) {
				scope[s] = true
			}
		}
		switch j.Method {
		case evedb.GMMDestroyNPC:
			// Only where the job's pirates actually spawn: anywhere else a hunt never meets them.
			bj.systems = map[int64]bool{}
			for s := range scope {
				ms, ok := u.meta[s]
				if !ok {
					continue
				}
				if j.TargetFactionID == 0 {
					bj.systems[s] = true
					continue
				}
				if maxSec, ok := spawnsOf(j.TargetFactionID)[ms.RegionID]; ok && ms.Security <= maxSec {
					bj.systems[s] = true
				}
			}
			if len(bj.systems) == 0 {
				continue
			}
		case evedb.GMMAgentMission:
			bj.systems = map[int64]bool{}
			for _, a := range agents {
				if a.CorpID == j.PosterID && (scope == nil || scope[a.SystemID]) {
					bj.agents = append(bj.agents, a)
					bj.systems[a.SystemID] = true
				}
			}
			if len(bj.agents) == 0 {
				continue
			}
		case evedb.GMMDestroyCapsuleer:
			bj.systems = nil // anywhere
		default:
			bj.systems = scope
			if bj.systems == nil {
				bj.systems = map[int64]bool{}
			}
		}
		jobs[j.ID] = bj
	}
	if rows, err := m.db.QueryContext(ctx, `SELECT jobID, botProgress FROM gmmJobs WHERE state = 'open'`); err == nil {
		for rows.Next() {
			var id, bp int64
			if rows.Scan(&id, &bp) == nil {
				if bj := jobs[id]; bj != nil {
					bj.botRoom = evedb.GMMBotRoom(bj.job.Quota, bp, rules.BotQuotaShare)
				}
			}
		}
		rows.Close()
	}
	return jobs, nil
}

// gmmBotCanWork is the per-pilot check a candidate passes before the pilot signs on: work it
// could actually do from where it is.
func (m *Mod) gmmBotCanWork(ctx context.Context, u *universe, w gmmBotAtWork, bj *gmmBotJob) bool {
	j := bj.job
	switch j.Method {
	case evedb.GMMSellNPC:
		// The ore in hand at a station of the scope: sellHangarOre sells it where it lies.
		return m.gmmHoldsIn(ctx, w.charID, j.TargetTypeID, bj.systems)
	case evedb.GMMAgentMission:
		if !MissionsEnabled() {
			return false
		}
		if g, _, _ := gangForChar(ctx, m.db, w.charID); g != nil {
			return false // a gang pilot does not run missions (missionTacticWeight)
		}
		near := hopsWithin(u, w.systemID, MissionsMaxJumps())
		for _, a := range bj.agents {
			if _, ok := near[a.SystemID]; !ok {
				continue
			}
			if evedb.CanUseAgent(ctx, m.db, w.charID, a.info()).Allowed {
				return true
			}
		}
		return false
	case evedb.GMMDestroyCapsuleer:
		t := j.TargetOwnerID
		if t == w.corpID || (w.allyID != 0 && t == w.allyID) {
			return false
		}
		// Never against its own side: the target's alliance, a corporation it is kin or allied to.
		return !relKin(w.corpID, t) && !relAllied(w.corpID, t)
	}
	return true
}

// gmmHoldsIn reports whether the pilot has typeID in a station hangar inside systems (nil =
// anywhere).
func (m *Mod) gmmHoldsIn(ctx context.Context, charID, typeID int64, systems map[int64]bool) bool {
	if typeID == 0 {
		return false
	}
	rows, err := m.db.QueryContext(ctx, `
		SELECT st.solarSystemID FROM entity e JOIN staStations st ON st.stationID = e.locationID
		WHERE e.ownerID = ? AND e.typeID = ? AND e.quantity > 0 GROUP BY st.solarSystemID`, charID, typeID)
	if err != nil {
		return false
	}
	defer rows.Close()
	for rows.Next() {
		var sys int64
		if rows.Scan(&sys) == nil && (systems == nil || systems[sys]) {
			return true
		}
	}
	return false
}

// gmmQuarry fills, for every hunter with a kill contract, where its targets are out in space.
func (m *Mod) gmmQuarry(ctx context.Context, set *gmmPullSet) {
	hunters := map[int64]map[int64]bool{} // target → hunters
	for charID, pulls := range set.byChar {
		for _, p := range pulls {
			if p.method != evedb.GMMDestroyCapsuleer {
				continue
			}
			if hunters[p.target] == nil {
				hunters[p.target] = map[int64]bool{}
			}
			hunters[p.target][charID] = true
		}
	}
	if len(hunters) == 0 {
		return
	}
	rows, err := m.db.QueryContext(ctx, `
		SELECT c.characterID, c.solarSystemID, c.corporationID, COALESCE(co.allianceID, 0)
		FROM character_ c
		JOIN rolebot_characters rb ON rb.characterID = c.characterID AND rb.enabled = 1
		LEFT JOIN corporation co ON co.corporationID = c.corporationID
		WHERE COALESCE(c.stationID, 0) = 0`)
	if err != nil {
		return
	}
	defer rows.Close()
	for rows.Next() {
		var charID, sysID, corpID, allyID int64
		if rows.Scan(&charID, &sysID, &corpID, &allyID) != nil || popIsOffline(charID) {
			continue
		}
		for _, owner := range []int64{corpID, allyID} {
			for h := range hunters[owner] {
				if set.quarry[h] == nil {
					set.quarry[h] = map[int64]int{}
				}
				set.quarry[h][sysID]++
			}
		}
	}
}

// gmmPullJumps is what a job still paying left units at reward each is worth
// flying for, in jumps.
func gmmPullJumps(left int64, reward float64) float64 {
	if left <= 0 || reward <= 0 {
		return 0
	}
	return min(gmmPullMaxJumps, float64(left)*reward/gmmPullISKPerJump)
}

// gmmNearest is how many jumps the nearest system of a job's ground is, within
// a reach map; ok is false when none of it is in reach.
func gmmNearest(systems map[int64]bool, reach map[int64]int) (jumps int, ok bool) {
	jumps = math.MaxInt
	for s := range systems {
		if j, in := reach[s]; in && j < jumps {
			jumps, ok = j, true
		}
	}
	return jumps, ok
}

// gmmBotCandidates ranks the open jobs a working pilot could sign on to: its trade, ground
// within gmmSignOnJumps (a kill contract's ground is anywhere), room left for the roster, a bot
// slot free, not a job it let go for staleness lately. Pay is discounted by the flying to the
// nearest system; a job of the pilot's second or third trade ranks below its first.
func gmmBotCandidates(w gmmBotAtWork, jobs map[int64]*gmmBotJob, have []int64, reach map[int64]int, now int64) []*gmmBotJob {
	type cand struct {
		bj    *gmmBotJob
		score float64
	}
	var cs []cand
	for _, bj := range jobs {
		j := bj.job
		if bj.botRoom <= 0 || bj.bots >= bj.botSlots || gmmHasJob(have, j.ID) || gmmSkipped(w.charID, j.ID, now) {
			continue
		}
		rank := -1
		for i, meth := range w.methods {
			if meth == j.Method {
				rank = i
			}
		}
		if rank < 0 {
			continue
		}
		jumps := 0
		if bj.systems != nil {
			var ok bool
			jumps, ok = gmmNearest(bj.systems, reach)
			if !ok || jumps > gmmSignOnJumps {
				continue
			}
		}
		score := j.RewardPerUnit * float64(min(j.PerPilotCap, bj.botRoom)) / (1 + float64(jumps)/4)
		if rank > 0 {
			score *= 0.5
		}
		cs = append(cs, cand{bj, score})
	}
	sort.Slice(cs, func(i, k int) bool {
		if cs[i].score != cs[k].score {
			return cs[i].score > cs[k].score
		}
		return cs[i].bj.job.ID < cs[k].bj.job.ID
	})
	out := make([]*gmmBotJob, len(cs))
	for i, c := range cs {
		out[i] = c.bj
	}
	return out
}

// gmmBotCollect pays out every bot whose banked pay is worth collecting, or
// whose job has closed: one Collect-all, one journal row.
func (m *Mod) gmmBotCollect(ctx context.Context, rules evedb.GMMRules) {
	rows, err := m.db.QueryContext(ctx, `
		SELECT p.charID
		FROM gmmParticipants p
		JOIN gmmJobs j ON j.jobID = p.jobID
		JOIN rolebot_characters rb ON rb.characterID = p.charID AND rb.enabled = 1
		WHERE j.state <> 'archived'
		GROUP BY p.charID
		HAVING SUM(GREATEST(p.bankedISK - p.claimedISK - p.forfeitISK, 0)) >= ?
		    OR SUM(j.state <> 'open' AND p.bankedISK - p.claimedISK - p.forfeitISK >= 0.01) > 0
		LIMIT 1000`, gmmBotCollectMin)
	if err != nil {
		rlogf("rolebots: gmm collect: %v", err)
		return
	}
	var ids []int64
	for rows.Next() {
		var id int64
		if rows.Scan(&id) == nil {
			ids = append(ids, id)
		}
	}
	rows.Close()
	for _, id := range ids {
		res, err := evedb.GMMCollect(ctx, m.db, id, 0, rules.StandingPer10Pct)
		if err != nil {
			if !errors.Is(err, evedb.ErrGMMNothingDue) {
				rlogf("rolebots: gmm collect char=%d: %v", id, err)
			}
			continue
		}
		if res.Paid > 0 {
			m.logBot(id, logInfo, "gmm", "collected %.0f ISK from Freelance Job (%d contract(s))", res.Paid, res.Jobs)
		}
	}
}

func gmmHasMethod(methods []string, method string) bool {
	for _, m := range methods {
		if m == method {
			return true
		}
	}
	return false
}

func gmmHasJob(ids []int64, id int64) bool {
	for _, x := range ids {
		if x == id {
			return true
		}
	}
	return false
}
