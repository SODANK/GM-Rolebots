package rolebots

import (
	"context"
	"fmt"
	"strings"
	"sync"

	"gurimoon/destiny"
)

// The conflict layer: battles that last, anywhere on the map, as one record every tier reads.
//
// A battle is one system's fight between two sides. It is opened by whatever used to resolve a
// fight in one call (an ambush, a patrol engagement, a camp stop, a siege's fight stage), stepped
// by the aggregate arithmetic (conflict_math.go) on its own lane (conflict_tick.go), and closed
// when one side is gone. Pilots join while it runs and leave by dying, escaping or walking out;
// nobody is frozen in place for the whole fight.
//
// The record is authoritative. The abstract tick writes it; a projection born in the system
// reads it (who is on which side, the scene, each hull's EHP); a kill on a real grid is written
// back to it. It is in memory for the tick and in rolebot_battles / rolebot_battle_pilots for a
// restart, so a battle survives one.
//
// Cost: one in-memory map lookup to ask whether a pilot is in a battle (battleOf), one batched
// write per battle per tick, and no query at all inside the arithmetic.

// Battle kinds: what opened it, and so which rules settle the edges (bounties, CONCORD, loot).
const (
	battlePiracy = "piracy" // a pirate group on its prey
	battleEngage = "engage" // a lawful patrol on the foes its rules allow
	battleSiege  = "siege"  // a siege's fight stage (possiege.go)
	battleBelt   = "belt"   // a mining op caught on its belt
)

// Pilot states on the record.
const (
	bpAlive   = "alive"
	bpEscaped = "escaped"
	bpLost    = "lost"
	bpLeft    = "left"
)

// battle is one fight in progress.
type battle struct {
	mu sync.Mutex

	id, conflictID int64
	kind           string
	sysID          int64
	scene          destiny.Vec3
	objKind        string
	objID          int64
	leader         [2]int64
	gang           [2]int64
	sides          [2]*battleSide

	startedAt, lastTickAt, endsBy int64

	joinedAt map[int64]int64
	left     map[int64]bool
	// dirty is the pilots whose row changed since the last save; ledger the lines not yet written.
	dirty  map[int64]bool
	ledger []ledgerLine
	closed bool
}

type ledgerLine struct {
	ts           int64
	kind         string
	charID, other int64
	value        float64
}

var (
	battleMu sync.RWMutex
	battles  = map[int64]*battle{}
	// battlePilot maps a pilot to the battle it is in. One battle at a time.
	battlePilot = map[int64]int64{}
)

func init() {
	// A forgotten pilot leaves its battle's index; the battle itself finds it gone on its next tick.
	registerCharForget("battlePilot", func(id int64) {
		battleMu.Lock()
		delete(battlePilot, id)
		battleMu.Unlock()
	})
}

// battleOf reports the battle a pilot is in.
func battleOf(charID int64) (*battle, bool) {
	battleMu.RLock()
	defer battleMu.RUnlock()
	id, ok := battlePilot[charID]
	if !ok {
		return nil, false
	}
	b, ok := battles[id]
	return b, ok
}

// inBattle reports whether a pilot is held by a battle.
func inBattle(charID int64) bool {
	_, ok := battleOf(charID)
	return ok
}

// battlesIn lists the open battles in a system.
func battlesIn(sysID int64) []*battle {
	battleMu.RLock()
	defer battleMu.RUnlock()
	var out []*battle
	for _, b := range battles {
		if b.sysID == sysID {
			out = append(out, b)
		}
	}
	return out
}

// openBattles is every open battle, for the tick.
func openBattles() []*battle {
	battleMu.RLock()
	defer battleMu.RUnlock()
	out := make([]*battle, 0, len(battles))
	for _, b := range battles {
		out = append(out, b)
	}
	return out
}

func battleCount() (n, pilots int) {
	battleMu.RLock()
	defer battleMu.RUnlock()
	return len(battles), len(battlePilot)
}

// newBattle builds an unsaved battle. The caller fills the sides.
func newBattle(kind string, sysID int64, scene destiny.Vec3, now int64) *battle {
	return &battle{
		kind: kind, sysID: sysID, scene: scene,
		startedAt: now, lastTickAt: now,
		joinedAt: map[int64]int64{}, left: map[int64]bool{}, dirty: map[int64]bool{},
	}
}

// note appends a ledger line. Caller holds b.mu (or owns b before it is registered).
func (b *battle) note(kind string, charID, other int64, value float64, now int64) {
	b.ledger = append(b.ledger, ledgerLine{ts: now, kind: kind, charID: charID, other: other, value: value})
}

// pilotState is a pilot's state as the record holds it. Caller holds b.mu.
func (b *battle) pilotState(side int, c *pvpCombatant) string {
	switch {
	case b.left[c.CharID]:
		return bpLeft
	case b.sides[side].escaped[c.CharID]:
		return bpEscaped
	case c.EHP <= 0:
		return bpLost
	}
	return bpAlive
}

// sideOf is the side a pilot fights on, -1 when it is not in this battle. Caller holds b.mu.
func (b *battle) sideOf(charID int64) int {
	for i, s := range b.sides {
		for _, c := range s.pilots {
			if c != nil && c.CharID == charID {
				return i
			}
		}
	}
	return -1
}

// addPilot puts a combatant on a side. It reports false when the pilot is already in a battle.
// Caller holds b.mu; the battle is registered.
func (b *battle) addPilot(side int, c *pvpCombatant, now int64) bool {
	if c == nil {
		return false
	}
	battleMu.Lock()
	if _, busy := battlePilot[c.CharID]; busy {
		battleMu.Unlock()
		return false
	}
	battlePilot[c.CharID] = b.id
	battleMu.Unlock()
	b.sides[side].pilots = append(b.sides[side].pilots, c)
	b.joinedAt[c.CharID] = now
	b.dirty[c.CharID] = true
	b.note("join", c.CharID, b.leader[side], c.EHP, now)
	return true
}

// leavePilot walks a living pilot out of the battle (docked, handed to a grid, reassigned).
// Caller holds b.mu.
func (b *battle) leavePilot(charID int64, now int64) {
	if b.sideOf(charID) < 0 || b.left[charID] {
		return
	}
	b.left[charID] = true
	b.dirty[charID] = true
	b.note("leave", charID, 0, 0, now)
	battleMu.Lock()
	if battlePilot[charID] == b.id {
		delete(battlePilot, charID)
	}
	battleMu.Unlock()
}

// releasePilots drops every pilot of the battle from the index. Caller holds b.mu.
func (b *battle) releasePilots() {
	battleMu.Lock()
	defer battleMu.Unlock()
	for _, s := range b.sides {
		for _, c := range s.pilots {
			if c != nil && battlePilot[c.CharID] == b.id {
				delete(battlePilot, c.CharID)
			}
		}
	}
}

// ── persistence ─────────────────────────────────────────────────────────────

// insertBattle writes a new battle's row and registers it. Its pilots are added after, through
// addPilot, and written by the next saveBattle.
func (m *Mod) insertBattle(ctx context.Context, b *battle) error {
	res, err := m.db.ExecContext(ctx, `
		INSERT INTO rolebot_battles (conflictID, kind, solarSystemID, x, y, z, objectiveKind, objectiveID,
			leaderA, leaderB, gangA, gangB, breakA, breakB, passiveB, startedAt, lastTickAt, endsBy)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		b.conflictID, b.kind, b.sysID, b.scene.X, b.scene.Y, b.scene.Z, b.objKind, b.objID,
		b.leader[0], b.leader[1], b.gang[0], b.gang[1], b.sides[0].breakFrac, b.sides[1].breakFrac,
		boolInt(b.sides[1].passive), b.startedAt, b.lastTickAt, b.endsBy)
	if err != nil {
		return fmt.Errorf("insert battle: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return err
	}
	b.id = id
	battleMu.Lock()
	battles[id] = b
	battleMu.Unlock()
	return nil
}

// saveBattle writes what changed since the last save: the battle's clock, every dirty pilot row
// in one statement, and the pending ledger lines in another. Caller holds b.mu.
func (m *Mod) saveBattle(ctx context.Context, b *battle) error {
	if _, err := m.db.ExecContext(ctx,
		`UPDATE rolebot_battles SET lastTickAt = ?, endsBy = ? WHERE battleID = ?`,
		b.lastTickAt, b.endsBy, b.id); err != nil {
		return fmt.Errorf("save battle %d: %w", b.id, err)
	}
	if len(b.dirty) > 0 {
		var sb strings.Builder
		args := make([]any, 0, len(b.dirty)*10)
		sb.WriteString(`INSERT INTO rolebot_battle_pilots
			(battleID, characterID, side, shipID, state, ehp, maxEhp, dealt, joinedAt, leftAt) VALUES `)
		n := 0
		for i, s := range b.sides {
			for _, c := range s.pilots {
				if c == nil || !b.dirty[c.CharID] {
					continue
				}
				if n > 0 {
					sb.WriteString(",")
				}
				sb.WriteString("(?,?,?,?,?,?,?,?,?,?)")
				st := b.pilotState(i, c)
				leftAt := int64(0)
				if st != bpAlive {
					leftAt = b.lastTickAt
				}
				args = append(args, b.id, c.CharID, i, c.ShipID, st, c.EHP, c.MaxEHP, c.Dealt, b.joinedAt[c.CharID], leftAt)
				n++
			}
		}
		if n > 0 {
			sb.WriteString(` ON DUPLICATE KEY UPDATE state = VALUES(state), ehp = VALUES(ehp), dealt = VALUES(dealt),
				leftAt = IF(leftAt = 0, VALUES(leftAt), leftAt)`)
			if _, err := m.db.ExecContext(ctx, sb.String(), args...); err != nil {
				return fmt.Errorf("save battle %d pilots: %w", b.id, err)
			}
		}
		b.dirty = map[int64]bool{}
	}
	if len(b.ledger) > 0 {
		var sb strings.Builder
		args := make([]any, 0, len(b.ledger)*8)
		sb.WriteString(`INSERT INTO rolebot_conflict_ledger
			(conflictID, battleID, ts, kind, characterID, otherID, solarSystemID, value) VALUES `)
		for i, l := range b.ledger {
			if i > 0 {
				sb.WriteString(",")
			}
			sb.WriteString("(?,?,?,?,?,?,?,?)")
			args = append(args, b.conflictID, b.id, l.ts, l.kind, l.charID, l.other, b.sysID, l.value)
		}
		if _, err := m.db.ExecContext(ctx, sb.String(), args...); err != nil {
			return fmt.Errorf("save battle %d ledger: %w", b.id, err)
		}
		b.ledger = nil
	}
	return nil
}

// closeBattle writes the battle's last state and outcome and drops it from memory. Caller holds
// b.mu.
func (m *Mod) closeBattle(ctx context.Context, b *battle, outcome string, now int64) error {
	b.closed = true
	b.lastTickAt = now
	for _, s := range b.sides {
		for _, c := range s.pilots {
			if c != nil {
				b.dirty[c.CharID] = true
			}
		}
	}
	b.note("close", b.leader[0], b.leader[1], 0, now)
	err := m.saveBattle(ctx, b)
	if _, e := m.db.ExecContext(ctx,
		`UPDATE rolebot_battles SET closedAt = ?, outcome = ? WHERE battleID = ?`, now, outcome, b.id); e != nil && err == nil {
		err = e
	}
	b.releasePilots()
	battleMu.Lock()
	delete(battles, b.id)
	battleMu.Unlock()
	return err
}

// storedBattle is a battle row with its living pilots, as loadOpenBattles reads them.
type storedBattle struct {
	b      *battle
	pilots []storedPilot
}

type storedPilot struct {
	charID   int64
	side     int
	ehp      float64
	dealt    float64
	joinedAt int64
}

// loadOpenBattles reads the battles a restart interrupted. The combatants are rebuilt by the
// caller (reloadBattles), which has the world to rebuild them from.
func (m *Mod) loadOpenBattles(ctx context.Context) ([]storedBattle, error) {
	rows, err := m.db.QueryContext(ctx, `
		SELECT battleID, conflictID, kind, solarSystemID, x, y, z, objectiveKind, objectiveID,
		       leaderA, leaderB, gangA, gangB, breakA, breakB, passiveB, startedAt, lastTickAt, endsBy
		FROM rolebot_battles WHERE closedAt = 0`)
	if err != nil {
		return nil, err
	}
	var out []storedBattle
	byID := map[int64]int{}
	for rows.Next() {
		b := newBattle("", 0, destiny.Vec3{}, 0)
		var passive int
		var bA, bB float64
		if err := rows.Scan(&b.id, &b.conflictID, &b.kind, &b.sysID, &b.scene.X, &b.scene.Y, &b.scene.Z,
			&b.objKind, &b.objID, &b.leader[0], &b.leader[1], &b.gang[0], &b.gang[1], &bA, &bB, &passive,
			&b.startedAt, &b.lastTickAt, &b.endsBy); err != nil {
			rows.Close()
			return nil, err
		}
		b.sides[0] = newBattleSide(nil, bA, false)
		b.sides[1] = newBattleSide(nil, bB, passive != 0)
		byID[b.id] = len(out)
		out = append(out, storedBattle{b: b})
	}
	rows.Close()
	if err := rows.Err(); err != nil || len(out) == 0 {
		return out, err
	}
	prow, err := m.db.QueryContext(ctx, `
		SELECT p.battleID, p.characterID, p.side, p.ehp, p.dealt, p.joinedAt
		FROM rolebot_battle_pilots p JOIN rolebot_battles b ON b.battleID = p.battleID
		WHERE b.closedAt = 0 AND p.state = 'alive'`)
	if err != nil {
		return nil, err
	}
	defer prow.Close()
	for prow.Next() {
		var id int64
		var p storedPilot
		if err := prow.Scan(&id, &p.charID, &p.side, &p.ehp, &p.dealt, &p.joinedAt); err != nil {
			return nil, err
		}
		if i, ok := byID[id]; ok && p.side >= 0 && p.side <= 1 {
			out[i].pilots = append(out[i].pilots, p)
		}
	}
	return out, prow.Err()
}
