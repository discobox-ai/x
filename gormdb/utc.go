package gormdb

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"time"
)

// SQLite has no time type. The SQLite and Turso drivers write a bound
// time.Time as text, formatted in the value's own location, and SQL compares
// that text as text. Two values made in different zones would then compare
// by their wall clocks, not as the instants they are: a UTC deadline read back
// from a row stays "not yet due" against a local now until the local clock
// reads the UTC one. So every connection gormdb opens to a SQLite-family
// database binds each time in UTC, whatever zone the caller made it in.
//
// The conversion is in the connection, not the GORM handle, so it covers
// every statement that reaches the database: model fields, Where and Exec
// bind values, and statements run on a *sql.Conn taken from the pool
// (gorm.DB.Connection).

// utcDB opens a *sql.DB for driverName and dsn whose connections bind every
// time.Time argument as UTC text in TimeFormat. prepare, when set, runs on each
// new connection before it is used.
func utcDB(driverName, dsn string, prepare func(context.Context, driver.Conn) error) (*sql.DB, error) {
	// sql.Open only looks the driver up; it opens no connection.
	probe, err := sql.Open(driverName, dsn)
	if err != nil {
		return nil, err
	}
	d := probe.Driver()
	_ = probe.Close()

	var inner driver.Connector
	if dc, ok := d.(driver.DriverContext); ok {
		if inner, err = dc.OpenConnector(dsn); err != nil {
			return nil, err
		}
	} else {
		inner = dsnConnector{driver: d, dsn: dsn}
	}
	return sql.OpenDB(utcConnector{inner: inner, prepare: prepare}), nil
}

// dsnConnector is the connector database/sql itself uses for a driver that
// has no OpenConnector: each connection opens dsn.
type dsnConnector struct {
	driver driver.Driver
	dsn    string
}

func (c dsnConnector) Connect(context.Context) (driver.Conn, error) { return c.driver.Open(c.dsn) }
func (c dsnConnector) Driver() driver.Driver                        { return c.driver }

// utcConnector hands database/sql connections that bind times in UTC.
type utcConnector struct {
	inner   driver.Connector
	prepare func(context.Context, driver.Conn) error
}

func (c utcConnector) Connect(ctx context.Context) (driver.Conn, error) {
	conn, err := c.inner.Connect(ctx)
	if err != nil {
		return nil, err
	}
	if c.prepare != nil {
		if err := c.prepare(ctx, conn); err != nil {
			_ = conn.Close()
			return nil, err
		}
	}
	return utcConn{Conn: conn}, nil
}

func (c utcConnector) Driver() driver.Driver { return c.inner.Driver() }

// utcConn is a driver connection whose NamedValueChecker converts every
// time.Time argument to UTC text in TimeFormat. database/sql asks the
// connection to check each argument of a statement it runs, prepared or not,
// unless the driver's statement has a checker of its own; neither
// SQLite-family driver gormdb opens has one. Every other method is the
// driver's own, and an optional one the driver lacks answers as database/sql
// would without it. It has no SessionResetter or Validator: neither driver
// has one, and with them database/sql would keep a connection it now closes,
// one a cancelled transaction left behind.
type utcConn struct{ driver.Conn }

func (c utcConn) CheckNamedValue(nv *driver.NamedValue) error {
	if checker, ok := c.Conn.(driver.NamedValueChecker); ok {
		err := checker.CheckNamedValue(nv)
		if err != driver.ErrSkip {
			if err == nil {
				nv.Value = utcValue(nv.Value)
			}
			return err
		}
	}
	// What database/sql does with an argument no checker took: a Valuer's
	// value, a pointer's target, a named type's underlying value. A
	// *time.Time or a sql.NullTime only becomes a time.Time here.
	v, err := driver.DefaultParameterConverter.ConvertValue(nv.Value)
	if err != nil {
		return err
	}
	nv.Value = utcValue(v)
	return nil
}

// TimeFormat is how every SQLite and local Turso pool gormdb opens stores a
// time: as text, in UTC. It is the SQLite driver's own format. The fraction
// drops its trailing zeros, and the "+00:00" after it sorts below '.' and
// every digit, so two times compare as text in the order of their instants,
// within a second too. Turso's own format, RFC 3339 with a "Z", does not:
// "Z" sorts above the digits, so "10:00:00Z" would sort after "10:00:00.3Z".
const TimeFormat = "2006-01-02 15:04:05.999999999-07:00"

// utcValue binds a time as UTC text in TimeFormat, which both drivers read
// back as a time from a datetime column.
func utcValue(v driver.Value) driver.Value {
	if t, ok := v.(time.Time); ok {
		return t.UTC().Format(TimeFormat)
	}
	return v
}

func (c utcConn) PrepareContext(ctx context.Context, query string) (driver.Stmt, error) {
	if p, ok := c.Conn.(driver.ConnPrepareContext); ok {
		return p.PrepareContext(ctx, query)
	}
	return c.Prepare(query)
}

func (c utcConn) BeginTx(ctx context.Context, opts driver.TxOptions) (driver.Tx, error) {
	if b, ok := c.Conn.(driver.ConnBeginTx); ok {
		return b.BeginTx(ctx, opts)
	}
	if opts.ReadOnly || opts.Isolation != driver.IsolationLevel(sql.LevelDefault) {
		return nil, errTxOptions
	}
	//nolint:staticcheck // the fallback database/sql itself takes
	return c.Begin()
}

var errTxOptions = errors.New("sql: driver does not support non-default isolation level or read-only transactions")

// ExecContext and QueryContext answer driver.ErrSkip when the driver has no
// direct path, which sends database/sql to prepare the statement instead.
func (c utcConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	if e, ok := c.Conn.(driver.ExecerContext); ok {
		return e.ExecContext(ctx, query, args)
	}
	return nil, driver.ErrSkip
}

func (c utcConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	if q, ok := c.Conn.(driver.QueryerContext); ok {
		return q.QueryContext(ctx, query, args)
	}
	return nil, driver.ErrSkip
}

func (c utcConn) Ping(ctx context.Context) error {
	if p, ok := c.Conn.(driver.Pinger); ok {
		return p.Ping(ctx)
	}
	return nil
}
