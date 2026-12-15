package rolebots

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"

	evedb "gurimoon/db"
	"gurimoon/esp"
)

// The one-time move from the old hangars to the fixed layout (corphangarlayout.go).
//
// Earlier builds gave each corporation Materials, Blueprint Library and Production in 1 to 3, Trade
// in 5 when it traded, and lent whatever was left to the Armory, the Fleet Yard and Spoils
// (rolebot_corp_divisions). Hangar 4 was the Armory in one corporation and Spoils in the next, so
// every stack is placed by what its old hangar was for as well as by what it is. All targets are
// worked out first and written together, because the hangars swap meaning: moving one division at a
// time would move the same goods twice.
//
// Open orders that name a hangar (requisitions, haul legs, build orders, running jobs, sign-outs)
// are rewritten in the same transaction. Every stack's old and new hangar stays in
// rolebot_hangar_migration, so the goods can be put back:
//
//	UPDATE entity e JOIN rolebot_hangar_migration m ON m.itemID = e.itemID
//	   SET e.flag = m.oldFlag WHERE e.flag = m.newFlag
//
// Runs once, at boot and before any desk does; a server setting marks it done. A person's
// corporation moves with the rest, because the bots in it use the new hangars from their first
// minute, and its CEO gets a letter (hangarLetter).

const settingHangarLayoutDone = "rolebots.migrate.hangarLayout"

// oldUse is what an old division was used for.
type oldUse string

const (
	oldMaterials oldUse = "materials"
	oldLibrary   oldUse = "library"
	oldProduct   oldUse = "product"
	oldTrade     oldUse = "trade"
	oldArmory    oldUse = "armory"
	oldYard      oldUse = "yard"
	oldSpoils    oldUse = "spoils"
)

// oldLayout is one corporation's old divisions, by number.
type oldLayout map[int][]oldUse

// oldLayoutOf is the layout an old corporation ran: what it lent out, over the desks' own hangars.
// Division 6 is Logistics under both builds and never appears; 4 and 7 appear only when lent. Pure.
func oldLayoutOf(lent map[int][]oldUse) oldLayout {
	out := oldLayout{1: {oldMaterials}, 2: {oldLibrary}, 3: {oldProduct}, 5: {oldTrade}}
	for d, uses := range lent {
		if d >= 1 && d <= 7 && d != 6 && len(uses) > 0 {
			out[d] = uses
		}
	}
	return out
}

// fleet reports whether a division held the pilots' ships and fittings.
func (l oldLayout) fleet(div int) bool {
	return slices.Contains(l[div], oldArmory) || slices.Contains(l[div], oldYard)
}

// oldStack is what placing a stack needs to know.
type oldStack struct {
	hangarItem
	Assembled bool // an assembled ship
	Input     bool // some blueprint is built from it
	Fitted    bool // the corporation has ordered it for its kits
}

// newHangarFor is where a stack from an old division goes; 0 leaves it where it is. Pure.
func newHangarFor(l oldLayout, div int, s oldStack) int64 {
	if div == 6 || (div == corpDivFreeNo && len(l[div]) == 0) {
		return 0
	}
	if s.Print() {
		if slices.Equal(l[div], []oldUse{oldTrade}) {
			return corpDivSales // bought to resell
		}
		return printDivision(s.Copy)
	}
	switch {
	case l.fleet(div):
		if s.Bulk() {
			return corpDivIndustry
		}
		// A hangar the fleet shared with Spoils holds loot too.
		shared := slices.Contains(l[div], oldSpoils)
		if s.Assembled || (s.Gear() && (!shared || s.Fitted)) {
			return corpDivYard
		}
		return corpDivSales
	case slices.Contains(l[div], oldSpoils), slices.Contains(l[div], oldTrade):
		return corpDivSales
	}
	// Materials, the library, Production and a hangar nobody had: what the builders use goes to
	// Industry, the rest was bought for somebody or built for sale.
	if s.Bulk() || (s.Input && !s.Gear()) {
		return corpDivIndustry
	}
	return corpDivSales
}

// newOrderFlag is where an open order that named an old division now delivers. An order for
// Materials or the library keeps its department whatever the goods are. Pure.
func newOrderFlag(l oldLayout, flag int64, s oldStack) int64 {
	div := flagDiv(flag)
	if div == 0 || div == 6 || (div == corpDivFreeNo && len(l[div]) == 0) {
		return flag
	}
	s.Fitted = true // an order for the fleet's hangar is the fleet's
	if !s.Print() && !l.fleet(div) && (slices.Contains(l[div], oldMaterials) || slices.Contains(l[div], oldLibrary)) {
		return corpDivIndustry
	}
	if !s.Print() && l.fleet(div) {
		return corpDivYard
	}
	return newHangarFor(l, div, s)
}

// hangarMigration is the migration's working set.
type hangarMigration struct {
	tx      *sql.Tx
	layouts map[int64]oldLayout
	types   map[int64]hangarItem
	input   map[int64]bool
	fitted  map[[2]int64]bool // corporation, type
}

func (h *hangarMigration) stack(corpID, typeID int64, isCopy bool) oldStack {
	it := h.types[typeID]
	it.TypeID, it.Copy = typeID, isCopy
	return oldStack{hangarItem: it, Input: h.input[typeID], Fitted: h.fitted[[2]int64{corpID, typeID}]}
}

// rows reads a whole result before returning, so the transaction's one connection is free again.
func (h *hangarMigration) rows(ctx context.Context, n int, query string, args ...any) ([][]sql.NullString, error) {
	r, err := h.tx.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	var out [][]sql.NullString
	for r.Next() {
		row := make([]sql.NullString, n)
		ptr := make([]any, n)
		for i := range row {
			ptr[i] = &row[i]
		}
		if err := r.Scan(ptr...); err != nil {
			return nil, err
		}
		out = append(out, row)
	}
	return out, r.Err()
}

func cellInt(c sql.NullString) int64 {
	n, _ := strconv.ParseInt(c.String, 10, 64)
	return n
}

// migrateHangarLayout moves every corporation the module manages onto the fixed layout, once.
func migrateHangarLayout(ctx context.Context, db *sql.DB) error {
	if _, done, err := evedb.GetServerSetting(ctx, db, settingHangarLayoutDone); err != nil || done {
		return err
	}
	for _, t := range []string{"entity", "crpoffices", "invTypes", "invBlueprints", "ramJobs", "tl2materialsfortypewithactivity"} {
		if ok, err := haveTable(ctx, db, t); err != nil || !ok {
			return err // not a game database yet: nothing to move
		}
	}
	if _, err := db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS rolebot_hangar_migration (
		itemID        BIGINT NOT NULL,
		corporationID BIGINT NOT NULL,
		typeID        BIGINT NOT NULL,
		oldFlag       INT NOT NULL,
		newFlag       INT NOT NULL,
		PRIMARY KEY (itemID),
		KEY idx_hangar_migration_corp (corporationID)
	)`); err != nil {
		return fmt.Errorf("migrateHangarLayout: %w", err)
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	h := &hangarMigration{tx: tx}
	for _, step := range []struct {
		name string
		run  func(context.Context) error
	}{
		{"read", h.read}, {"stock", h.moveStock}, {"requisitions", h.moveRequisitions},
		{"work orders", h.moveWork}, {"jobs", h.moveJobs}, {"hauls", h.moveHauls},
		{"factory moves", h.moveFactoryMoves}, {"sign-outs", h.moveSignouts}, {"names", h.rename},
	} {
		if err := step.run(ctx); err != nil {
			return fmt.Errorf("migrateHangarLayout: %s: %w", step.name, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("migrateHangarLayout: %w", err)
	}
	rlogf("rolebots: moved %d corporations to the fixed hangar layout", len(h.layouts))
	return evedb.SetServerSetting(ctx, db, settingHangarLayoutDone, "1")
}

// read loads who is moved and what the items are.
func (h *hangarMigration) read(ctx context.Context) error {
	lent := map[int64]map[int][]oldUse{}
	rows, err := h.rows(ctx, 1, `
		SELECT DISTINCT o.corporationID FROM crpoffices o
		 WHERE o.corporationID IN (SELECT corporationID FROM rolebot_corps)
		    OR o.corporationID IN (SELECT corporationID FROM rolebot_corp_divisions)
		    OR o.corporationID IN (SELECT corporationID FROM rolebot_corp_library)`)
	if err != nil {
		return err
	}
	for _, r := range rows {
		lent[cellInt(r[0])] = map[int][]oldUse{}
	}
	rows, err = h.rows(ctx, 3, `SELECT corporationID, division, purpose FROM rolebot_corp_divisions ORDER BY purpose`)
	if err != nil {
		return err
	}
	for _, r := range rows {
		corpID, d := cellInt(r[0]), int(cellInt(r[1]))
		if lent[corpID] == nil {
			lent[corpID] = map[int][]oldUse{}
		}
		lent[corpID][d] = append(lent[corpID][d], oldUse(r[2].String))
	}
	h.layouts = make(map[int64]oldLayout, len(lent))
	for corpID, l := range lent {
		h.layouts[corpID] = oldLayoutOf(l)
	}

	h.types, h.input, h.fitted = map[int64]hangarItem{}, map[int64]bool{}, map[[2]int64]bool{}
	rows, err = h.rows(ctx, 3, `SELECT t.typeID, t.groupID, g.categoryID FROM invTypes t JOIN invGroups g ON g.groupID = t.groupID`)
	if err != nil {
		return err
	}
	for _, r := range rows {
		h.types[cellInt(r[0])] = hangarItem{GroupID: cellInt(r[1]), CatID: cellInt(r[2])}
	}
	if rows, err = h.rows(ctx, 1, `SELECT DISTINCT requiredTypeID FROM tl2materialsfortypewithactivity WHERE activity = 1`); err != nil {
		return err
	}
	for _, r := range rows {
		h.input[cellInt(r[0])] = true
	}
	// What the corporation ever ordered for a hangar the fleet held.
	if rows, err = h.rows(ctx, 3, `SELECT DISTINCT corporationID, destFlag, typeID FROM rolebot_corp_requisition`); err != nil {
		return err
	}
	for _, r := range rows {
		if corpID := cellInt(r[0]); h.layouts[corpID].fleet(flagDiv(cellInt(r[1]))) {
			h.fitted[[2]int64{corpID, cellInt(r[2])}] = true
		}
	}
	return nil
}

// moveStock refiles everything in the offices.
func (h *hangarMigration) moveStock(ctx context.Context) error {
	rows, err := h.rows(ctx, 6, `
		SELECT o.corporationID, e.itemID, e.typeID, e.flag, e.singleton, COALESCE(b.copy, 0)
		  FROM crpoffices o
		  JOIN entity e ON e.locationID = o.itemID AND e.ownerID = o.corporationID
		  LEFT JOIN invBlueprints b ON b.blueprintID = e.itemID
		 WHERE e.flag IN (4, 116, 117, 118, 119, 121)`)
	if err != nil {
		return err
	}
	const chunk = 500
	var args []any
	flush := func() error {
		if len(args) == 0 {
			return nil
		}
		n := len(args) / 5
		_, err := h.tx.ExecContext(ctx, `
			INSERT INTO rolebot_hangar_migration (itemID, corporationID, typeID, oldFlag, newFlag) VALUES `+
			strings.TrimSuffix(strings.Repeat("(?,?,?,?,?),", n), ",")+`
			ON DUPLICATE KEY UPDATE corporationID = VALUES(corporationID), typeID = VALUES(typeID),
			       oldFlag = VALUES(oldFlag), newFlag = VALUES(newFlag)`, args...)
		args = args[:0]
		return err
	}
	for _, r := range rows {
		corpID := cellInt(r[0])
		l, ok := h.layouts[corpID]
		if !ok {
			continue
		}
		typeID, flag := cellInt(r[2]), cellInt(r[3])
		s := h.stack(corpID, typeID, cellInt(r[5]) != 0)
		s.Assembled = s.CatID == catShip && cellInt(r[4]) != 0
		to := newHangarFor(l, flagDiv(flag), s)
		if to == 0 || to == flag {
			continue
		}
		args = append(args, cellInt(r[1]), corpID, typeID, flag, to)
		if len(args) >= 5*chunk {
			if err := flush(); err != nil {
				return err
			}
		}
	}
	if err := flush(); err != nil {
		return err
	}
	_, err = h.tx.ExecContext(ctx, `
		UPDATE rolebot_hangar_migration m
		  JOIN entity e     ON e.itemID = m.itemID AND e.ownerID = m.corporationID AND e.flag = m.oldFlag
		  JOIN crpoffices o ON o.itemID = e.locationID
		   SET e.flag = m.newFlag`)
	return err
}

// moveRequisitions points open lines, and the Trade desk's closed ones (what Sales knows its stock
// by), at the new hangars.
func (h *hangarMigration) moveRequisitions(ctx context.Context) error {
	rows, err := h.rows(ctx, 4, `
		SELECT reqID, corporationID, typeID, destFlag FROM rolebot_corp_requisition
		 WHERE status NOT IN ('done', 'void') OR requester = ?`, reqTrade)
	if err != nil {
		return err
	}
	return h.reflag(ctx, rows, func(corpID, typeID, flag int64) int64 {
		return newOrderFlag(h.layouts[corpID], flag, h.stack(corpID, typeID, false))
	}, `UPDATE rolebot_corp_requisition SET destFlag = ? WHERE reqID = ?`)
}

// reflag rewrites one flag column: rows are key, corporation, type, flag.
func (h *hangarMigration) reflag(ctx context.Context, rows [][]sql.NullString,
	to func(corpID, typeID, flag int64) int64, update string) error {
	for _, r := range rows {
		corpID, flag := cellInt(r[1]), cellInt(r[3])
		if h.layouts[corpID] == nil || flagDiv(flag) == 0 {
			continue
		}
		next := to(corpID, cellInt(r[2]), flag)
		if next == 0 || next == flag {
			continue
		}
		if _, err := h.tx.ExecContext(ctx, update, next, cellInt(r[0])); err != nil {
			return err
		}
	}
	return nil
}

func (h *hangarMigration) moveWork(ctx context.Context) error {
	rows, err := h.rows(ctx, 5, `
		SELECT workID, corporationID, IF(kind = ?, bpTypeID, productTypeID), destFlag, kind = ? FROM rolebot_corp_work
		 WHERE status = 'open' AND destFlag <> 0`, workKindCopy, workKindCopy)
	if err != nil {
		return err
	}
	for _, r := range rows {
		corpID, isCopy := cellInt(r[1]), cellInt(r[4]) != 0
		if err := h.reflag(ctx, [][]sql.NullString{r}, func(_, typeID, flag int64) int64 {
			return newOrderFlag(h.layouts[corpID], flag, h.stack(corpID, typeID, isCopy))
		}, `UPDATE rolebot_corp_work SET destFlag = ? WHERE workID = ?`); err != nil {
			return err
		}
	}
	return nil
}

// moveJobs is the running jobs: where the print goes back to and where the output lands.
func (h *hangarMigration) moveJobs(ctx context.Context) error {
	rows, err := h.rows(ctx, 7, `
		SELECT j.jobID, j.ownerID, j.outputTypeID, j.outputFlag, j.bpFlag, j.activityID, COALESCE(b.copy, 0)
		  FROM ramJobs j LEFT JOIN invBlueprints b ON b.blueprintID = j.installedItemID
		 WHERE j.completedStatusID = 0`)
	if err != nil {
		return err
	}
	for _, r := range rows {
		corpID := cellInt(r[1])
		l := h.layouts[corpID]
		if l == nil {
			continue
		}
		out, bp, activity := cellInt(r[3]), cellInt(r[4]), cellInt(r[5])
		shelf := printDivision(cellInt(r[6]) != 0)
		nextBP := bp
		if d := flagDiv(bp); d > 0 && newHangarFor(l, d, oldStack{hangarItem: hangarItem{CatID: catBlueprint}}) != 0 {
			nextBP = shelf
		}
		nextOut := out
		if flagDiv(out) > 0 {
			switch activity {
			case ramActivityPEResearch, ramActivityMEResearch:
				nextOut = nextBP
			case ramActivityCopying:
				nextOut = corpDivCopies
			default:
				if to := newOrderFlag(l, out, h.stack(corpID, cellInt(r[2]), false)); to != 0 {
					nextOut = to
				}
			}
		}
		if nextBP == bp && nextOut == out {
			continue
		}
		if _, err := h.tx.ExecContext(ctx, `UPDATE ramJobs SET bpFlag = ?, outputFlag = ? WHERE jobID = ?`,
			nextBP, nextOut, cellInt(r[0])); err != nil {
			return err
		}
	}
	return nil
}

// moveHauls is the open haul legs: where each line is fetched from, and where the load goes.
func (h *hangarMigration) moveHauls(ctx context.Context) error {
	rows, err := h.rows(ctx, 6, `
		SELECT legID, corporationID, fromKind, fromFlag, toFlag, COALESCE(items, '') FROM rolebot_corp_haul
		 WHERE status IN ('open', 'claimed', 'contract')`)
	if err != nil {
		return err
	}
	for _, r := range rows {
		corpID := cellInt(r[1])
		l := h.layouts[corpID]
		if l == nil {
			continue
		}
		from, to := cellInt(r[3]), cellInt(r[4])
		var items []haulItem
		if r[5].String != "" && json.Unmarshal([]byte(r[5].String), &items) != nil {
			continue
		}
		nextFrom, nextTo := haulFlags(l, r[2].String == haulFromOffice, from, to, items,
			func(it haulItem) oldStack { return h.stack(corpID, it.TypeID, it.CopyOnly) })
		js, err := json.Marshal(items)
		if err != nil {
			return err
		}
		if _, err := h.tx.ExecContext(ctx, `UPDATE rolebot_corp_haul SET fromFlag = ?, toFlag = ?, items = ? WHERE legID = ?`,
			nextFrom, nextTo, string(js), cellInt(r[0])); err != nil {
			return err
		}
	}
	return nil
}

// haulFlags rewrites one leg's lines in place and answers its new source and destination. A leg
// fetched from an office finds each line where newHangarFor put it. Pure.
func haulFlags(l oldLayout, fromOffice bool, from, to int64, items []haulItem, stack func(haulItem) oldStack) (int64, int64) {
	nextFrom, nextTo := from, to
	for i := range items {
		s := stack(items[i])
		if fromOffice {
			f := items[i].Flag
			if f < 0 {
				f = from
			}
			if d := flagDiv(f); d > 0 {
				s := s
				s.Fitted = true
				if n := newHangarFor(l, d, s); n != 0 {
					items[i].Flag = n
					if f == from {
						nextFrom = n
					}
				}
			}
		}
		if i == 0 && flagDiv(to) > 0 {
			nextTo = newOrderFlag(l, to, s)
		}
	}
	return nextFrom, nextTo
}

// moveFactoryMoves is stock already in a carrier's hold on its way to a new factory.
func (h *hangarMigration) moveFactoryMoves(ctx context.Context) error {
	rows, err := h.rows(ctx, 3, `
		SELECT corporationID, fromOfficeID, carrying FROM rolebot_corp_moves
		 WHERE status = 'open' AND COALESCE(carrying, '') NOT IN ('', 'null', '[]')`)
	if err != nil {
		return err
	}
	for _, r := range rows {
		corpID := cellInt(r[0])
		l := h.layouts[corpID]
		var items []movedItem
		if l == nil || json.Unmarshal([]byte(r[2].String), &items) != nil {
			continue
		}
		for i := range items {
			got, err := h.rows(ctx, 2, `
				SELECT e.typeID, COALESCE(b.copy, 0) FROM entity e LEFT JOIN invBlueprints b ON b.blueprintID = e.itemID
				 WHERE e.itemID = ?`, items[i].ItemID)
			if err != nil {
				return err
			}
			if len(got) == 0 {
				continue
			}
			if n := newHangarFor(l, flagDiv(items[i].Flag), h.stack(corpID, cellInt(got[0][0]), cellInt(got[0][1]) != 0)); n != 0 {
				items[i].Flag = n
			}
		}
		js, err := json.Marshal(items)
		if err != nil {
			return err
		}
		if _, err := h.tx.ExecContext(ctx, `UPDATE rolebot_corp_moves SET carrying = ? WHERE corporationID = ? AND fromOfficeID = ?`,
			string(js), corpID, cellInt(r[1])); err != nil {
			return err
		}
	}
	return nil
}

func (h *hangarMigration) moveSignouts(ctx context.Context) error {
	rows, err := h.rows(ctx, 4, `SELECT signoutID, corporationID, typeID, division FROM rolebot_corp_signout WHERE status = 'open'`)
	if err != nil {
		return err
	}
	for _, r := range rows {
		corpID, div := cellInt(r[1]), int(cellInt(r[3]))
		l := h.layouts[corpID]
		if l == nil || div <= 0 {
			continue
		}
		to := flagDiv(newOrderFlag(l, divFlag(div), h.stack(corpID, cellInt(r[2]), false)))
		if to == 0 || to == div {
			continue
		}
		if _, err := h.tx.ExecContext(ctx, `UPDATE rolebot_corp_signout SET division = ? WHERE signoutID = ?`, to, cellInt(r[0])); err != nil {
			return err
		}
	}
	return nil
}

// rename writes the new names over the module's old ones, and marks the people who are owed the letter.
func (h *hangarMigration) rename(ctx context.Context) error {
	for corpID := range h.layouts {
		rows, err := h.rows(ctx, 7, `
			SELECT division1, division2, division3, division4, division5, division6, division7
			  FROM corporation WHERE corporationID = ?`, corpID)
		if err != nil {
			return err
		}
		if len(rows) == 0 {
			continue
		}
		names := map[int]string{}
		for i, c := range rows[0] {
			if c.String != "" {
				names[i+1] = c.String
			}
		}
		for d, want := range hangarNameChanges(names, false) {
			if _, err := h.tx.ExecContext(ctx,
				fmt.Sprintf(`UPDATE corporation SET division%d = NULLIF(?, '') WHERE corporationID = ?`, d), want, corpID); err != nil {
				return err
			}
		}
		if _, err := h.tx.ExecContext(ctx, `
			INSERT INTO rolebot_corp_policy (corporationID, hangarLetter)
			SELECT corporationID, 1 FROM corporation
			 WHERE corporationID = ? AND ceoID NOT IN (SELECT characterID FROM rolebot_characters)
			ON DUPLICATE KEY UPDATE hangarLetter = 1`, corpID); err != nil {
			return err
		}
	}
	return nil
}

// hangarLetter tells a person in the chair, once, that the hangars were rearranged and what moved.
func (m *Mod) hangarLetter(ctx context.Context, c *corpCEO) {
	ceo, human := humanChaired(c.CorpID)
	if !human || ceo == 0 {
		return
	}
	res, err := m.db.ExecContext(ctx,
		`UPDATE rolebot_corp_policy SET hangarLetter = 0 WHERE corporationID = ? AND hangarLetter = 1`, c.CorpID)
	if err != nil {
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return
	}
	moved := map[[2]int64]int{}
	rows, err := m.db.QueryContext(ctx, `
		SELECT oldFlag, newFlag, COUNT(*) FROM rolebot_hangar_migration WHERE corporationID = ? GROUP BY oldFlag, newFlag`, c.CorpID)
	if err != nil {
		return
	}
	for rows.Next() {
		var f, t int64
		var n int
		if rows.Scan(&f, &t, &n) == nil {
			moved[[2]int64{f, t}] = n
		}
	}
	rows.Close()
	names, _ := m.divisionNames(ctx, c.CorpID)
	from, hat := m.armLetterFrom(ctx, c)
	m.mailPilot(ctx, ceo, from, "Our hangars have been rearranged",
		hangarLetterBody(names, moved)+m.signature(ctx, from, hat, m.corpNameOf(ctx, c.CorpID)))
}

// hangarLetterBody is the letter: the new hangars, what moved, and what to press. Pure.
func hangarLetterBody(names map[int]string, moved map[[2]int64]int) string {
	var b strings.Builder
	b.WriteString("Every corporation now lays its hangars out the same way. What we buy arrives in hangar 1 and we sell only from there.<br><br>")
	for d := 1; d <= 7; d++ {
		fmt.Fprintf(&b, "%d. <b>%s</b>: %s<br>", d, esp.IGBText(divDisplayName(d, names[d])), esp.IGBText(hangarHolds[d]))
	}
	keys := make([][2]int64, 0, len(moved))
	for k := range moved {
		keys = append(keys, k)
	}
	slices.SortFunc(keys, func(a, c [2]int64) int {
		if a[0] != c[0] {
			return flagDiv(a[0]) - flagDiv(c[0])
		}
		return flagDiv(a[1]) - flagDiv(c[1])
	})
	if len(keys) > 0 {
		b.WriteString("<br>What was moved:<br>")
		for _, k := range keys {
			fmt.Fprintf(&b, "%s from hangar %d to hangar %d<br>", countOf(moved[k], "stack"), flagDiv(k[0]), flagDiv(k[1]))
		}
	}
	b.WriteString("<br>Nothing was sold or destroyed. A hangar you named yourself kept its name. " +
		"To put names, goods and roles in order at any time, open the Corporation page in Management and press <b>Set up hangars</b>.<br><br>")
	return b.String()
}
