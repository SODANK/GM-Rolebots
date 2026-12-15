package rolebots

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
)

// Security escorts for mining: every mining op, a chair's or a bot CEO's, may invite members of its
// own corporation's Security division to fly with it as combat escorts. They join as RoleEscort
// (with no lending corporation), on top of the op's mining seats, and fly gangPlanPatrol: in the
// op's system, hunting the rats on its belts and sitting on the miners' belt when there are none
// (gangPatrolStep). Asked at formation (formFleetAround) and again while the op works
// (topUpMiningOps), so a Security member who comes free mid-op can still join it.

// miningEscortMax is the most Security escorts one mining op asks for.
const miningEscortMax = 3

// miningEscortWant is how many Security escorts a mining op asks for: one per four of its mining
// pilots (the commander included), at least one, at most miningEscortMax, less the guns it already
// has. Pure.
func miningEscortWant(miners, guns int) int {
	if miners <= 0 {
		return 0
	}
	want := min(miningEscortMax, max(1, (miners+3)/4))
	return max(0, want-guns)
}

// isGunRole reports whether a member's seat is a gun on a mining op. Pure.
func isGunRole(role string) bool {
	switch role {
	case RoleCombat, RoleHunter, RoleTackler, RoleEscort:
		return true
	}
	return false
}

// oreWorkSeatBarred reports whether a pilot of arm a is kept off a seat of role on an op of
// activity: a mining op's working seats (miner, hauler, booster) are never Security's. Security
// flies with a mining op as its guns only, a gun seat or an escort. Pure.
func oreWorkSeatBarred(activity, role string, a corpArm) bool {
	return a == armSecurity && fleetAttributesOre(activity) && !isGunRole(role)
}

// recruitGuns counts the guns among a formation's picks. Pure.
func recruitGuns(recruits []gangRecruitPick) int {
	n := 0
	for _, r := range recruits {
		if isGunRole(r.role) {
			n++
		}
	}
	return n
}

// gangRecruitSecurityEscorts asks up to want members of the commander's corporation's Security
// division to escort a mining op: in reach, not in a fleet, able to fly a gun seat, those who can
// come now first, then the nearest. skip is pilots already picked.
func (m *Mod) gangRecruitSecurityEscorts(ctx context.Context, lb *botRun, want int, skip []gangRecruitPick) ([]gangRecruitPick, error) {
	if want <= 0 || lb == nil || lb.CorpID == 0 {
		return nil, nil
	}
	taken := map[int64]bool{}
	for _, p := range skip {
		taken[p.charID] = true
	}
	rows, err := m.db.QueryContext(ctx, `
		SELECT b.characterID, c.characterName, c.solarSystemID, COALESCE(s.phase, ''), COALESCE(s.data, '')
		  FROM rolebot_characters b
		  JOIN character_ c ON c.characterID = b.characterID
		  JOIN rolebot_corp_arm_members a ON a.characterID = b.characterID AND a.corporationID = c.corporationID AND a.arm = ?
		  LEFT JOIN rolebot_gang_members gm ON gm.characterID = b.characterID
		  LEFT JOIN rolebot_state s ON s.characterID = b.characterID
		 WHERE b.enabled = 1 AND gm.characterID IS NULL
		   AND COALESCE(s.halted, 0) = 0 AND b.characterID <> ? AND c.corporationID = ?`,
		string(armSecurity), lb.CharID, lb.CorpID)
	if err != nil {
		return nil, fmt.Errorf("gangRecruitSecurityEscorts: %w", err)
	}
	type cand struct {
		charID, systemID int64
		name             string
		jumps            int
		free             bool
	}
	var cands []cand
	now := clock.Unix()
	for rows.Next() {
		var c cand
		var phase, blob string
		if rows.Scan(&c.charID, &c.name, &c.systemID, &phase, &blob) != nil || taken[c.charID] {
			continue
		}
		st := &SimState{Phase: phase}
		if blob != "" {
			_ = json.Unmarshal([]byte(blob), &st.Data)
		}
		c.free = interruptibleState(st)
		if st.Data.GangUnfitUntil > now || (!c.free && !RecruitBusy()) {
			continue
		}
		cands = append(cands, c)
	}
	rows.Close()
	if len(cands) == 0 {
		return nil, nil
	}
	u, err := m.universe(ctx)
	if err != nil {
		return nil, err
	}
	reach := gangReachMap(u, lb.SystemID, gangRecruitMaxJumps)
	kept := cands[:0]
	for _, c := range cands {
		j, ok := reach[c.systemID]
		if !ok || popIsOffline(c.charID) {
			continue
		}
		c.jumps = j
		kept = append(kept, c)
	}
	sort.SliceStable(kept, func(i, j int) bool {
		if kept[i].free != kept[j].free {
			return kept[i].free
		}
		return kept[i].jumps < kept[j].jumps
	})
	var picks []gangRecruitPick
	for _, c := range kept {
		if len(picks) >= want {
			break
		}
		if ok, err := m.canWorkJob(ctx, c.charID, JobCombat); err != nil || !ok {
			continue
		}
		// The seat test every pick gets: an escort with no gunboat is excused on its first step.
		if !m.recruitSeatOK(ctx, c.charID, seatActivityFor(ActMining, RoleEscort), seatSpec{}) {
			continue
		}
		picks = append(picks, gangRecruitPick{charID: c.charID, name: c.name, role: RoleEscort, jumps: c.jumps})
	}
	return picks, nil
}

// gangRoleCounts is how many of a fleet's members fly a gun seat and how many work the op.
func (m *Mod) gangRoleCounts(ctx context.Context, gangID int64) (workers, guns int, err error) {
	mems, err := gangMembers(ctx, m.db, gangID)
	if err != nil {
		return 0, 0, err
	}
	for _, mem := range mems {
		if isGunRole(mem.Role) {
			guns++
		} else {
			workers++
		}
	}
	return workers, guns, nil
}
