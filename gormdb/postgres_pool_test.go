package gormdb_test

import (
	"context"
	"database/sql"
	"net"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5/pgproto3"

	"github.com/discobox-ai/x/gormdb"
)

// A burst that uses every connection the pool may open must leave them open
// for the next burst, not close the ones over a smaller idle limit.
func TestPostgresPoolKeepsConnectionsBetweenBursts(t *testing.T) {
	dsn, dials := servePostgres(t)
	pools, err := gormdb.Open(gormdb.Config{DSN: dsn})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = pools.Close() })
	db, err := pools.Write.DB()
	if err != nil {
		t.Fatalf("DB: %v", err)
	}

	burst := db.Stats().MaxOpenConnections
	if burst != 25 {
		t.Fatalf("max open connections = %d, want 25", burst)
	}
	useAtOnce(t, db, burst)
	before := dials.Load()
	useAtOnce(t, db, burst)

	if got := dials.Load() - before; got != 0 {
		t.Errorf("second burst of %d dialed %d new connections, want 0", burst, got)
	}
	if got := db.Stats().MaxIdleClosed; got != 0 {
		t.Errorf("connections closed over the idle limit = %d, want 0", got)
	}
}

// A separate read pool, opened from ReadDSN, keeps its connections as well.
func TestPostgresReadPoolKeepsConnectionsBetweenBursts(t *testing.T) {
	writeDSN, _ := servePostgres(t)
	readDSN, dials := servePostgres(t)
	pools, err := gormdb.Open(gormdb.Config{DSN: writeDSN, ReadDSN: readDSN})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = pools.Close() })
	db, err := pools.Read.DB()
	if err != nil {
		t.Fatalf("DB: %v", err)
	}

	burst := db.Stats().MaxOpenConnections
	if burst != 25 {
		t.Fatalf("max open connections = %d, want 25", burst)
	}
	useAtOnce(t, db, burst)
	before := dials.Load()
	useAtOnce(t, db, burst)

	if got := dials.Load() - before; got != 0 {
		t.Errorf("second burst of %d dialed %d new connections, want 0", burst, got)
	}
}

// useAtOnce holds n connections at the same time, then returns them all.
func useAtOnce(t *testing.T, db *sql.DB, n int) {
	t.Helper()
	conns := make([]*sql.Conn, 0, n)
	for range n {
		conn, err := db.Conn(context.Background())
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
}

// servePostgres accepts PostgreSQL connections without authentication and
// answers every simple query as an empty one, which is all Open's ping needs.
// It returns its DSN and the number of connections accepted so far.
func servePostgres(t *testing.T) (string, *atomic.Int64) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })

	var dials atomic.Int64
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			dials.Add(1)
			go servePostgresConn(conn)
		}
	}()
	return "postgres://test@" + ln.Addr().String() + "/test?sslmode=disable", &dials
}

func servePostgresConn(conn net.Conn) {
	defer conn.Close()
	backend := pgproto3.NewBackend(conn, conn)
	if _, err := backend.ReceiveStartupMessage(); err != nil {
		return
	}
	backend.Send(&pgproto3.AuthenticationOk{})
	backend.Send(&pgproto3.ReadyForQuery{TxStatus: 'I'})
	for backend.Flush() == nil {
		msg, err := backend.Receive()
		if err != nil {
			return
		}
		if _, ok := msg.(*pgproto3.Query); !ok {
			return
		}
		backend.Send(&pgproto3.EmptyQueryResponse{})
		backend.Send(&pgproto3.ReadyForQuery{TxStatus: 'I'})
	}
}
