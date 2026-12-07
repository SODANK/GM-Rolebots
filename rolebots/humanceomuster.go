package rolebots

// The human CEO muster: a player who runs a corporation of rolebots finds part of it online with them.
//
// When a corporation's CEO is a connected player (not a managed bot CEO), at least ceoMusterPct percent of its rolebot
// members are held online, past the timezone gate (timezone.go) and the online cap (popcap.go), the same way a call
// to arms holds its responders (armsping.go). Members already on count first; the rest log in, those nearest their
// own hours first, at most ceoMusterMaxLoginsPerPass per pass. When the CEO logs off the holds linger ceoMusterLingerMin
// and lapse, and the members go back to their own hours.
//
// Settings (CEOs tab of Corps / Alliances): rolebots.corp.humanCEOMuster (default off),
// rolebots.corp.humanCEOMusterPct (0–100, default 50) and rolebots.corp.humanCEOMusterLingerMin (0–240, default 15).

import (
	"context"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"

	evedb "gurimoon/db"
)

const (
	settingCEOMuster         = "rolebots.corp.humanCEOMuster"
	settingCEOMusterPct      = "rolebots.corp.humanCEOMusterPct"
	settingCEOMusterLingerMn = "rolebots.corp.humanCEOMusterLingerMin"

	ceoMusterPctDefault    = 50
	ceoMusterLingerDefault = 15
	ceoMusterLingerMax     = 240

	// The most logged-off members the muster brings in per pass, across every corporation, so a
	// large corporation at 100% fills over a few passes instead of in one frame.
	ceoMusterMaxLoginsPerPass = 20
	// How long the list of corporations whose human CEO is on is reused before it is read again.
	ceoMusterCEOCacheSec = 20
)

var (
	ceoMusterOnV     atomic.Bool
	ceoMusterPctV    atomic.Int64
	ceoMusterLingerV atomic.Int64
)

func init() {
	ceoMusterPctV.Store(ceoMusterPctDefault)
	ceoMusterLingerV.Store(ceoMusterLingerDefault)
	registerCharForget("ceoMusterHolds", func(id int64) {
		ceoMusterMu.Lock()
		delete(ceoMusterHolds, id)
		ceoMusterMu.Unlock()
	})
}

func ceoMusterOn() bool         { return ceoMusterOnV.Load() }
func ceoMusterPct() int64       { return ceoMusterPctV.Load() }
func ceoMusterLingerMin() int64 { return ceoMusterLingerV.Load() }

// loadCEOMusterSettings reads the switch and the two dials at boot. Never fatal.
func (m *Mod) loadCEOMusterSettings(ctx context.Context) {
	get := func(key string) (string, bool) {
		v, ok, err := evedb.GetServerSetting(ctx, m.db, key)
		if err != nil {
			rlogf("rolebots: read %s: %v (using the default)", key, err)
			return "", false
		}
		return strings.TrimSpace(v), ok
	}
	if v, ok := get(settingCEOMuster); ok {
		ceoMusterOnV.Store(v == "1")
	}
	if v, ok := get(settingCEOMusterPct); ok {
		if n, err := strconv.ParseInt(v, 10, 64); err == nil {
			ceoMusterPctV.Store(min(max(n, 0), 100))
		}
	}
	if v, ok := get(settingCEOMusterLingerMn); ok {
		if n, err := strconv.ParseInt(v, 10, 64); err == nil {
			ceoMusterLingerV.Store(min(max(n, 0), ceoMusterLingerMax))
		}
	}
}

// setCEOMusterOn persists the switch. Off releases every hold at once.
func (m *Mod) setCEOMusterOn(ctx context.Context, on bool) error {
	val := "0"
	if on {
		val = "1"
	}
	if err := evedb.SetServerSetting(ctx, m.db, settingCEOMuster, val); err != nil {
		return fmt.Errorf("setCEOMusterOn: %w", err)
	}
	ceoMusterOnV.Store(on)
	if !on {
		ceoMusterMu.Lock()
		ceoMusterHolds, ceoMusterStats = map[int64]ceoMusterHold{}, nil
		ceoMusterMu.Unlock()
	}
	return nil
}

// setCEOMusterPct persists the share of a corporation's rolebots held online, in percent.
func (m *Mod) setCEOMusterPct(ctx context.Context, n int64) error {
	if n < 0 || n > 100 {
		return fmt.Errorf("a whole number from 0 to 100")
	}
	if err := evedb.SetServerSetting(ctx, m.db, settingCEOMusterPct, strconv.FormatInt(n, 10)); err != nil {
		return fmt.Errorf("setCEOMusterPct: %w", err)
	}
	ceoMusterPctV.Store(n)
	return nil
}

// setCEOMusterLinger persists how long the holds outlast the CEO, in minutes.
func (m *Mod) setCEOMusterLinger(ctx context.Context, n int64) error {
	if n < 0 || n > ceoMusterLingerMax {
		return fmt.Errorf("a whole number from 0 to %d", ceoMusterLingerMax)
	}
	if err := evedb.SetServerSetting(ctx, m.db, settingCEOMusterLingerMn, strconv.FormatInt(n, 10)); err != nil {
		return fmt.Errorf("setCEOMusterLinger: %w", err)
	}
	ceoMusterLingerV.Store(n)
	return nil
}

// ceoMusterHold is one pilot held online for its corporation's CEO.
type ceoMusterHold struct {
	CorpID int64
	Until  int64
}

// ceoMusterStat is one corporation's muster as the panel shows it.
type ceoMusterStat struct {
	CorpID, CEOID    int64
	Bots, Need       int
	Online, LoggedIn int
}

var (
	ceoMusterMu    sync.Mutex
	ceoMusterHolds = map[int64]ceoMusterHold{}
	ceoMusterStats []ceoMusterStat

	// The corporations whose CEO is a connected player, and when that was read.
	ceoMusterCEOCorps  map[int64]int64 // corpID to CEO charID
	ceoMusterCEOReadAt int64
	ceoMusterCEOSig    string
)

// ceoMusterHeld reports whether a pilot is held online for its corporation's human CEO.
func ceoMusterHeld(charID int64) bool {
	if !ceoMusterOn() {
		return false
	}
	ceoMusterMu.Lock()
	defer ceoMusterMu.Unlock()
	h, ok := ceoMusterHolds[charID]
	return ok && h.Until > clock.Unix()
}

// ceoMusterSnapshot is the panel's copy of the last pass.
func ceoMusterSnapshot() []ceoMusterStat {
	ceoMusterMu.Lock()
	defer ceoMusterMu.Unlock()
	return append([]ceoMusterStat(nil), ceoMusterStats...)
}

// ceoMusterNeed is how many of a corporation's bots pct percent asks for: rounded up, so any share above
// zero holds at least one. Pure.
func ceoMusterNeed(bots int, pct int64) int {
	if bots <= 0 || pct <= 0 {
		return 0
	}
	return min(bots, int(math.Ceil(float64(bots)*float64(pct)/100)))
}

// ceoMusterCand is one corporation member the muster may hold.
type ceoMusterCand struct {
	b      *botRun
	off    bool  // logged off (cap or hours) this pass
	held   bool  // already held by the muster
	inHrs  bool  // inside its own hours
	awayMn int64 // minutes from its own hours, for a logged-off pilot
}

// ceoMusterOrder sorts members by who the muster keeps first: those on before those off; among those on,
// the ones already held, then those in their hours; among those off, the nearest their hours. Ties go to
// the lower characterID, so the pick is stable from pass to pass. Pure.
func ceoMusterOrder(cs []ceoMusterCand) {
	sort.SliceStable(cs, func(i, j int) bool {
		a, b := cs[i], cs[j]
		if a.off != b.off {
			return !a.off
		}
		if !a.off {
			if a.held != b.held {
				return a.held
			}
			if a.inHrs != b.inHrs {
				return a.inHrs
			}
		} else if a.awayMn != b.awayMn {
			return a.awayMn < b.awayMn
		}
		return a.b.CharID < b.b.CharID
	})
}

// humanCEOCorps answers the corporations whose CEO is a connected player, re-read at most every
// ceoMusterCEOCacheSec or when the set of connected players changes.
func (m *Mod) humanCEOCorps(ctx context.Context, now int64) map[int64]int64 {
	if m.sessions == nil {
		return nil
	}
	var ids []int64
	for _, s := range m.sessions.Snapshot() {
		if !s.Bot && s.CharID != 0 {
			ids = append(ids, s.CharID)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	parts := make([]string, len(ids))
	args := make([]any, len(ids))
	for i, id := range ids {
		parts[i] = strconv.FormatInt(id, 10)
		args[i] = id
	}
	sig := strings.Join(parts, ",")

	ceoMusterMu.Lock()
	if sig == ceoMusterCEOSig && now-ceoMusterCEOReadAt < ceoMusterCEOCacheSec {
		out := ceoMusterCEOCorps
		ceoMusterMu.Unlock()
		return out
	}
	ceoMusterMu.Unlock()

	rows, err := m.db.QueryContext(ctx, `SELECT corporationID, ceoID FROM corporation WHERE ceoID IN (?`+
		strings.Repeat(",?", len(ids)-1)+`)`, args...)
	if err != nil {
		rlogf("rolebots: human CEO muster: reading corporations: %v", err)
		return nil
	}
	defer rows.Close()
	out := map[int64]int64{}
	for rows.Next() {
		var corpID, ceo int64
		if rows.Scan(&corpID, &ceo) != nil {
			continue
		}
		// A corporation run by a managed bot CEO has no human in the chair.
		if _, bot := managedCEO(corpID); bot {
			continue
		}
		out[corpID] = ceo
	}
	if rows.Err() != nil {
		return nil
	}
	ceoMusterMu.Lock()
	ceoMusterCEOCorps, ceoMusterCEOReadAt, ceoMusterCEOSig = out, now, sig
	ceoMusterMu.Unlock()
	return out
}

// ceoMusterPass decides, ahead of the timezone gate and the cap (applyPopCap), which members of a corporation
// with its human CEO online are held on. Holds of a corporation whose CEO is still on are renewed or released
// every pass; those of a corporation whose CEO left lapse ceoMusterLingerMin after it was last seen.
func (m *Mod) ceoMusterPass(ctx context.Context, bots []*botRun, now int64) {
	if !ceoMusterOn() {
		return
	}
	pct := ceoMusterPct()
	until := now + ceoMusterLingerMin()*60
	ceos := m.humanCEOCorps(ctx, now)

	byCorp := map[int64][]*botRun{}
	if len(ceos) > 0 && pct > 0 {
		for _, b := range bots {
			if _, ok := ceos[b.CorpID]; ok && b.CorpID != 0 {
				byCorp[b.CorpID] = append(byCorp[b.CorpID], b)
			}
		}
	}

	corpIDs := make([]int64, 0, len(byCorp))
	for id := range byCorp {
		corpIDs = append(corpIDs, id)
	}
	sort.Slice(corpIDs, func(i, j int) bool { return corpIDs[i] < corpIDs[j] })

	ceoMusterMu.Lock()
	prev := make(map[int64]ceoMusterHold, len(ceoMusterHolds))
	for id, h := range ceoMusterHolds {
		prev[id] = h
	}
	ceoMusterMu.Unlock()

	next := map[int64]ceoMusterHold{}
	var stats []ceoMusterStat
	type login struct {
		charID, corpID, awayMn int64
	}
	var logins []login
	budget := ceoMusterMaxLoginsPerPass
	for _, corpID := range corpIDs {
		members := byCorp[corpID]
		need := ceoMusterNeed(len(members), pct)
		cs := make([]ceoMusterCand, 0, len(members))
		for _, b := range members {
			h, held := prev[b.CharID]
			held = held && h.CorpID == corpID && h.Until > now
			c := ceoMusterCand{b: b, off: popIsOffline(b.CharID) && !held, held: held}
			st := tzNow(b.CharID)
			c.inHrs = st.In
			c.awayMn = min(st.NextMin, st.SinceEndMin)
			cs = append(cs, c)
		}
		ceoMusterOrder(cs)
		st := ceoMusterStat{CorpID: corpID, CEOID: ceos[corpID], Bots: len(members), Need: need}
		taken := 0
		for _, c := range cs {
			if !c.off {
				st.Online++
			}
			if taken >= need {
				continue
			}
			if c.off {
				if budget <= 0 {
					continue
				}
				budget--
				logins = append(logins, login{c.b.CharID, corpID, c.awayMn})
				st.LoggedIn++
				st.Online++
			}
			next[c.b.CharID] = ceoMusterHold{CorpID: corpID, Until: until}
			taken++
		}
		stats = append(stats, st)
	}
	// A hold of a corporation whose CEO is no longer on lingers to its own end.
	for id, h := range prev {
		if _, active := byCorp[h.CorpID]; active || h.Until <= now {
			continue
		}
		next[id] = h
	}

	ceoMusterMu.Lock()
	ceoMusterHolds, ceoMusterStats = next, stats
	ceoMusterMu.Unlock()

	for _, l := range logins {
		m.logBot(l.charID, logInfo, "presence", "logged in for the muster — CEO %s is online and wants %d%% of the corporation on (%s from its own hours)",
			m.charName(ctx, ceos[l.corpID]), pct, tzDur(l.awayMn))
	}
}
