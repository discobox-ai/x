package gormdb_test

import (
	"context"
	"database/sql"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/discobox-ai/x/gormdb"
	"gorm.io/gorm"
)

type timer struct {
	ID       int64 `gorm:"primaryKey"`
	Due      time.Time
	Optional *time.Time
	Deleted  gorm.DeletedAt
}

// A SQLite pool stores and binds every time in UTC, whatever zone the caller
// made it in, so SQL compares instants and not wall clocks. Each case binds
// one way a time reaches the driver: a time, a pointer to one, a Valuer
// (gorm.DeletedAt, sql.NullTime), a Where argument, an Exec argument, a prepared statement, a
// transaction, and a connection taken from the pool.
func TestSQLiteBindsTimesInUTC(t *testing.T) {
	local := time.Local
	time.Local = time.FixedZone("UTC-7", -7*60*60)
	t.Cleanup(func() { time.Local = local })

	for _, driver := range []gormdb.Driver{gormdb.DriverSQLite, gormdb.DriverTurso} {
		t.Run(string(driver), func(t *testing.T) {
			pools, err := gormdb.Open(gormdb.Config{Driver: driver, DSN: filepath.Join(t.TempDir(), "test.db")})
			if err != nil {
				t.Fatalf("open: %v", err)
			}
			t.Cleanup(func() { _ = pools.Close() })
			db := pools.Write
			if err := db.AutoMigrate(&timer{}); err != nil {
				t.Fatalf("migrate: %v", err)
			}

			now := time.Now()
			hourAgo := now.UTC().Add(-time.Hour)
			deleted := gorm.DeletedAt{Time: now.Add(-time.Minute), Valid: true}
			// Exec, not Create: GORM's INSERT ... RETURNING fails on the
			// Turso driver whatever the columns hold.
			if err := db.Exec("INSERT INTO timers (id, due, optional, deleted) VALUES (1, ?, ?, ?)", hourAgo, &now, deleted).Error; err != nil {
				t.Fatalf("insert: %v", err)
			}

			var due, optional, gone string
			if err := db.Raw("SELECT CAST(due AS TEXT), CAST(optional AS TEXT), CAST(deleted AS TEXT) FROM timers WHERE id = 1").Row().Scan(&due, &optional, &gone); err != nil {
				t.Fatalf("read stored text: %v", err)
			}
			for name, stored := range map[string]string{"due": due, "optional": optional, "deleted": gone} {
				if !utcText(stored) {
					t.Errorf("%s stored as %q, want a UTC time", name, stored)
				}
			}

			// Each due-time comparison binds a local now against the UTC
			// due time an hour before it.
			count := func(name string, q func() (int64, error)) {
				t.Helper()
				n, err := q()
				if err != nil {
					t.Fatalf("%s: %v", name, err)
				}
				if n != 1 {
					t.Errorf("%s: the timer due an hour ago is not due against a local now", name)
				}
			}
			count("Where", func() (int64, error) {
				var n int64
				err := db.Unscoped().Model(&timer{}).Where("due <= ?", now).Count(&n).Error
				return n, err
			})
			count("Where *time.Time", func() (int64, error) {
				var n int64
				err := db.Unscoped().Model(&timer{}).Where("due <= ?", &now).Count(&n).Error
				return n, err
			})
			count("Where sql.NullTime", func() (int64, error) {
				var n int64
				err := db.Unscoped().Model(&timer{}).Where("due <= ?", sql.NullTime{Time: now, Valid: true}).Count(&n).Error
				return n, err
			})
			count("Exec", func() (int64, error) {
				res := db.Exec("UPDATE timers SET id = id WHERE due <= ?", now)
				return res.RowsAffected, res.Error
			})
			count("transaction", func() (int64, error) {
				var n int64
				err := db.Transaction(func(tx *gorm.DB) error {
					return tx.Unscoped().Model(&timer{}).Where("due <= ?", now).Count(&n).Error
				})
				return n, err
			})
			count("connection", func() (int64, error) {
				var n int64
				err := db.Connection(func(conn *gorm.DB) error {
					return conn.Unscoped().Model(&timer{}).Where("due <= ?", now).Count(&n).Error
				})
				return n, err
			})
			count("prepared", func() (int64, error) {
				sqlDB, err := db.DB()
				if err != nil {
					return 0, err
				}
				stmt, err := sqlDB.PrepareContext(context.Background(), "SELECT count(*) FROM timers WHERE due <= ?")
				if err != nil {
					return 0, err
				}
				defer stmt.Close()
				var n int64
				err = stmt.QueryRow(now).Scan(&n)
				return n, err
			})
			count("read pool", func() (int64, error) {
				var n int64
				err := pools.Read.Unscoped().Model(&timer{}).Where("due <= ?", now).Count(&n).Error
				return n, err
			})

			// A time read back is the instant written.
			var got timer
			if err := db.Unscoped().First(&got, 1).Error; err != nil {
				t.Fatalf("read back: %v", err)
			}
			if !got.Due.Equal(hourAgo) || got.Optional == nil || !got.Optional.Equal(now) || !got.Deleted.Time.Equal(deleted.Time) {
				t.Errorf("read back %+v, want the instants written", got)
			}
			// In UTC, whatever zone the caller wrote it in: a caller that
			// formats a time it reads prints it in UTC.
			if got.Optional.Location() != time.UTC || got.Deleted.Time.Location() != time.UTC {
				t.Errorf("read back in %s and %s, want UTC", got.Optional.Location(), got.Deleted.Time.Location())
			}
		})
	}
}

// utcText reports whether a stored time is UTC text in gormdb.TimeFormat.
func utcText(s string) bool {
	at, err := time.Parse(gormdb.TimeFormat, s)
	return err == nil && at.Format(gormdb.TimeFormat) == s && strings.HasSuffix(s, "+00:00")
}

// Two times within one second compare in the order of their instants: a
// whole second before a fraction of it, and a shorter fraction before a
// longer one that is later. Turso's own RFC 3339 "Z" form sorts both the
// wrong way round.
func TestSQLiteComparesTimesWithinASecond(t *testing.T) {
	for _, driver := range []gormdb.Driver{gormdb.DriverSQLite, gormdb.DriverTurso} {
		t.Run(string(driver), func(t *testing.T) {
			pools, err := gormdb.Open(gormdb.Config{Driver: driver, DSN: filepath.Join(t.TempDir(), "test.db")})
			if err != nil {
				t.Fatalf("open: %v", err)
			}
			t.Cleanup(func() { _ = pools.Close() })
			db := pools.Write
			if err := db.AutoMigrate(&timer{}); err != nil {
				t.Fatalf("migrate: %v", err)
			}
			second := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
			for _, pair := range [][2]time.Time{
				{second, second.Add(300 * time.Millisecond)},
				{second.Add(100 * time.Millisecond), second.Add(120 * time.Millisecond)},
			} {
				if err := db.Exec("DELETE FROM timers").Error; err != nil {
					t.Fatalf("clear: %v", err)
				}
				if err := db.Exec("INSERT INTO timers (id, due) VALUES (1, ?)", pair[0]).Error; err != nil {
					t.Fatalf("insert: %v", err)
				}
				var n int64
				if err := db.Model(&timer{}).Where("due < ?", pair[1]).Count(&n).Error; err != nil {
					t.Fatalf("count: %v", err)
				}
				if n != 1 {
					t.Errorf("%s does not compare before %s", pair[0].Format(time.RFC3339Nano), pair[1].Format(time.RFC3339Nano))
				}
			}
		})
	}
}
