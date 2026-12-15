package rolebots

import (
	"context"

	"gurimoon/corp"
)

// Keeping the hangars: their names, the goods in them, and who may use them.
//
// The layout is fixed (corphangarlayout.go), so there is nothing to place. A bot CEO names the
// hangars and refreshes the members' roles in its turn (hangarUpkeep) and its Sales desk sorts them
// before it lists anything (ceoBusiness). A person's corporation has no such turn: the chair's pass
// does all three (chairHangars), with two switches for the CEO on the Management page
// (corphangarsetup.go), whether bots sort at all and whether cheap loot may be melted.

const (
	hangarNamesEverySec = 3600
	hangarSortEverySec  = 600
	hangarRolesEverySec = 1800
)

// hangarUpkeep names the module's hangars and brings every placed member's roles in line with its
// department's hangars, each at its own interval. A name a person chose is left alone.
func (m *Mod) hangarUpkeep(ctx context.Context, c *corpCEO) {
	if deskDue(c.CorpID, "hangar.names", hangarNamesEverySec) {
		if _, err := m.nameHangars(ctx, c.CorpID, m.corpNameOf(ctx, c.CorpID), false); err != nil {
			rlogf("rolebots: hangar names of corp %d: %v", c.CorpID, err)
		}
	}
	if deskDue(c.CorpID, "hangar.roles", hangarRolesEverySec) {
		if _, err := m.refreshArmRoles(ctx, c.CorpID); err != nil {
			rlogf("rolebots: hangar roles of corp %d: %v", c.CorpID, err)
		}
		if err := m.refreshIndustryRoles(ctx, c.CorpID); err != nil {
			rlogf("rolebots: industry desk roles of corp %d: %v", c.CorpID, err)
		}
	}
}

// chairHangars is the human chair's turn at the hangars: the upkeep every corporation gets, and the
// sorting a bot CEO's Sales desk would do.
func (m *Mod) chairHangars(ctx context.Context, c *corpCEO) {
	m.hangarLetter(ctx, c)
	m.hangarUpkeep(ctx, c)
	if deskDue(c.CorpID, "hangar.sort", hangarSortEverySec) {
		if m.sortsHangars(ctx, c.CorpID) {
			if _, err := m.sortHangars(ctx, c, hangarSortMax); err != nil {
				rlogf("rolebots: sorting hangars of corp %d: %v", c.CorpID, err)
			}
		} else {
			m.fileMarketFills(ctx, c) // what the bots bought for an order still goes to it
		}
	}
	// The chair's titles follow its members' divisions and ranks (corptitles.go), when it asked for it.
	if deskDue(c.CorpID, "chair.titles", hangarRolesEverySec) {
		m.syncCorpTitles(ctx, c.CorpID)
	}
}

// hangarSwitch reads one of the CEO's two hangar switches, def when it never set it.
func (m *Mod) hangarSwitch(ctx context.Context, corpID int64, col string, def bool) bool {
	v := -1
	_ = m.db.QueryRowContext(ctx,
		`SELECT `+col+` FROM rolebot_corp_policy WHERE corporationID = ?`, corpID).Scan(&v)
	if v < 0 {
		return def
	}
	return v != 0
}

// sortsHangars is whether the bots sort a corporation's hangars by themselves: yes unless its CEO
// said no.
func (m *Mod) sortsHangars(ctx context.Context, corpID int64) bool {
	return m.hangarSwitch(ctx, corpID, "hangarSort", true)
}

// meltsLoot is whether loot nobody would buy may be reprocessed. It destroys the items, so a
// person's corporation has to ask for it.
func (m *Mod) meltsLoot(ctx context.Context, corpID int64) bool {
	_, human := humanChaired(corpID)
	return m.hangarSwitch(ctx, corpID, "meltLoot", !human)
}

func (m *Mod) setHangarSwitches(ctx context.Context, corpID int64, sort, melt bool) error {
	_, err := m.db.ExecContext(ctx, `
		INSERT INTO rolebot_corp_policy (corporationID, hangarSort, meltLoot) VALUES (?, ?, ?)
		ON DUPLICATE KEY UPDATE hangarSort = VALUES(hangarSort), meltLoot = VALUES(meltLoot)`, corpID, sort, melt)
	return err
}

// hangarRoleState counts a corporation's members by how their roles stand against the hangars: ready
// hold everything their department works with, off are in a department but short of it, and none are
// in no department and so have no access.
func (m *Mod) hangarRoleState(ctx context.Context, corpID int64) (ready, off, none int) {
	members, err := m.corpMembers(ctx, corpID, 0)
	if err != nil {
		return 0, 0, 0
	}
	rows, _ := m.loadArmRows(ctx, corpID)
	atBase := map[int64]uint64{}
	if r, err := m.db.QueryContext(ctx, `
		SELECT r.characterID, COALESCE(r.rolesAtBase, 0) FROM chrCorporationRoles r
		  JOIN character_ c ON c.characterID = r.characterID
		 WHERE c.corporationID = ?`, corpID); err == nil {
		for r.Next() {
			var id int64
			var v uint64
			if r.Scan(&id, &v) == nil {
				atBase[id] = v
			}
		}
		r.Close()
	}
	for _, cm := range members {
		if !cm.Eligible() {
			continue
		}
		row, ok := rows[cm.CharID]
		if !ok || !validArm(row.Arm) {
			none++
			continue
		}
		want := m.stripGuardedTake(ctx, corpID, cm.CharID, armOwnRoles(row.Arm))
		if hangarRolesHeld(cm.Roles|atBase[cm.CharID], want) {
			ready++
		} else {
			off++
		}
	}
	return ready, off, none
}

// hangarRolesHeld reports whether roles cover want; a Director's cover everything. Pure.
func hangarRolesHeld(roles, want uint64) bool {
	return roles&corp.RoleDirector != 0 || roles&want == want
}

// refreshArmRoles brings every placed member's roles in line with their division's bundle, as it
// stands now: the hangars the division works, the tier. A bot CEO deals the departments weekly
// (ceoArms) and a person deals them by hand; this pass keeps the roles true in between. It touches only the bits an arm grants (armRoleDelta) and answers
// how many members it changed.
func (m *Mod) refreshArmRoles(ctx context.Context, corpID int64) (int, error) {
	members, err := m.corpMembers(ctx, corpID, 0)
	if err != nil {
		return 0, err
	}
	rows, err := m.loadArmRows(ctx, corpID)
	if err != nil {
		return 0, err
	}
	byID := map[int64]corpMember{}
	for _, cm := range members {
		byID[cm.CharID] = cm
	}
	pos := m.armPositions(ctx, corpID)
	benched := m.benchedBuilders(ctx, corpID)
	changed := 0
	for id, r := range rows {
		cm, ok := byID[id]
		if !ok || !cm.Eligible() || !validArm(r.Arm) {
			continue
		}
		tier := r.Tier
		if p, ok := pos[id]; ok && p.Arm == r.Arm && p.Tier > tier {
			tier = p.Tier
		}
		grant, err := m.applyArmRoles(ctx, cm, r.GrantMask, armPlacement{r.Arm, tier}, benched[id])
		if err != nil {
			return changed, err
		}
		if grant != r.GrantMask || tier != r.Tier {
			r.Tier, r.GrantMask = tier, grant
			if err := m.saveArmRow(ctx, r); err != nil {
				return changed, err
			}
			changed++
		}
	}
	if changed > 0 {
		m.refreshArmIndex(ctx)
	}
	return changed, nil
}
