package gormdb

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"time"

	"gorm.io/gorm"
)

// rewriteBatch is how many rows RewriteTimesUTC reads and rewrites in one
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
// rewrites its times itself.
//
// A caller runs it once its tables exist and before anything compares times,
// on every start: a database already rewritten costs one scan of each time
// column. Before it runs, a row stored with a local offset compares by wall
// clock against a UTC argument, early on a host west of UTC and late on one
// east of it. It does nothing on Postgres, whose timestamptz compares
// instants. It returns how many values it rewrote.
func RewriteTimesUTC(ctx context.Context, db *gorm.DB) (int64, error) {
	if db.Dialector.Name() != "sqlite" {
		return 0, nil
	}
	db = db.WithContext(ctx)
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
// since a value it leaves, one with no zone, still matches the filter.
func rewriteColumn(db *gorm.DB, table, column, rowid string) (int64, error) {
	t, c := quoteIdent(table), quoteIdent(column)
	query := fmt.Sprintf(`SELECT %[3]s AS id, CAST(%[2]s AS TEXT) AS value FROM %[1]s
		WHERE %[3]s > ? AND typeof(%[2]s) = 'text' AND (%[2]s NOT LIKE '%%+00:00' OR substr(%[2]s, 11, 1) = 'T')
		ORDER BY %[3]s LIMIT ?`, t, c, rowid)
	update := fmt.Sprintf(`UPDATE %s SET %s = ? WHERE %s = ?`, t, c, rowid)
	var total int64
	var after int64
	for {
		var rows []struct {
			ID    int64
			Value string
		}
		if err := db.Raw(query, after, rewriteBatch).Scan(&rows).Error; err != nil {
			return total, err
		}
		if len(rows) == 0 {
			return total, nil
		}
		after = rows[len(rows)-1].ID
		err := db.Transaction(func(tx *gorm.DB) error {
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
