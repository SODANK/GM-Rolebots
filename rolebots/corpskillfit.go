package rolebots

import (
	"context"
	"strings"
)

// What a member is suited for, read off its skills: the department its skill points lean to. The
// Characters page of the Management desk shows it beside the division picker. Skills are entity
// rows (flag 7 or 61) of category 16, attribute 276 carrying the points; a row with none is a fresh
// level 1, 250 SP (as statSkillPoints). The groups are the ones this database ships (Apocrypha):
// Gunnery 255, Missile Launcher Operation 256, Spaceship Command 257, Leadership 258, Corporation
// Management 266, Learning 267, Industry 268, Mechanic 269, Science 270, Engineering 271,
// Electronics 272, Drones 273, Trade 274, Navigation 275, Social 278.

const (
	skGunnery    = 255
	skMissiles   = 256
	skSpaceship  = 257
	skLeadership = 258
	skCorpMgmt   = 266
	skIndustry   = 268
	skMechanic   = 269
	skScience    = 270
	skDrones     = 273
	skTrade      = 274
	skSocial     = 278
)

// skillFit is a member's leaning: the department most of its counted skill points serve, the share
// of them it holds, and the points counted in all.
type skillFit struct {
	Best  corpArm
	Share float64
	SP    int64
}

// skillDept is the department a skill serves, "" for a skill every pilot trains whatever it does
// (Engineering, Electronics, Navigation, Learning, the plain hull and command skills). Pure.
func skillDept(groupID int, name string) corpArm {
	has := func(subs ...string) bool {
		for _, s := range subs {
			if strings.Contains(name, s) {
				return true
			}
		}
		return false
	}
	switch groupID {
	case skGunnery, skMissiles, skDrones:
		return armSecurity
	case skMechanic:
		if has("Construction") {
			return armIndustry
		}
		return armSecurity
	case skLeadership:
		if has("Mining") {
			return armMining
		}
		return armSecurity
	case skIndustry:
		if has("Mining", "Processing", "Refin", "Harvesting", "Scrapmetal") {
			return armMining
		}
		return armIndustry
	case skScience:
		return armResearch
	case skTrade:
		if has("Freight") {
			return armInfrastructure
		}
		return armSales
	case skSocial:
		return armSales
	case skCorpMgmt:
		switch {
		case has("Anchoring", "Starbase"):
			return armInfrastructure
		case has("Factory"):
			return armIndustry
		case has("Refinery"):
			return armMining
		case has("Science Officer"):
			return armResearch
		}
		return "" // the member-limit ladder and the rest: every CEO's, no department's
	case skSpaceship:
		switch {
		case has("Mining Barge", "Exhumers"):
			return armMining
		case has("Industrial", "Freighter", "Transport"):
			return armInfrastructure
		case name == "Spaceship Command" || name == "Advanced Spaceship Command" || has("Capital Ships"):
			return ""
		}
		return armSecurity
	}
	return ""
}

// bestFit picks the department with the most points; a tie goes to the one first in armOrder.
// Pure.
func bestFit(byArm map[corpArm]int64) skillFit {
	var fit skillFit
	var best int64
	for _, a := range armOrder {
		v := byArm[a]
		fit.SP += v
		if v > best {
			best, fit.Best = v, a
		}
	}
	if fit.SP > 0 {
		fit.Share = float64(best) / float64(fit.SP)
	}
	return fit
}

// skillFitOf is every member's leaning, in one read. Best effort: a member that cannot be read is
// left out.
func (m *Mod) skillFitOf(ctx context.Context, corpID int64) map[int64]skillFit {
	out := map[int64]skillFit{}
	rows, err := m.db.QueryContext(ctx, `
		SELECT e.ownerID, g.groupID, t.typeName, COALESCE(SUM(COALESCE(ea.valueInt, 250)), 0)
		  FROM character_ ch
		  JOIN entity    e ON e.ownerID  = ch.characterID
		  JOIN invTypes  t ON t.typeID   = e.typeID
		  JOIN invGroups g ON g.groupID  = t.groupID
		  LEFT JOIN entity_attributes ea
		         ON ea.itemID = e.itemID AND ea.attributeID = ?
		 WHERE ch.corporationID = ? AND g.categoryID = 16 AND e.flag IN (7, 61)
		 GROUP BY e.ownerID, g.groupID, t.typeName`, attrSkillPoints, corpID)
	if err != nil {
		return out
	}
	defer rows.Close()
	sums := map[int64]map[corpArm]int64{}
	for rows.Next() {
		var id, sp int64
		var group int
		var name string
		if rows.Scan(&id, &group, &name, &sp) != nil {
			continue
		}
		a := skillDept(group, name)
		if a == "" {
			continue
		}
		if sums[id] == nil {
			sums[id] = map[corpArm]int64{}
		}
		sums[id][a] += sp
	}
	for id, byArm := range sums {
		out[id] = bestFit(byArm)
	}
	return out
}
