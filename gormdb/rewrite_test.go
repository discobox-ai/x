package gormdb_test

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/discobox-ai/x/gormdb"
)

// RewriteTimesUTC rewrites each stored time that names a zone other than UTC,
// or names UTC in another form, to UTC text in TimeFormat, and leaves a time
// with no zone and text that is no time. Once rewritten, a stored time from a
// local zone compares as the instant it is against a time the pool binds.
func TestRewriteTimesUTC(t *testing.T) {
	for _, driver := range []gormdb.Driver{gormdb.DriverSQLite, gormdb.DriverTurso} {
		t.Run(string(driver), func(t *testing.T) {
			ctx := context.Background()
			pools, err := gormdb.Open(gormdb.Config{Driver: driver, DSN: filepath.Join(t.TempDir(), "test.db")})
			if err != nil {
				t.Fatalf("open: %v", err)
			}
			t.Cleanup(func() { _ = pools.Close() })
			db := pools.Write
			if err := db.Exec(`CREATE TABLE "odd ""table""" (id INTEGER PRIMARY KEY, due DATETIME, note TEXT)`).Error; err != nil {
				t.Fatalf("create: %v", err)
			}
			// Stored as text, as earlier versions of the drivers wrote them.
			stored := map[int]string{
				1: "2026-12-12 10:00:00-07:00",
				2: "2026-12-12T17:00:00.5Z",
				3: "2026-12-12T10:00:00.25-07:00",
				4: "2026-12-12 10:00:00.123 -0700 MST m=+0.5",
				5: "2026-12-12 17:00:00+00:00",
				6: "2026-12-12 17:00:00",
				7: "not a time",
				// A rowid of 0 or below is paged too.
				0:  "2026-12-12 10:00:00-07:00",
				-5: "2026-12-12 10:00:00-07:00",
			}
			want := map[int]string{
				0:  "2026-12-12 17:00:00+00:00",
				-5: "2026-12-12 17:00:00+00:00",
				1:  "2026-12-12 17:00:00+00:00",
				2:  "2026-12-12 17:00:00.5+00:00",
				3:  "2026-12-12 17:00:00.25+00:00",
				4:  "2026-12-12 17:00:00.123+00:00",
				5:  "2026-12-12 17:00:00+00:00",
				6:  "2026-12-12 17:00:00",
				7:  "not a time",
			}
			for id, text := range stored {
				if err := db.Exec(`INSERT INTO "odd ""table""" (id, due, note) VALUES (?, ?, ?)`, id, text, text).Error; err != nil {
					t.Fatalf("insert: %v", err)
				}
			}

			n, err := pools.RewriteTimesUTC(ctx)
			if err != nil {
				t.Fatalf("rewrite: %v", err)
			}
			if n != 6 {
				t.Errorf("rewrote %d values, want 6", n)
			}
			for id, text := range want {
				var due, note string
				if err := db.Raw(`SELECT CAST(due AS TEXT), note FROM "odd ""table""" WHERE id = ?`, id).Row().Scan(&due, &note); err != nil {
					t.Fatalf("read %d: %v", id, err)
				}
				if due != text {
					t.Errorf("row %d: due %q, want %q", id, due, text)
				}
				if note != stored[id] {
					t.Errorf("row %d: a text column was rewritten to %q", id, note)
				}
			}

			// 17:00Z is not due an hour before it; its old -07:00 text was.
			var due int64
			if err := db.Raw(`SELECT count(*) FROM "odd ""table""" WHERE id = 1 AND due <= ?`, time.Date(2026, 12, 12, 16, 0, 0, 0, time.UTC)).Row().Scan(&due); err != nil {
				t.Fatalf("compare: %v", err)
			}
			if due != 0 {
				t.Error("a rewritten 10:00-07:00 is due at 16:00Z")
			}

			// A table that has a column named rowid is paged by _rowid_; a
			// WITHOUT ROWID table is skipped, not a failure. Turso refuses
			// to make one.
			stmts := []string{
				`CREATE TABLE shadow (rowid TEXT, due DATETIME)`,
				`INSERT INTO shadow (rowid, due) VALUES ('a', '2026-12-12 10:00:00-07:00')`,
			}
			wantTables := map[string]string{"shadow": "2026-12-12 17:00:00+00:00"}
			if driver == gormdb.DriverSQLite {
				stmts = append(stmts,
					`CREATE TABLE keyed (k TEXT PRIMARY KEY, due DATETIME) WITHOUT ROWID`,
					`INSERT INTO keyed (k, due) VALUES ('a', '2026-12-12 10:00:00-07:00')`)
				wantTables["keyed"] = "2026-12-12 10:00:00-07:00"
			}
			for _, stmt := range stmts {
				if err := db.Exec(stmt).Error; err != nil {
					t.Fatalf("%s: %v", stmt, err)
				}
			}
			if n, err := pools.RewriteTimesUTC(ctx); err != nil || n != 1 {
				t.Fatalf("rewrite with a shadowed rowid and a WITHOUT ROWID table: rewrote %d (err %v), want 1", n, err)
			}
			for table, text := range wantTables {
				var due string
				if err := db.Raw(`SELECT CAST(due AS TEXT) FROM ` + table).Row().Scan(&due); err != nil {
					t.Fatalf("read %s: %v", table, err)
				}
				if due != text {
					t.Errorf("%s: due %q, want %q", table, due, text)
				}
			}

			if n, err := pools.RewriteTimesUTC(ctx); err != nil || n != 0 {
				t.Errorf("a second rewrite rewrote %d values (err %v), want none", n, err)
			}
		})
	}
}

// RewriteTimesUTC refuses a synced Turso Cloud pool, which binds times in its
// driver's own RFC 3339 form: rewriting the stored times would make them
// compare wrongly against the times that pool binds. On Postgres it does
// nothing.
func TestRewriteTimesUTCRefusesASyncedTursoPool(t *testing.T) {
	opened, err := gormdb.Open(gormdb.Config{DSN: filepath.Join(t.TempDir(), "synced.db")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = opened.Close() })
	db := opened.Write
	if err := db.Exec(`CREATE TABLE timers (id INTEGER PRIMARY KEY, due DATETIME)`).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Exec(`INSERT INTO timers (id, due) VALUES (1, '2026-12-12T17:00:00Z')`).Error; err != nil {
		t.Fatal(err)
	}
	// A synced pool, as Open makes one: Turso, with its sync controls.
	synced := &gormdb.Pools{Write: db, Read: db, Driver: gormdb.DriverTurso, TursoSync: noSync{}}
	if _, err := synced.RewriteTimesUTC(context.Background()); !errors.Is(err, gormdb.ErrNotUTCPool) {
		t.Fatalf("RewriteTimesUTC on a synced pool: %v, want ErrNotUTCPool", err)
	}
	var due string
	if err := db.Raw(`SELECT CAST(due AS TEXT) FROM timers`).Row().Scan(&due); err != nil {
		t.Fatal(err)
	}
	if due != "2026-12-12T17:00:00Z" {
		t.Errorf("a refused rewrite changed due to %q", due)
	}

	postgres := &gormdb.Pools{Driver: gormdb.DriverPostgres}
	if n, err := postgres.RewriteTimesUTC(context.Background()); n != 0 || err != nil {
		t.Errorf("RewriteTimesUTC on Postgres = %d, %v; want nothing done", n, err)
	}
}

// noSync is a synced pool's sync controls, never called.
type noSync struct{}

func (noSync) Pull(context.Context) (bool, error) { return false, nil }
func (noSync) Push(context.Context) error         { return nil }
func (noSync) Checkpoint(context.Context) error   { return nil }
func (noSync) Stats(context.Context) (gormdb.TursoSyncStats, error) {
	return gormdb.TursoSyncStats{}, nil
}
