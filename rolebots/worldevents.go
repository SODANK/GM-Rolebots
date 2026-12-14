package rolebots

import (
	"context"
	"sort"

	evedb "gurimoon/db"
)

// World events for what the roster does where the core cannot see it.
//
// The core's world-event bus (db/worldevents.go) is how optional modules observe play, and the core
// emits only from its own paths. A bot's embodied kill goes through the core's NPC death path and is
// emitted there. This file emits the rest: kills resolved by the abstract tier, and ore in either
// tier (even an embodied miner puts ore in the hold from module code, mine_embodied.go). Emitting
// costs one atomic load when nothing listens.

// emitAbstractKills reports every dead rat in a resolved spawn, one event per rat. The kills are
// shared out among the participants by damage (splitKillsByDamage), so every pilot of a wing that
// fought is credited with its part of the body count: a reader counting kills per pilot (the
// freelance board) sees each of them work, not only the heaviest hitter.
func emitAbstractKills(parts []bountyShare, spawn []*ratThreat, sysID int64) {
	if len(parts) == 0 || !evedb.WorldEventsWanted() {
		return
	}
	var dead []*ratThreat
	for _, r := range spawn {
		if r != nil && r.EHP <= 0 {
			dead = append(dead, r)
		}
	}
	killers := splitKillsByDamage(parts, len(dead))
	now := clock.Now()
	for i, r := range dead {
		evedb.EmitWorldEvent(evedb.NPCKilledEvent{
			At:            now,
			KillerCharID:  killers[i],
			NPCTypeID:     r.TypeID,
			NPCFactionID:  r.FactionID,
			SolarSystemID: sysID,
			Bounty:        r.Bounty,
			Abstract:      true,
		})
	}
}

// splitKillsByDamage names the pilot credited with each of n kills: each participant's share of n
// in proportion to its weight, rounded by largest remainder (ties to the earlier participant), the
// heaviest hitters' kills first. With no weight at all every kill goes to the first participant.
// Pure.
func splitKillsByDamage(parts []bountyShare, n int) []int64 {
	out := make([]int64, 0, n)
	if n <= 0 || len(parts) == 0 {
		return out
	}
	var total float64
	for _, p := range parts {
		if p.Weight > 0 {
			total += p.Weight
		}
	}
	if total <= 0 {
		for i := 0; i < n; i++ {
			out = append(out, parts[0].CharID)
		}
		return out
	}
	count := make([]int, len(parts))
	frac := make([]float64, len(parts))
	given := 0
	for i, p := range parts {
		if p.Weight <= 0 {
			frac[i] = -1
			continue
		}
		exact := float64(n) * p.Weight / total
		count[i] = int(exact)
		frac[i] = exact - float64(count[i])
		given += count[i]
	}
	for ; given < n; given++ {
		best := -1
		for i := range parts {
			if frac[i] >= 0 && (best < 0 || frac[i] > frac[best]) {
				best = i
			}
		}
		count[best]++
		frac[best] = -1
	}
	order := make([]int, len(parts))
	for i := range order {
		order[i] = i
	}
	sort.SliceStable(order, func(a, b int) bool { return parts[order[a]].Weight > parts[order[b]].Weight })
	for _, i := range order {
		for k := 0; k < count[i]; k++ {
			out = append(out, parts[i].CharID)
		}
	}
	return out
}

// emitOreMined reports ore landing in a bot's hold.
func (m *Mod) emitOreMined(ctx context.Context, charID, typeID, units int64, volume float64, sysID int64, abstract bool) {
	if units <= 0 || !evedb.WorldEventsWanted() {
		return
	}
	evedb.EmitWorldEvent(evedb.OreMinedEvent{
		At:            clock.Now(),
		CharID:        charID,
		TypeID:        typeID,
		GroupID:       m.typeGroupOf(ctx, typeID),
		Units:         units,
		Volume:        volume,
		SolarSystemID: sysID,
		Abstract:      abstract,
	})
}
