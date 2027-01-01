# gormdb

`gormdb` opens GORM connection pools for the database backends used by Discobox.

The public API is a generic opener and, for SQLite and local Turso, a rewrite
of stored times to UTC. Open the pools from a DSN:

```go
pools, err := gormdb.Open(gormdb.Config{DSN: "sqlite3://app.db"})
```

or:

```go
pools, err := gormdb.Open(gormdb.Config{
    DSN:     "postgres://user:pass@localhost/app?sslmode=disable",
    ReadDSN: "postgres://user:pass@localhost/app_replica?sslmode=disable",
})
```

`Open` detects the driver from `DSN` unless `Config.Driver` is set explicitly.

## SQLite

SQLite uses the same split-pool pattern as Discobot:

- write pool: WAL, `busy_timeout(5000)`, `foreign_keys(1)`,
  `synchronous(NORMAL)`, `journal_size_limit` (`JournalSizeLimit`, 64 MiB),
  `_txlock=immediate`, one open connection
- read pool: WAL, `busy_timeout(5000)`, `foreign_keys(1)`,
  `synchronous(NORMAL)`, `journal_size_limit`, `mode=ro`, `query_only(1)`,
  multiple read connections
- in-memory SQLite reuses the write pool for reads

Accepted SQLite DSNs:

- `app.db`
- `app.sqlite`
- `file:app.db`
- `sqlite://app.db`
- `sqlite3://app.db`
- `:memory:`

SQLite and local Turso pools bind every time as UTC text in `TimeFormat`, so
SQL compares stored times as instants. A database written before this can hold
times with another offset. Call `Pools.RewriteTimesUTC` on every start, once the
tables exist and before anything compares times:

```go
if _, err := pools.RewriteTimesUTC(ctx); err != nil {
    return err
}
```

It does nothing on Postgres, and finds nothing to do once a database is
rewritten. It refuses a synced Turso Cloud pool, which binds times in its own
RFC 3339 form, with `ErrNotUTCPool`. The rewrite is one way: an older binary
compares times wrongly against rewritten text, so don't roll back past the
release that first runs it.

Times read back from SQLite and local Turso are in UTC, whatever zone they
were written in, so a time you format or marshal prints in UTC.

A SQLite file `gormdb` creates can give its freed pages back to the
filesystem. The process that owns the file calls `Pools.Reclaim` once its
migrations have run, and again after it deletes many rows:

```go
if err := pools.Reclaim(ctx); err != nil {
    log.Printf("reclaim free pages: %v", err)
}
```

The first call on a file from an older release runs one `VACUUM`, which holds
the write lock until it ends and needs free disk of up to twice the file's
size. If that `VACUUM` fails, `Reclaim` does not try it again until the file is
next opened. Later calls free pages in passes of at most 4 MiB, and other
writers get in between them. `Reclaim` then checkpoints the WAL, so the file is
shorter on disk when it returns. A long read in another connection can put that
off to a later checkpoint, which is logged. Don't call `Reclaim` from a process
that opens another's file. It does nothing on Postgres, Turso, or an in-memory
database.

## Postgres

Postgres uses one pool for reads and writes by default:

- max open connections: 25
- max idle connections: 25
- max idle time of a connection: 5 minutes

If `Config.ReadDSN` is set, reads use a separate pool opened from `ReadDSN`,
with the same limits. A process then opens up to 50 connections.

The `max_connections` of your PostgreSQL server must cover the pools of every
process that connects to it. The PostgreSQL default leaves 97 connections for
ordinary users, which is enough for three pools.

## Turso

Local Turso uses `turso.tech/database/tursogo`, which is a no-CGO
`database/sql` driver. Use a `turso:` or `turso://` DSN to select Turso from the
same DSN setting used for SQLite and Postgres:

```go
pools, err := gormdb.Open(gormdb.Config{
    DSN: "turso://app.db",
})
```

Turso Cloud sync also uses `tursogo`: reads and writes go to a local Turso
database file, and callers explicitly push/pull with `Pools.TursoSync`. Keep
the remote URL and auth token in separate config so they can come from
environment variables or another secret source:

```go
pools, err := gormdb.Open(gormdb.Config{
    DSN:              "turso://app.db",
    TursoDatabaseURL: os.Getenv("TURSO_DATABASE_URL"),
    TursoAuthToken:   os.Getenv("TURSO_AUTH_TOKEN"),
})

err = pools.TursoSync.Push(ctx)
changed, err := pools.TursoSync.Pull(ctx)
```

The GORM integration reuses the SQLite dialector over Turso's `database/sql`
drivers. Local Turso is close to the SQLite split-pool pattern, but its driver
does not accept `file:` URIs or enforce read-only mode through SQLite DSN
parameters. `gormdb` therefore uses raw paths for local Turso and configures the
local read pool with one connection plus `PRAGMA query_only = 1`.
