package gormdb_test

import (
	"bytes"
	"context"
	"database/sql"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/discobox-ai/x/gormdb"
	"gorm.io/gorm"
)

const incremental = 2

func TestOpenCreatesAFileInIncrementalMode(t *testing.T) {
	for _, name := range []string{"app.db", "a b.db", "a%20b.db", "app.db?cache=private"} {
		dir := t.TempDir() // the subtest's own holds its name, and SQLite decodes a %20
		t.Run(name, func(t *testing.T) {
			pools := openPools(t, "file:"+filepath.Join(dir, name))
			if mode := pragma(t, pools.Write, "auto_vacuum"); mode != incremental {
				t.Fatalf("auto_vacuum = %d, want %d", mode, incremental)
			}
			var journal string
			if err := pools.Write.Raw("PRAGMA journal_mode").Scan(&journal).Error; err != nil || journal != "wal" {
				t.Fatalf("journal_mode = %q, %v; want wal", journal, err)
			}
		})
	}
}

func TestOpenLeavesAnExistingFilesMode(t *testing.T) {
	pools := openPools(t, oldFile(t))
	if mode := pragma(t, pools.Write, "auto_vacuum"); mode != 0 {
		t.Fatalf("auto_vacuum = %d after Open, want 0", mode)
	}
	if free := pragma(t, pools.Write, "freelist_count"); free == 0 {
		t.Fatal("Open gave the free pages back")
	}
}

// Neither an open nor a reconnection of the write pool waits for a writer of
// a file already in INCREMENTAL mode.
func TestOpenDoesNotWaitForAWriter(t *testing.T) {
	path := filepath.Join(t.TempDir(), "app.db")
	owner := openPools(t, path)
	fillAndEmpty(t, owner.Write, 10)
	other := openPools(t, path)

	tx := owner.Write.Begin()
	if tx.Error != nil {
		t.Fatal(tx.Error)
	}
	defer tx.Rollback()

	began := time.Now()
	openPools(t, path)
	otherDB, err := other.Write.DB()
	if err != nil {
		t.Fatal(err)
	}
	otherDB.SetMaxIdleConns(0) // closes the connection, so the next use opens one
	pragma(t, other.Write, "page_count")
	if took := time.Since(began); took > 2*time.Second {
		t.Fatalf("an open and a reconnection beside a writer took %s", took)
	}
}

func TestReclaimConvertsAnExistingFileOnce(t *testing.T) {
	logged := captureLog(t)
	path := oldFile(t)
	pools := openPools(t, path)
	// Opened before the conversion, so its connection holds the old mode.
	second := openPools(t, path)

	for _, p := range []*gormdb.Pools{pools, second, pools} {
		if err := p.Reclaim(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	if mode := pragma(t, openPools(t, path).Write, "auto_vacuum"); mode != incremental {
		t.Fatalf("auto_vacuum = %d after Reclaim, want %d", mode, incremental)
	}
	if free := pragma(t, pools.Write, "freelist_count"); free != 0 {
		t.Fatalf("%d free pages after the conversion, want none", free)
	}
	var kept int64
	if err := pools.Read.Raw("SELECT COUNT(*) FROM kept").Scan(&kept).Error; err != nil || kept != 1 {
		t.Fatalf("%d rows kept, %v; want 1", kept, err)
	}
	if size := fileSize(t, path); size > 10*4096 {
		t.Fatalf("the file has %d bytes after its conversion", size)
	}
	if size := fileSize(t, path+"-wal"); size != 0 {
		t.Fatalf("the WAL keeps %d bytes of the VACUUM's copy", size)
	}
	if n := strings.Count(logged.String(), "running VACUUM once"); n != 1 {
		t.Fatalf("logged %d conversions, want 1:\n%s", n, logged)
	}
	if !strings.Contains(logged.String(), "converted "+path) {
		t.Fatalf("the end of the conversion is not logged:\n%s", logged)
	}
}

// A conversion that fails is not tried again until the file is next opened. A
// table whose stored definition calls a function SQLite does not have loads,
// but cannot be created again in a VACUUM's copy.
func TestReclaimTriesAConversionOnceForEachOpen(t *testing.T) {
	logged := captureLog(t)
	path := oldFile(t)
	raw := openRaw(t, path)
	raw.SetMaxOpenConns(1) // writable_schema is the connection's
	for _, stmt := range []string{
		"PRAGMA writable_schema = ON",
		"UPDATE sqlite_master SET sql = 'CREATE TABLE filler (body blob CHECK (no_such_function(body)))' WHERE name = 'filler'",
	} {
		if _, err := raw.Exec(stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	_ = raw.Close()

	pools := openPools(t, path)
	if err := pools.Reclaim(t.Context()); err == nil {
		t.Fatal("Reclaim = nil, want the VACUUM's error")
	}
	if err := pools.Write.Exec("DROP TABLE filler").Error; err != nil {
		t.Fatal(err)
	}
	if err := pools.Reclaim(t.Context()); err != nil {
		t.Fatal(err)
	}
	if mode := pragma(t, pools.Write, "auto_vacuum"); mode != 0 {
		t.Fatalf("auto_vacuum = %d: the same pools tried again", mode)
	}
	if n := strings.Count(logged.String(), "running VACUUM once"); n != 1 {
		t.Fatalf("began %d conversions, want 1:\n%s", n, logged)
	}
	again := openPools(t, path)
	if err := again.Reclaim(t.Context()); err != nil {
		t.Fatal(err)
	}
	if mode := pragma(t, again.Write, "auto_vacuum"); mode != incremental {
		t.Fatalf("auto_vacuum = %d after the next open's Reclaim, want %d", mode, incremental)
	}
}

func TestReclaimConvertsAFileWithoutTablesSilently(t *testing.T) {
	logged := captureLog(t)
	path := filepath.Join(t.TempDir(), "app.db")
	raw := openRaw(t, path)
	if _, err := raw.Exec("PRAGMA journal_mode = WAL"); err != nil {
		t.Fatal(err)
	}
	pools := openPools(t, path)
	if err := pools.Reclaim(t.Context()); err != nil {
		t.Fatal(err)
	}
	if mode := pragma(t, pools.Write, "auto_vacuum"); mode != incremental {
		t.Fatalf("auto_vacuum = %d, want %d", mode, incremental)
	}
	if logged.Len() != 0 {
		t.Fatalf("logged %q, want nothing", logged)
	}
}

// The free pages go back in several passes, and another process's writer gets
// the lock between them.
func TestReclaimGivesBackFreedPagesInPasses(t *testing.T) {
	path := filepath.Join(t.TempDir(), "app.db")
	pools := openPools(t, path)
	other := openPools(t, path)
	fillAndEmpty(t, pools.Write, 3000)
	before := pragma(t, pools.Write, "page_count")
	if err := other.Write.Exec("CREATE TABLE beside (id integer)").Error; err != nil {
		t.Fatal(err)
	}

	done := make(chan error, 1)
	go func() { done <- pools.Reclaim(t.Context()) }()
	var between int
	var slowest time.Duration
	for reclaiming := true; reclaiming; {
		select {
		case err := <-done:
			if err != nil {
				t.Fatal(err)
			}
			reclaiming = false
		default:
			began := time.Now()
			if err := other.Write.Exec("INSERT INTO beside VALUES (1)").Error; err != nil {
				t.Fatal(err)
			}
			slowest = max(slowest, time.Since(began))
			if free := pragma(t, other.Read, "freelist_count"); free > 0 && free < 2500 {
				between++
			}
			time.Sleep(5 * time.Millisecond)
		}
	}
	if between == 0 {
		t.Fatal("no writer got in between two passes")
	}
	if free := pragma(t, pools.Write, "freelist_count"); free != 0 {
		t.Fatalf("%d free pages after Reclaim, want none", free)
	}
	if after := pragma(t, pools.Write, "page_count"); after >= before-2500 {
		t.Fatalf("the file has %d pages, had %d: want it shorter by its free pages", after, before)
	}
	t.Logf("%d writes between passes, the slowest %s", between, slowest)
}

// The file itself is shorter when Reclaim returns, with its pools still open.
// The free pages alone do not show that: they are gone from the database as
// soon as a pass commits, and from the file only at a checkpoint.
func TestReclaimShortensTheFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "app.db")
	pools := openPools(t, path)
	fillAndEmpty(t, pools.Write, 3000)
	if err := pools.Write.Exec("PRAGMA wal_checkpoint(TRUNCATE)").Error; err != nil {
		t.Fatal(err)
	}
	if size := fileSize(t, path); size < 3000*4000 {
		t.Fatalf("the file has %d bytes before Reclaim, want its free pages in it", size)
	}
	if err := pools.Reclaim(t.Context()); err != nil {
		t.Fatal(err)
	}
	if size := fileSize(t, path); size > 10*4096 {
		t.Fatalf("the file has %d bytes after Reclaim, want a few pages", size)
	}
}

// A read of an older state keeps a checkpoint from the end of the WAL. Reclaim
// says so and returns, writers do not wait for that read, and the next Reclaim
// shortens the file although no page is left to free.
func TestReclaimLeavesTheFileToTheNextBesideAReader(t *testing.T) {
	logged := captureLog(t)
	path := filepath.Join(t.TempDir(), "app.db")
	pools := openPools(t, path)
	other := openPools(t, path)
	fillAndEmpty(t, pools.Write, 3000)
	if err := pools.Write.Exec("PRAGMA wal_checkpoint(TRUNCATE)").Error; err != nil {
		t.Fatal(err)
	}
	reader := pools.Read.Begin()
	if reader.Error != nil {
		t.Fatal(reader.Error)
	}
	defer reader.Rollback()
	pragma(t, reader, "page_count")
	if err := reader.Exec("SELECT COUNT(*) FROM filler").Error; err != nil {
		t.Fatal(err)
	}

	done := make(chan error, 1)
	go func() { done <- pools.Reclaim(t.Context()) }()
	var slowest time.Duration
	for reclaiming := true; reclaiming; {
		select {
		case err := <-done:
			if err != nil {
				t.Fatal(err)
			}
			reclaiming = false
		default:
			began := time.Now()
			if err := other.Write.Exec("INSERT INTO filler VALUES (NULL)").Error; err != nil {
				t.Fatal(err)
			}
			slowest = max(slowest, time.Since(began))
			time.Sleep(20 * time.Millisecond)
		}
	}
	if slowest > 2*time.Second {
		t.Fatalf("a write waited %s for the reader", slowest)
	}
	if size := fileSize(t, path); size < 3000*4000 {
		t.Fatalf("the file has %d bytes, want its old size while the reader is there", size)
	}
	if !strings.Contains(logged.String(), "until a later checkpoint") {
		t.Fatalf("the file's old size is not logged:\n%s", logged)
	}
	if err := reader.Rollback().Error; err != nil {
		t.Fatal(err)
	}
	if err := pools.Reclaim(t.Context()); err != nil {
		t.Fatal(err)
	}
	if size := fileSize(t, path); size > 50*4096 {
		t.Fatalf("the file has %d bytes after the next Reclaim, want a few pages", size)
	}
}

// A reader during a conversion keeps its WAL. The file counts as converted,
// and the log says the WAL stays.
func TestReclaimReportsAWALItCouldNotTruncate(t *testing.T) {
	logged := captureLog(t)
	path := oldFile(t)
	pools := openPools(t, path)
	reader := pools.Read.Begin()
	if reader.Error != nil {
		t.Fatal(reader.Error)
	}
	defer reader.Rollback()
	if err := reader.Exec("SELECT COUNT(*) FROM kept").Error; err != nil {
		t.Fatal(err)
	}
	if err := pools.Reclaim(t.Context()); err != nil {
		t.Fatal(err)
	}
	if mode := pragma(t, pools.Write, "auto_vacuum"); mode != incremental {
		t.Fatalf("auto_vacuum = %d, want %d", mode, incremental)
	}
	if !strings.Contains(logged.String(), "its WAL keeps a copy") {
		t.Fatalf("the WAL left behind is not logged:\n%s", logged)
	}
}

// A cancel at any point of a conversion leaves the write connection outside a
// transaction, and never reports a file as converted that is not.
func TestReclaimCanceledInAConversionLeavesThePoolUsable(t *testing.T) {
	captureLog(t)
	for i := range 60 {
		pools := openPools(t, oldFile(t))
		ctx, cancel := context.WithTimeout(t.Context(), time.Duration(i)*50*time.Microsecond)
		err := pools.Reclaim(ctx)
		cancel()
		if mode := pragma(t, pools.Write, "auto_vacuum"); err == nil && mode != incremental {
			t.Fatalf("Reclaim = nil with auto_vacuum %d", mode)
		}
		if err := pools.Write.Transaction(func(tx *gorm.DB) error {
			return tx.Exec("INSERT INTO kept VALUES (2)").Error
		}); err != nil {
			t.Fatalf("a transaction after a canceled Reclaim: %v", err)
		}
		_ = pools.Close()
	}
}

func TestReclaimStopsWithItsContext(t *testing.T) {
	pools := openPools(t, filepath.Join(t.TempDir(), "app.db"))
	fillAndEmpty(t, pools.Write, 6000)
	before := pragma(t, pools.Read, "freelist_count")

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- pools.Reclaim(ctx) }()
	for pragma(t, pools.Read, "freelist_count") == before {
		time.Sleep(time.Millisecond)
	}
	cancel()
	if err := <-done; err == nil {
		t.Fatal("Reclaim ended without an error after its context did")
	}
	free := pragma(t, pools.Write, "freelist_count")
	if free == 0 || free >= before {
		t.Fatalf("%d of %d pages still free after a cancel, want some of them", free, before)
	}
	if err := pools.Reclaim(t.Context()); err != nil {
		t.Fatal(err)
	}
	if free := pragma(t, pools.Write, "freelist_count"); free != 0 {
		t.Fatalf("%d free pages after the next Reclaim, want none", free)
	}
}

func TestReclaimLeavesOtherDatabasesAlone(t *testing.T) {
	for _, dsn := range []string{":memory:", "turso:" + filepath.Join(t.TempDir(), "turso.db")} {
		pools := openPools(t, dsn)
		if err := pools.Reclaim(t.Context()); err != nil {
			t.Fatalf("Reclaim on %s: %v", dsn, err)
		}
	}
	if err := (&gormdb.Pools{Driver: gormdb.DriverPostgres}).Reclaim(t.Context()); err != nil {
		t.Fatalf("Reclaim on Postgres: %v", err)
	}
}

func openPools(t *testing.T, dsn string) *gormdb.Pools {
	t.Helper()
	pools, err := gormdb.Open(gormdb.Config{DSN: dsn})
	if err != nil {
		t.Fatalf("open %s: %v", dsn, err)
	}
	t.Cleanup(func() { _ = pools.Close() })
	return pools
}

func openRaw(t *testing.T, path string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// oldFile is a file from before Open set a mode: a WAL database with
// auto_vacuum off, one row, and free pages.
func oldFile(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "app.db")
	db := openRaw(t, path)
	for _, stmt := range []string{
		"PRAGMA journal_mode = WAL",
		"CREATE TABLE kept (id integer)",
		"INSERT INTO kept VALUES (1)",
		"CREATE TABLE filler (body blob)",
		"WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < 200) INSERT INTO filler SELECT zeroblob(4000) FROM n",
		"DELETE FROM filler",
	} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	return path
}

// fillAndEmpty leaves about pages free pages.
func fillAndEmpty(t *testing.T, db *gorm.DB, pages int) {
	t.Helper()
	for _, stmt := range []string{
		"CREATE TABLE filler (body blob)",
		"WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < ?) INSERT INTO filler SELECT zeroblob(4000) FROM n",
		"DELETE FROM filler",
	} {
		var args []any
		if strings.Contains(stmt, "?") {
			args = append(args, pages)
		}
		if err := db.Exec(stmt, args...).Error; err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
}

func pragma(t *testing.T, db *gorm.DB, name string) int64 {
	t.Helper()
	var value int64
	if err := db.Raw("PRAGMA " + name).Scan(&value).Error; err != nil {
		t.Fatalf("PRAGMA %s: %v", name, err)
	}
	return value
}

func fileSize(t *testing.T, path string) int64 {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return info.Size()
}

func captureLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	out := log.Writer()
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(out) })
	return &buf
}
