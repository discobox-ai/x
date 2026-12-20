package gormdb_test

import (
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/discobox-ai/x/gormdb"
)

// uniqueBackends opens each backend IsUniqueViolation reads: SQLite and local
// Turso in memory always, and the Postgres GORMDB_TEST_POSTGRES_DSN names when
// it is set. Each driver reports a unique index's refusal its own way.
func uniqueBackends(t *testing.T) map[string]*gormdb.Pools {
	t.Helper()
	backends := map[string]*gormdb.Pools{}
	open := func(name string, cfg gormdb.Config) {
		pools, err := gormdb.Open(cfg)
		if err != nil {
			t.Fatalf("open %s: %v", name, err)
		}
		t.Cleanup(func() { _ = pools.Close() })
		backends[name] = pools
	}
	open("sqlite", gormdb.Config{Driver: gormdb.DriverSQLite, DSN: ":memory:"})
	open("turso", gormdb.Config{Driver: gormdb.DriverTurso, DSN: ":memory:"})
	if dsn := os.Getenv("GORMDB_TEST_POSTGRES_DSN"); dsn != "" {
		open("postgres", gormdb.Config{Driver: gormdb.DriverPostgres, DSN: dsn})
	} else {
		t.Log("set GORMDB_TEST_POSTGRES_DSN to run on Postgres too")
	}
	return backends
}

// IsUniqueViolation names the index that refused an insert or an update, and
// no other: not another unique index on the table, not the primary key, and
// not an index whose columns begin with the same ones.
func TestIsUniqueViolationNamesTheIndex(t *testing.T) {
	for name, pools := range uniqueBackends(t) {
		t.Run(name, func(t *testing.T) {
			db := pools.Write
			table := fmt.Sprintf("uniq_%d", time.Now().UnixNano())
			nameIndex, slugIndex := "idx_"+table+"_project_name", "idx_"+table+"_project_name_slug"
			// Longer than the 63 bytes Postgres keeps of a name.
			longIndex := "idx_" + table + "_project_slug_with_a_name_longer_than_postgres_keeps"
			for _, statement := range []string{
				"CREATE TABLE " + table + " (id text PRIMARY KEY, project_id text, name text, slug text)",
				"CREATE UNIQUE INDEX " + nameIndex + " ON " + table + " (project_id, name)",
				"CREATE UNIQUE INDEX " + slugIndex + " ON " + table + " (project_id, name, slug)",
				"CREATE UNIQUE INDEX " + longIndex + " ON " + table + " (project_id, slug)",
				"INSERT INTO " + table + " VALUES ('a', 'p', 'work', 'w')",
				"INSERT INTO " + table + " VALUES ('b', 'p', 'play', 'p')",
			} {
				if err := db.Exec(statement).Error; err != nil {
					t.Fatalf("%s: %v", statement, err)
				}
			}
			t.Cleanup(func() { db.Exec("DROP TABLE " + table) })
			isName := func(err error) bool {
				return gormdb.IsUniqueViolation(err, nameIndex, table, "project_id", "name")
			}
			isSlug := func(err error) bool {
				return gormdb.IsUniqueViolation(err, slugIndex, table, "project_id", "name", "slug")
			}

			// An insert of a taken name: only the name index is violated, and
			// the wider slug index must not read as it.
			err := db.Exec("INSERT INTO " + table + " VALUES ('c', 'p', 'work', 'x')").Error
			if err == nil || !isName(err) || isSlug(err) {
				t.Fatalf("insert of a taken name: err = %v, name index %v, slug index %v; want the name index alone", err, isName(err), isSlug(err))
			}
			err = db.Exec("UPDATE " + table + " SET name = 'work' WHERE id = 'b'").Error
			if err == nil || !isName(err) {
				t.Fatalf("rename to a taken name: err = %v, want the name index", err)
			}
			err = db.Exec("INSERT INTO " + table + " VALUES ('a', 'p', 'other', 'o')").Error
			if err == nil || isName(err) || isSlug(err) {
				t.Fatalf("insert of a taken id: err = %v, want neither index", err)
			}
			// An index named past Postgres's limit is still named by its full
			// name.
			err = db.Exec("INSERT INTO " + table + " VALUES ('d', 'p', 'fresh', 'w')").Error
			if err == nil || !gormdb.IsUniqueViolation(err, longIndex, table, "project_id", "slug") || isName(err) {
				t.Fatalf("insert of a taken slug: err = %v, want the long-named index alone", err)
			}
			// An index on an expression: SQLite names it by its name, Turso
			// by the expression as it prints it, Postgres by its name.
			exprTable := table + "_expr"
			exprIndex := "idx_" + exprTable + "_project_lower_name"
			for _, statement := range []string{
				"CREATE TABLE " + exprTable + " (id text PRIMARY KEY, project_id text, name text)",
				"CREATE UNIQUE INDEX " + exprIndex + " ON " + exprTable + " (project_id, lower(name))",
				"INSERT INTO " + exprTable + " VALUES ('a', 'p', 'Work')",
				"INSERT INTO " + exprTable + " VALUES ('b', 'p', 'play')",
			} {
				if err := db.Exec(statement).Error; err != nil {
					t.Fatalf("%s: %v", statement, err)
				}
			}
			t.Cleanup(func() { db.Exec("DROP TABLE " + exprTable) })
			isExpr := func(err error) bool {
				return gormdb.IsUniqueViolation(err, exprIndex, exprTable, "project_id", "lower(name)")
			}
			err = db.Exec("INSERT INTO " + exprTable + " VALUES ('c', 'p', 'work')").Error
			if err == nil || !isExpr(err) || gormdb.IsUniqueViolation(err, nameIndex, exprTable, "project_id", "name") {
				t.Fatalf("insert of a name taken in another case: err = %v, want the expression index alone", err)
			}
			err = db.Exec("UPDATE " + exprTable + " SET name = 'WORK' WHERE id = 'b'").Error
			if err == nil || !isExpr(err) {
				t.Fatalf("rename to a name taken in another case: err = %v, want the expression index", err)
			}
			if err := db.Exec("INSERT INTO " + exprTable + " VALUES ('a', 'p', 'other')").Error; err == nil || isExpr(err) {
				t.Fatalf("insert of a taken id: err = %v, want not the expression index", err)
			}

			if isName(nil) {
				t.Fatal("a nil error read as the name index")
			}
		})
	}
}
