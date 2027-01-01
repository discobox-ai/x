package gormdb

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

// The connections of a burst stay open until they have been unused for
// five minutes, and then close.
func TestPostgresPoolClosesUnusedConnections(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		sqlDB := sql.OpenDB(idleConnector{})
		defer sqlDB.Close()
		db, err := gorm.Open(postgres.New(postgres.Config{Conn: sqlDB}), &gorm.Config{DisableAutomaticPing: true})
		if err != nil {
			t.Fatalf("Open: %v", err)
		}
		if err := configurePostgresPool(db); err != nil {
			t.Fatalf("configurePostgresPool: %v", err)
		}

		var conns []*sql.Conn
		for range postgresMaxConns {
			conn, err := sqlDB.Conn(t.Context())
			if err != nil {
				t.Fatalf("Conn: %v", err)
			}
			conns = append(conns, conn)
		}
		for _, conn := range conns {
			if err := conn.Close(); err != nil {
				t.Fatalf("return connection: %v", err)
			}
		}

		time.Sleep(5*time.Minute - time.Second)
		synctest.Wait()
		if got := sqlDB.Stats().OpenConnections; got != postgresMaxConns {
			t.Errorf("open connections before the idle time = %d, want %d", got, postgresMaxConns)
		}

		time.Sleep(2 * time.Second)
		synctest.Wait()
		if got := sqlDB.Stats().OpenConnections; got != 0 {
			t.Errorf("open connections after the idle time = %d, want 0", got)
		}
	})
}

// idleConnector opens connections that can be held and returned, and run
// nothing.
type idleConnector struct{}

func (c idleConnector) Connect(context.Context) (driver.Conn, error) { return idleConn{}, nil }
func (c idleConnector) Driver() driver.Driver                        { return nil }

type idleConn struct{}

func (idleConn) Prepare(string) (driver.Stmt, error) { return nil, errors.New("not supported") }
func (idleConn) Close() error                        { return nil }
func (idleConn) Begin() (driver.Tx, error)           { return nil, errors.New("not supported") }
