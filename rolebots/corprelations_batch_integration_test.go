package rolebots

import (
	"context"
	"database/sql"
	"os"
	"testing"

	_ "github.com/go-sql-driver/mysql"
)

// TestIntegrationRelBatch runs against the scratch database in GURIMOON_TEST_DSN: a batch over
// relSaveBatch rows lands whole and upserts, and the applied stamp covers every chunk.
func TestIntegrationRelBatch(t *testing.T) {
	dsn := os.Getenv("GURIMOON_TEST_DSN")
	if dsn == "" {
		t.Skip("GURIMOON_TEST_DSN not set")
	}
	db, err := sql.Open("mysql", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	tables := []string{"rolebot_corp_relations", "rolebot_corp_incidents"}
	for _, tb := range tables {
		db.Exec(`DROP TABLE IF EXISTS ` + tb)
	}
	defer func() {
		for _, tb := range tables {
			db.Exec(`DROP TABLE IF EXISTS ` + tb)
		}
	}()
	for _, q := range []string{
		`CREATE TABLE rolebot_corp_relations (corporationID BIGINT NOT NULL, toID BIGINT NOT NULL,
			value DOUBLE NOT NULL DEFAULT 0, baseline DOUBLE NOT NULL DEFAULT 0, prevValue DOUBLE NOT NULL DEFAULT 0,
			written DOUBLE NOT NULL DEFAULT 0, tier DOUBLE NOT NULL DEFAULT 0, tierAt BIGINT NOT NULL DEFAULT 0,
			decayedAt BIGINT NOT NULL DEFAULT 0, floorValue DOUBLE NOT NULL DEFAULT 0, floorUntil BIGINT NOT NULL DEFAULT 0,
			yielded TINYINT NOT NULL DEFAULT 0, reason VARCHAR(255) NOT NULL DEFAULT '',
			PRIMARY KEY (corporationID, toID))`,
		`CREATE TABLE rolebot_corp_incidents (incidentID BIGINT NOT NULL AUTO_INCREMENT,
			corporationID BIGINT NOT NULL, appliedAt BIGINT NOT NULL DEFAULT 0, PRIMARY KEY (incidentID))`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	ctx := context.Background()
	var pairs []relPair
	for i := int64(1); i <= 450; i++ {
		pairs = append(pairs, relPair{ToID: i, S: relState{Value: float64(i) / 100, Reason: "first"}})
	}
	if err := relSaveRows(ctx, db, 5, pairs); err != nil {
		t.Fatal(err)
	}
	pairs[0].S.Value, pairs[0].S.Reason, pairs[0].S.Yielded = -3, "second", true
	if err := relSaveRows(ctx, db, 5, pairs[:1]); err != nil {
		t.Fatal(err)
	}
	var n int
	var v float64
	var reason string
	var y int
	db.QueryRow(`SELECT COUNT(*) FROM rolebot_corp_relations WHERE corporationID = 5`).Scan(&n)
	db.QueryRow(`SELECT value, reason, yielded FROM rolebot_corp_relations WHERE corporationID = 5 AND toID = 1`).Scan(&v, &reason, &y)
	if n != 450 || v != -3 || reason != "second" || y != 1 {
		t.Fatalf("rows=%d value=%v reason=%q yielded=%d", n, v, reason, y)
	}

	var ids []int64
	for i := 0; i < 1200; i++ {
		res, err := db.Exec(`INSERT INTO rolebot_corp_incidents (corporationID) VALUES (5)`)
		if err != nil {
			t.Fatal(err)
		}
		id, _ := res.LastInsertId()
		ids = append(ids, id)
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := relMarkApplied(ctx, tx, ids, 99); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	db.QueryRow(`SELECT COUNT(*) FROM rolebot_corp_incidents WHERE appliedAt = 99`).Scan(&n)
	if n != 1200 {
		t.Fatalf("stamped %d of 1200", n)
	}
}
