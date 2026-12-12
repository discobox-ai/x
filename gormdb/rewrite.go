package gormdb

import (
	"context"
	"errors"
	"fmt"
	"math"
	"regexp"
	"strings"
	"time"

	"gorm.io/gorm"
)

// ErrNotUTCPool is RewriteTimesUTC refusing a synced Turso Cloud pool, which
// binds times in its driver's own RFC 3339 form, not as UTC text in
// TimeFormat. Rewritten text compares wrongly against that form: a "T" sorts
// after every rewritten time of the same date, so a deadline would pass early.
var ErrNotUTCPool = errors.New("rewrite times to UTC: a synced Turso pool does not bind times as UTC text in TimeFormat")

// rewriteBatch is how many rows Pools.RewriteTimesUTC reads and rewrites in one
// transaction.
const rewriteBatch = 500

// RewriteTimesUTC rewrites every stored time in a SQLite or local Turso
// database that is not UTC text in TimeFormat, so it compares as text with
// the times its pools now bind. It looks at every column declared datetime,
// timestamp or date in every table, and rewrites a value that names its
// zone: an offset other than +00:00, a "Z", or Go's time.Time.String form.
// A value with no zone is UTC by SQLite's own reading and is left as it is,
// and so is text that is no time at all. It pages each table by its rowid,
// so it skips a WITHOUT ROWID table, and one whose own columns take every
// name of the rowid (rowid, _rowid_ and oid): a caller with such a table
// rewrites its times itself. It writes through the write pool.
//
// A caller runs it once its tables exist and before anything compares times,
// on every start: a database already rewritten costs one scan of each time
// column. Before it runs, a row stored with a local offset compares by wall
// clock against a UTC argument, early on a host west of UTC and late on one
// east of it. It does nothing on Postgres, whose timestamptz compares
// instants, and refuses a synced Turso Cloud pool with ErrNotUTCPool. It
// returns how many values it rewrote.
//
// The rewrite is one way. A binary from before this one binds times in its
// own zone, or Turso's RFC 3339, so on a rewritten database it compares
// times wrongly again: it is not safe to roll back past the release that
// first runs it.
func (p *Pools) RewriteTimesUTC(ctx context.Context) (int64, error) {
	switch {
	case p.Driver == DriverPostgres:
		return 0, nil
	case p.TursoSync != nil:
		return 0, ErrNotUTCPool
	}
	db := p.Write.WithContext(ctx)
	var tables []struct {
		Name string
		SQL  string
	}
	if err := db.Raw("SELECT name, sql FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite_%'").Scan(&tables).Error; err != nil {
		return 0, fmt.Errorf("list tables: %w", err)
	}
	var total int64
	for _, table := range tables {
		if withoutRowid.MatchString(table.SQL) {
			continue
		}
		columns, rowid, err := timeColumns(db, table.Name)
		if err != nil {
			return total, err
		}
		if rowid == "" {
			continue
		}
		for _, column := range columns {
			n, err := rewriteColumn(db, table.Name, column, rowid)
			total += n
			if err != nil {
				return total, fmt.Errorf("rewrite %s.%s to UTC: %w", table.Name, column, err)
			}
		}
	}
	return total, nil
}

// withoutRowid matches the CREATE TABLE of a table that has no rowid.
var withoutRowid = regexp.MustCompile(`(?i)\bWITHOUT\s+ROWID\b`)

// timeColumns are table's columns declared as a time, the declarations GORM
// and SQLite's drivers read back as one, and the first name of its rowid that
// none of its own columns takes: empty when they take all three.
func timeColumns(db *gorm.DB, table string) ([]string, string, error) {
	var info []struct {
		Name string
		Type string
	}
	if err := db.Raw("PRAGMA table_info(" + quoteIdent(table) + ")").Scan(&info).Error; err != nil {
		return nil, "", fmt.Errorf("read columns of %s: %w", table, err)
	}
	var columns []string
	taken := map[string]bool{}
	for _, c := range info {
		taken[strings.ToLower(c.Name)] = true
		switch strings.ToLower(c.Type) {
		case "datetime", "timestamp", "date":
			columns = append(columns, c.Name)
		}
	}
	for _, rowid := range []string{"rowid", "_rowid_", "oid"} {
		if !taken[rowid] {
			return columns, rowid, nil
		}
	}
	return columns, "", nil
}

// rewriteColumn rewrites column's values that name a zone and are not UTC
// text in TimeFormat. It pages by rowid, the name of the table's rowid,
// since a value it leaves, one with no zone, still matches the filter. The
// first page starts at the smallest rowid there is, so a row with a rowid of
// 0 or below is not missed. Each page is read and rewritten in one
// transaction on the write pool, so a write to a row between the read and the
// rewrite is never overwritten with its old time. On SQLite the transaction
// begins IMMEDIATE (_txlock=immediate), which holds every other writer off.
// The Turso driver ignores _txlock and begins a plain BEGIN: there the write
// pool's one connection is what holds this process's other writers off, so
// the read must stay on that connection, in this transaction.
func rewriteColumn(db *gorm.DB, table, column, rowid string) (int64, error) {
	t, c := quoteIdent(table), quoteIdent(column)
	page := func(op string) string {
		return fmt.Sprintf(`SELECT %[3]s AS id, CAST(%[2]s AS TEXT) AS value FROM %[1]s
		WHERE %[3]s %[4]s ? AND typeof(%[2]s) = 'text' AND (%[2]s NOT LIKE '%%+00:00' OR substr(%[2]s, 11, 1) = 'T')
		ORDER BY %[3]s LIMIT ?`, t, c, rowid, op)
	}
	first, next := page(">="), page(">")
	update := fmt.Sprintf(`UPDATE %s SET %s = ? WHERE %s = ?`, t, c, rowid)
	var total int64
	query, after := first, int64(math.MinInt64)
	for {
		var read int
		err := db.Transaction(func(tx *gorm.DB) error {
			var rows []struct {
				ID    int64
				Value string
			}
			if err := tx.Raw(query, after, rewriteBatch).Scan(&rows).Error; err != nil {
				return err
			}
			read = len(rows)
			if read == 0 {
				return nil
			}
			after = rows[read-1].ID
			for _, row := range rows {
				at, ok := parseZonedTime(row.Value)
				if !ok {
					continue
				}
				text := at.UTC().Format(TimeFormat)
				if text == row.Value {
					continue
				}
				// Bound as text: a time.Time would be formatted again by the
				// pool's own connection, which is the same, but text says
				// what is written.
				if err := tx.Exec(update, text, row.ID).Error; err != nil {
					return err
				}
				total++
			}
			return nil
		})
		if err != nil {
			return total, err
		}
		if read == 0 {
			return total, nil
		}
		query = next
	}
}

// zonedTimeFormats are the stored forms that name their zone, by an offset
// or a "Z": the SQLite driver's own, with a space, and RFC 3339, with a "T",
// which the Turso driver writes.
var zonedTimeFormats = []string{
	"2006-01-02 15:04:05.999999999Z07:00",
	time.RFC3339Nano,
}

// parseZonedTime reads a stored time that names its zone. Go's
// time.Time.String form is read too, since the SQLite driver reads it back as
// a time and a value bound through fmt can have been stored that way.
func parseZonedTime(s string) (time.Time, bool) {
	for _, f := range zonedTimeFormats {
		if t, err := time.Parse(f, s); err == nil {
			return t, true
		}
	}
	if i := strings.Index(s, " m="); i > 0 {
		s = s[:i]
	}
	if t, err := time.Parse("2006-01-02 15:04:05.999999999 -0700 MST", s); err == nil {
		return t, true
	}
	return time.Time{}, false
}

func quoteIdent(name string) string {
	return `"` + strings.ReplaceAll(name, `"`, `""`) + `"`
}
