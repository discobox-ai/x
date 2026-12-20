package gormdb

import (
	"errors"
	"strings"
	"unicode/utf8"

	gosqlite "github.com/glebarez/go-sqlite"
	"github.com/jackc/pgx/v5/pgconn"
	sqlite3 "modernc.org/sqlite/lib"
	turso "turso.tech/database/tursogo"
)

// pgUniqueViolation is the SQLSTATE Postgres refuses a write with when a
// unique index holds the value already.
const pgUniqueViolation = "23505"

// IsUniqueViolation reports whether err is the named unique index refusing a
// write, on any backend Open selects. It decides by the driver's error code.
// table is the index's table and columns are its columns, in index order.
//
// Postgres's error names the index (ConstraintName), so its code and that
// name decide. SQLite's extended result code (SQLITE_CONSTRAINT_UNIQUE) and
// Turso's constraint error say only that some unique constraint refused the
// write. Neither driver carries the index's name in a field, so which index is
// read from their message: the columns it names, or on SQLite the index's name
// for an index on an expression. An expression column is passed as the index
// defines it, such as "lower(name)". A primary key's refusal has its
// own SQLite code (SQLITE_CONSTRAINT_PRIMARYKEY) and, on Turso, names only the
// key's columns, so it never reads as another index.
//
// err must be the driver's own error: on a pool whose GORM config sets
// TranslateError, GORM replaces it with gorm.ErrDuplicatedKey, and this
// answers false.
func IsUniqueViolation(err error, index, table string, columns ...string) bool {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		return pgErr.Code == pgUniqueViolation && pgErr.ConstraintName == pgIdentifier(index)
	}
	var sqliteErr *gosqlite.Error
	if errors.As(err, &sqliteErr) {
		return sqliteErr.Code() == sqlite3.SQLITE_CONSTRAINT_UNIQUE && uniqueIndexNamed(sqliteErr.Error(), index, table, columns)
	}
	if errors.Is(err, turso.ErrTursoConstraint) {
		return uniqueIndexNamed(err.Error(), index, table, columns)
	}
	return false
}

// pgMaxIdentifierBytes is the longest identifier Postgres keeps
// (NAMEDATALEN - 1). It cuts a longer index name to it when it creates the
// index, and names the index that way in its errors.
const pgMaxIdentifierBytes = 63

// pgIdentifier is name as Postgres stores it: cut to pgMaxIdentifierBytes,
// and never inside a UTF-8 character.
func pgIdentifier(name string) string {
	if len(name) <= pgMaxIdentifierBytes {
		return name
	}
	cut := pgMaxIdentifierBytes
	for cut > 0 && !utf8.RuneStart(name[cut]) {
		cut--
	}
	return name[:cut]
}

// uniqueIndexNamed reports whether message, a SQLite or Turso refusal of a
// unique constraint, names the index. SQLite names an index on plain columns
// by its columns, "t.a, t.b", and an index on an expression by its name,
// "index 'i'". Turso always names columns: "t.a, t.b" on an update and
// "t.(a, b)" on an insert, with an expression printed as it parses it, such
// as "lower (name)". Columns are compared without spaces, so a caller passes
// an expression column as its index defines it, such as "lower(name)". Both
// drivers end the message with the result code in parentheses.
func uniqueIndexNamed(message, index, table string, columns []string) bool {
	_, named, ok := strings.Cut(message, "UNIQUE constraint failed: ")
	if !ok {
		return false
	}
	if cut := strings.LastIndex(named, " ("); cut >= 0 {
		named = named[:cut]
	}
	if named == "index '"+index+"'" {
		return true
	}
	qualified := make([]string, len(columns))
	for i, column := range columns {
		qualified[i] = table + "." + column
	}
	named = withoutSpaces(named)
	return named == withoutSpaces(strings.Join(qualified, ", ")) ||
		named == withoutSpaces(table+".("+strings.Join(columns, ", ")+")")
}

// withoutSpaces is s with every space removed.
func withoutSpaces(s string) string {
	return strings.ReplaceAll(s, " ", "")
}
