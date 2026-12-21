package gormdb

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"log"
	"time"

	"gorm.io/gorm"
)

// autoVacuumIncremental is PRAGMA auto_vacuum's value for INCREMENTAL.
const autoVacuumIncremental = 2

const (
	// reclaimPassMax is the most pages one pass of Reclaim frees: 4 MiB at
	// SQLite's default page size. Time alone does not bound a pass, since
	// passes that double until they reach a time grow with the free list.
	reclaimPassMax = 1000

	// reclaimPassFirst is Reclaim's first pass, before it has timed one:
	// small enough for slow storage, and doubled from there.
	reclaimPassFirst = 125

	// reclaimPassTarget is how long one pass should hold the write lock and
	// the write pool's one connection.
	reclaimPassTarget = 100 * time.Millisecond

	// reclaimPause is how long Reclaim leaves both free between passes.
	// SQLite's busy handler polls at intervals of up to 100ms, so another
	// process's writer could miss a shorter pause.
	reclaimPause = 100 * time.Millisecond
)

// Reclaim gives a SQLite database's file back the pages the database has
// freed. SQLite keeps a freed page in the file, for reuse, unless the file's
// auto_vacuum mode says otherwise.
//
// Open creates a file in INCREMENTAL mode, and Reclaim frees its pages in
// short passes, each its own transaction, until none is left. Between passes
// it leaves the write lock and the write connection free, so other writers
// wait for one pass at most.
//
// A file from before Open did that is converted, once, by a VACUUM. That
// copies the live data, holds the write lock and the write connection until
// it ends, and needs free disk of up to twice the file's size, part of it in
// the temporary directory. It is logged before and after when the file holds
// any table.
//
// Only the file's owner calls it: the one long-lived process that migrates
// the schema, at a moment when the others that write the file can wait. Every
// other opener leaves it alone. The owner calls it once its migrations have
// run, and after it deletes many rows. A database Reclaim fails on works as it
// did before, so a caller logs the error and goes on.
//
// It tries a conversion once for each Open. When that one fails or is stopped,
// later calls on the same Pools do nothing, and the next process to open the
// file and call Reclaim tries again. So a caller can place the conversion, by
// its first call, at a moment when a held write lock does no harm, and a file
// that cannot be converted, on a full disk for one, costs one attempt.
//
// It stops when ctx ends, and what it gave back stays given back. SQLite
// honors that during a VACUUM only until it copies the result into the file.
// A VACUUM past that point runs to its end.
//
// Overlapping calls are safe and share the work. It does nothing on Postgres,
// on Turso, and on an in-memory database.
func (p *Pools) Reclaim(ctx context.Context) error {
	// An in-memory database is the one whose pools are the same.
	if p.Driver != DriverSQLite || p.Read == p.Write {
		return nil
	}
	incremental, err := p.convertToIncremental(ctx)
	if err != nil {
		return fmt.Errorf("convert the SQLite file to incremental auto-vacuum: %w", err)
	}
	if !incremental {
		return nil
	}
	if err := p.freePages(ctx); err != nil {
		return fmt.Errorf("give back the SQLite file's free pages: %w", err)
	}
	return nil
}

// convertToIncremental switches a file in any other mode to INCREMENTAL with
// one VACUUM, the only way a file that has a page changes mode, unless these
// pools have tried already. It reports whether the file is in INCREMENTAL mode.
// The WAL is truncated after, so the VACUUM's copy does not stay on disk
// beside the file.
func (p *Pools) convertToIncremental(ctx context.Context) (bool, error) {
	db, err := p.Write.DB()
	if err != nil {
		return false, err
	}
	conn, err := db.Conn(ctx)
	if err != nil {
		return false, err
	}
	defer conn.Close()

	// This reads the database before the mode is asked for: a connection
	// opened before another one's VACUUM reports the old mode until its next
	// read, and would convert the file again.
	var tables int64
	if err := conn.QueryRowContext(ctx, "SELECT COUNT(*) FROM sqlite_master").Scan(&tables); err != nil {
		return false, err
	}
	var mode int
	if err := conn.QueryRowContext(ctx, "PRAGMA auto_vacuum").Scan(&mode); err != nil {
		return false, err
	}
	if mode == autoVacuumIncremental {
		return true, nil
	}
	if p.conversionTried.Swap(true) {
		return false, nil
	}

	var file string
	if tables > 0 {
		if err := conn.QueryRowContext(ctx, "SELECT file FROM pragma_database_list WHERE name = 'main'").Scan(&file); err != nil {
			return false, err
		}
		before, err := readFileSize(ctx, conn)
		if err != nil {
			return false, err
		}
		log.Printf("gormdb: converting %s to incremental auto-vacuum: running VACUUM once over %s", file, before)
	}
	if _, err := conn.ExecContext(ctx, "PRAGMA auto_vacuum = INCREMENTAL"); err != nil {
		return false, err
	}
	if _, err := conn.ExecContext(ctx, "VACUUM"); err != nil {
		return false, fmt.Errorf("VACUUM, which needs free disk of up to twice the file's size: %w", err)
	}
	if _, err := conn.ExecContext(ctx, "PRAGMA wal_checkpoint(TRUNCATE)"); err != nil {
		return true, err
	}
	if tables > 0 {
		after, err := readFileSize(ctx, conn)
		if err != nil {
			return true, err
		}
		log.Printf("gormdb: converted %s to incremental auto-vacuum: %s now", file, after)
	}
	return true, nil
}

// freePages gives back every free page of a file in INCREMENTAL mode, a pass
// at a time.
func (p *Pools) freePages(ctx context.Context) error {
	// Asked first, so a call with nothing to free takes no write lock.
	free, err := freeListLength(p.Write.WithContext(ctx))
	if err != nil {
		return err
	}
	limit := reclaimPassFirst
	for free > 0 {
		var held time.Duration
		if free, held, err = p.freePass(ctx, limit); err != nil {
			return err
		}
		if free == 0 {
			return nil
		}
		limit = nextReclaimPass(limit, held)
		timer := time.NewTimer(reclaimPause)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
	return nil
}

// errNoPageFreed stops Reclaim on a file whose free list a pass did not
// shorten, which would otherwise loop for good.
var errNoPageFreed = errors.New("a pass freed no page")

// freePass frees up to limit pages in one transaction. It returns how many
// are still free, and how long it held the write lock, not counting its wait
// for it. The transaction is the write handle's, so a caller that watches the
// handle's transactions sees each pass.
func (p *Pools) freePass(ctx context.Context, limit int) (int64, time.Duration, error) {
	var free int64
	var began time.Time
	// The write pool begins IMMEDIATE, so the callback runs once the
	// transaction holds the write lock.
	err := p.Write.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		began = time.Now()
		before, err := freeListLength(tx)
		if err != nil || before == 0 {
			return err
		}
		if err := incrementalVacuum(tx, limit); err != nil {
			return err
		}
		if free, err = freeListLength(tx); err != nil {
			return err
		}
		if free >= before {
			return errNoPageFreed
		}
		return nil
	})
	if err != nil {
		return 0, 0, err
	}
	return free, time.Since(began), nil
}

func freeListLength(db *gorm.DB) (int64, error) {
	var free int64
	err := db.Raw("PRAGMA freelist_count").Scan(&free).Error
	return free, err
}

// incrementalVacuum frees up to limit pages. SQLite frees one page each time
// the statement is stepped, and an Exec steps it once, so its rows are read
// until there are none.
func incrementalVacuum(tx *gorm.DB, limit int) error {
	rows, err := tx.Raw(fmt.Sprintf("PRAGMA incremental_vacuum(%d)", limit)).Rows()
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
	}
	return rows.Err()
}

// nextReclaimPass sizes the pass after one of limit pages that took took: in
// proportion to reclaimPassTarget when it ran over, at least one page, and
// back up toward reclaimPassMax, doubling, when it ran well under.
func nextReclaimPass(limit int, took time.Duration) int {
	switch {
	case took > reclaimPassTarget:
		return max(1, int(int64(limit)*int64(reclaimPassTarget)/int64(took)))
	case took < reclaimPassTarget/2:
		return min(reclaimPassMax, limit*2)
	default:
		return limit
	}
}

// fileSize is a SQLite database's pages, of which free are on its free list.
type fileSize struct {
	pages, free, pageSize int64
}

func (s fileSize) String() string {
	return fmt.Sprintf("%d MiB, %d MiB of it free", s.pages*s.pageSize>>20, s.free*s.pageSize>>20)
}

func readFileSize(ctx context.Context, conn *sql.Conn) (fileSize, error) {
	var size fileSize
	for _, pragma := range []struct {
		name string
		into *int64
	}{{"page_count", &size.pages}, {"freelist_count", &size.free}, {"page_size", &size.pageSize}} {
		if err := conn.QueryRowContext(ctx, "PRAGMA "+pragma.name).Scan(pragma.into); err != nil {
			return size, fmt.Errorf("read PRAGMA %s: %w", pragma.name, err)
		}
	}
	return size, nil
}

// prepareSQLiteWriter readies each connection of a file's write pool. It puts
// a file with no page yet in INCREMENTAL auto_vacuum mode, and then every file
// in WAL mode.
//
// The two are not in the DSN with the other pragmas for two reasons. Setting
// the journal mode writes a new file's first page, which fixes the auto_vacuum
// mode, so auto_vacuum comes first. And only a file with no page is asked:
// on a file already in the mode, setting it again takes the write lock, so an
// open would wait for whatever writes the file. The write pool reuses its DSN
// when it reconnects, and by then the file has pages.
func prepareSQLiteWriter(ctx context.Context, conn driver.Conn) error {
	pages, err := connInt(ctx, conn, "PRAGMA page_count")
	if err != nil {
		return fmt.Errorf("read PRAGMA page_count: %w", err)
	}
	execer, ok := conn.(driver.ExecerContext)
	if !ok {
		return errors.New("the SQLite driver's connection has no ExecContext")
	}
	if pages == 0 {
		if _, err := execer.ExecContext(ctx, "PRAGMA auto_vacuum = INCREMENTAL", nil); err != nil {
			return fmt.Errorf("set auto_vacuum: %w", err)
		}
	}
	if _, err := execer.ExecContext(ctx, "PRAGMA journal_mode = WAL", nil); err != nil {
		return fmt.Errorf("set journal_mode: %w", err)
	}
	return nil
}

// connInt runs a query that answers one integer on a driver connection.
func connInt(ctx context.Context, conn driver.Conn, query string) (int64, error) {
	queryer, ok := conn.(driver.QueryerContext)
	if !ok {
		return 0, errors.New("the SQLite driver's connection has no QueryContext")
	}
	rows, err := queryer.QueryContext(ctx, query, nil)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	row := make([]driver.Value, len(rows.Columns()))
	if err := rows.Next(row); err != nil {
		if errors.Is(err, io.EOF) {
			return 0, errors.New("no row")
		}
		return 0, err
	}
	n, ok := row[0].(int64)
	if !ok {
		return 0, fmt.Errorf("answered %T, want an integer", row[0])
	}
	return n, nil
}
