package rolebots

import (
	"context"
	"sync"

	"gurimoon/seclaw"
)

// The fit lens an Infrastructure-arm pilot hauls under. A corporation's starbase kit
// ships as single units no hold can split (a Ship Maintenance Array or a Large control
// tower is 8,000 m3). The trade lens (JobTrade, fitgen.go) spends warpCoreWishes(lo) lows
// on stabilisers, which suits a courier but leaves a hold too small for the kit;
// JobFreight fills every low with an expander.
//
// The lens belongs to the pilot, like the PvP lens (pvplens.go): the arm that keeps
// starbases standing judges every hauling activity on lift. Any other pilot keeps the
// trade lens. A lifter whose hulls cannot work freight keeps JobTrade, so no pilot is left
// with no ship to want.

const (
	// freightLensTTLSec caches the verdict per pilot: it reads the run and a fit-pool probe,
	// and the planner asks several times a pass.
	freightLensTTLSec = 10 * 60
)

// freightActivity reports whether an activity's flying is hauling, the activities whose
// ship the freight lens replaces. Pure.
func freightActivity(activity string) bool {
	switch activity {
	case ActTrade, ActIndustry, ActCourier:
		return true
	}
	return false
}

// freightJobFor is the lens decision with its inputs already read. Pure. base is
// jobFor's answer; it comes back unchanged for any activity that is not hauling, any
// pilot outside the Infrastructure arm, and a lifter that cannot fly a freight fit.
func freightJobFor(base, activity string, inInfra, canFly bool) string {
	if !freightActivity(activity) || !inInfra || !canFly {
		return base
	}
	return JobFreight
}

type freightLensEntry struct {
	freight bool
	at      int64
}

var freightLensCache sync.Map // charID -> freightLensEntry

// freightLensFor reports whether this pilot hauls under the freight lens:
// it sits in its corporation's Infrastructure arm and some freight fit is
// open to it.
func (m *Mod) freightLensFor(ctx context.Context, charID int64) bool {
	now := clock.Unix()
	if v, ok := freightLensCache.Load(charID); ok {
		if e := v.(freightLensEntry); now-e.at < freightLensTTLSec {
			return e.freight
		}
	}
	freight := false
	if b, err := m.loadRun(ctx, charID); err == nil {
		if seat, ok := armOf(charID, b.CorpID); ok && seat.Arm == armInfrastructure {
			if ok, err := m.canWorkJob(ctx, charID, JobFreight); err == nil && ok {
				freight = true
			}
		}
	}
	freightLensCache.Store(charID, freightLensEntry{freight: freight, at: now})
	return freight
}

func init() {
	registerCharForget("freightLensCache", func(id int64) { freightLensCache.Delete(id) })
}

// ── the high-sec hauler ─────────────────────────────────────────────────────
//
// The trade lens spends warpCoreWishes(lo) lows on stabilisers, up to two, which costs a
// Hoarder or a Sigil about 28% of its hold. A stabiliser answers a warp scrambler, and
// in high-sec nobody holds a hauler: a gank kills it inside CONCORD's window
// (piracy_prey.go mayStrike), where a stabiliser buys nothing. So a pilot that keeps to
// high-sec flies its trade fit with every low an expander (safeHaulWishes). An outlaw,
// a pilot whose comfort line is below high-sec, one homed outside it, or one seated as a
// fleet's hauler keeps its stabilisers.

const safeHaulTTLSec = 10 * 60

type safeHaulEntry struct {
	safe bool
	at   int64
}

var safeHaulCache sync.Map // charID -> safeHaulEntry

// keepsToHighsecVerdict is the rule with its inputs read. Pure.
func keepsToHighsecVerdict(secStatus, comfortFloor, homeSec float64) bool {
	return secStatus > seclaw.OutlawStatus && comfortFloor >= highsecLine && homeSec >= highsecLine
}

// keepsToHighsec reports whether this pilot's hauling stays in high-sec: its record,
// its own comfort line (Tuning.PersonalSecFloor) and its home (the clone station).
// Cached per pilot; a failed read answers false, which keeps the stabilisers.
func (m *Mod) keepsToHighsec(ctx context.Context, charID int64) bool {
	now := clock.Unix()
	if v, ok := safeHaulCache.Load(charID); ok {
		if e := v.(safeHaulEntry); now-e.at < safeHaulTTLSec {
			return e.safe
		}
	}
	safe := false
	if b, err := m.loadRun(ctx, charID); err == nil && b != nil {
		if sys := m.stationSystemOf(ctx, m.homeStationFor(ctx, charID)); sys != 0 {
			safe = keepsToHighsecVerdict(b.SecStatus, b.Tune.PersonalSecFloor, m.systemSecurity(ctx, sys))
		}
	}
	safeHaulCache.Store(charID, safeHaulEntry{safe: safe, at: now})
	return safe
}

// safeHaulWishes turns a trade wish list's stabiliser wishes into expander wishes, slot
// for slot, so the lows are all hold. Pure; the input is not modified.
func safeHaulWishes(ws []slotWish) []slotWish {
	out := make([]slotWish, 0, len(ws))
	extra := 0
	for _, w := range ws {
		if len(w.Roles) == 1 && w.Roles[0] == roleWarpCore {
			extra += w.Count
			continue
		}
		out = append(out, w)
	}
	if extra == 0 {
		return out
	}
	for i := range out {
		if out[i].Band == flagLoFirst && len(out[i].Roles) == 1 && out[i].Roles[0] == roleCargo {
			out[i].Count += extra
			return out
		}
	}
	// No expander wish to widen: put one in front, where the stabilisers were.
	return append([]slotWish{{Band: flagLoFirst, Roles: []modRole{roleCargo}, Count: extra}}, out...)
}

func init() {
	registerCharForget("safeHaulCache", func(id int64) { safeHaulCache.Delete(id) })
}
