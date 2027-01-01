# gormdb Design

## Package Role

`gormdb` is the shared database opener for Discobox components that use GORM.
It owns backend detection, GORM dialector selection, and read/write `*gorm.DB`
pool construction. On SQLite and local Turso it also owns how a time is
stored, as UTC text in `TimeFormat`, and `RewriteTimesUTC`, which rewrites
times stored in any other form (see Times in UTC). It also owns recognising a
unique index's refusal of a write on each backend, `IsUniqueViolation` (see
Unique Index Refusals), and giving a SQLite file back its freed pages,
`Reclaim` (see Reclaiming Free Pages). Callers provide `Config`;
callers own schema migration, including when to call `RewriteTimesUTC` and
`Reclaim`, transactions, and repository-level query behavior.

`Open` returns a `Pools` value with:

- `Write`: the pool used for writes and migrations.
- `Read`: the pool used for read-only query paths when a separate read pool is
  available.
- `Driver`: the selected backend.
- `TursoSync`: optional explicit sync controls for Turso Cloud synced local
  databases.

Every backend opens its pools with one GORM config (`defaultGormConfig`). Its
default logger, used when `Config.Logger` is nil, logs slow (over 200ms) and
failed statements with placeholders in place of their bound values. It does not
filter the driver's error text (a Postgres error can quote the value it
rejected) or values formatted into the SQL string itself. A caller passing its
own logger owns that choice for every statement but `DB.Scan`, below.

GORM logs `DB.Scan` apart from that logger's settings: through
`logger.Recorder`, whose process-wide `logger.RecorderParamsFilter` keeps bound
values by default. `gormdb` sets that filter to drop them when it is imported,
so `Scan` statements are logged without values in every process that uses
`gormdb`, whichever logger each handle has.

## Times in UTC

SQLite has no time type. The SQLite and Turso drivers store a bound
`time.Time` as text in the value's own zone, and SQL compares that text as
text. Two times made in different zones then compare by their wall clocks.
A UTC deadline compared with a local `time.Now()` is not due until the local
clock reads the UTC time.

Every SQLite and local Turso connection that `gormdb` opens binds each time as
UTC text in `TimeFormat` (`utc.go`). The pools are opened on a
`driver.Connector` that wraps the driver's own. Its connections convert every
`time.Time` argument in `CheckNamedValue`, after the default conversion has
resolved `Valuer`s and pointers. The conversion is in the connection, so it
covers model fields, `Where` and `Exec` arguments, prepared statements,
transactions, and `gorm.DB.Connection`.

`TimeFormat` is the SQLite driver's own format, and both drivers read it back
as a time. Its fraction drops trailing zeros, and the `+00:00` after it sorts
below `.` and every digit, so two times compare in instant order within one
second too. Turso's own RFC 3339 form ends in `Z`, which sorts above the
digits, so `gormdb` does not let the Turso driver format times itself.

Both drivers read `+00:00` text back as a time in UTC. A time stored in a
local zone used to read back at its offset, so a caller that formats or
marshals a time it reads now prints it in UTC. A `date` read back east of UTC
can print as the day before the one written.

Rows written before a database's pools bound times in UTC still hold their
old text. Against a UTC argument such a row compares by wall clock: early on a
host west of UTC (a stored `10:00-07:00` is due at 10:00Z), late on one east
of it. `RewriteTimesUTC` rewrites every stored time that names a zone to UTC
text in `TimeFormat`, in every column declared `datetime`, `timestamp` or
`date`. It is a method of `Pools`, which knows the backend, whether a pool is
synced, and which pool writes. A caller owns its schema, so it calls
`RewriteTimesUTC` itself, on every start, once its tables exist and before
anything compares times. A database already rewritten costs one scan of each
time column. It pages each table by its rowid, from the smallest there is, so
it skips a WITHOUT ROWID table: a caller with one rewrites that table's times
itself.

Each page is read and rewritten in one transaction on the write pool, so a
write between the read and the rewrite is never overwritten. On SQLite the
transaction begins `IMMEDIATE` (`_txlock=immediate`), which holds every other
writer off. The Turso driver ignores `_txlock` and begins a plain `BEGIN`;
there the write pool's single connection holds this process's other writers
off, which is one reason the local Turso write pool keeps one connection.

The rewrite is one way. A binary from before it binds times in its own zone,
or in Turso's RFC 3339 form, and compares them wrongly against rewritten text
again, so a caller cannot roll back past the release that first runs it.

A local Turso database written before needs the rewrite on every host, UTC
included. The Turso driver stored `2026-12-12T10:00:00Z`, and a bound time is
now `2026-12-12 15:00:00+00:00`. A stored `T` sorts above the bound space, so
an old row compares later than any bound time on the same date: an expiry
stays live until the next UTC day.

Synced Turso Cloud pools are not wrapped: `tursogo` returns a finished
`*sql.DB` and does not export its connector. A caller that opens one binds its
times as UTC text in `TimeFormat` itself. `RewriteTimesUTC` refuses such a
pool with `ErrNotUTCPool`. A synced pool binds RFC 3339 with a `T`, which
sorts after every rewritten time of the same date, so rewriting its database
would make deadlines pass early. Postgres needs no wrapper, since
`timestamptz` compares instants.

## Unique Index Refusals

`IsUniqueViolation` (`unique.go`) reports whether an error is a given unique
index refusing a write, on every backend `Open` selects. A caller maps that to
its own answer, such as a conflict naming the taken value. Each backend's
driver reports the refusal differently, and `gormdb` owns that list of
drivers, so the check lives here.

It decides by the driver's error code, never by the error's text alone:

- Postgres: `*pgconn.PgError` with SQLSTATE `23505`, and `ConstraintName`
  equal to the index's name as Postgres stores it. Postgres cuts a name
  longer than 63 bytes when it creates the index and reports the cut name,
  so `IsUniqueViolation` cuts the name it is given the same way
  (`pgIdentifier`).
- SQLite: `*sqlite.Error` with the extended result code
  `SQLITE_CONSTRAINT_UNIQUE`. A primary key's refusal has its own code,
  `SQLITE_CONSTRAINT_PRIMARYKEY`.
- Local Turso: an error wrapping `tursogo.ErrTursoConstraint`, which covers
  every kind of constraint.

SQLite and Turso give no index name in a field. After the code, their
message decides which index refused:

- SQLite names an index on plain columns by its columns, `t.a, t.b`, and an
  index on an expression by its name, `index 'i'`.
- Turso always names columns: `t.a, t.b` for an update and `t.(a, b)` for an
  insert. It prints an expression as it parses it, such as `lower (name)`.

The columns must match the index's exactly, compared without spaces. A caller
passes an expression column as its index defines it, such as `lower(name)`.

`IsUniqueViolation` needs the driver's own error, so `defaultGormConfig` keeps
GORM's `TranslateError` off for every pool. With it on, GORM replaces the
refusal with `gorm.ErrDuplicatedKey`, which names no index, and
`IsUniqueViolation` answers false.

## Backend Selection

`Config.Driver` is authoritative when set. Otherwise `DetectDriver` infers the
backend from `Config.DSN`:

- `postgres://` and `postgresql://` use Postgres.
- `turso:` and `turso://` use Turso.
- SQLite-style paths and prefixes use SQLite by default.

Raw Turso paths overlap with SQLite path syntax, so DSN-driven configuration
should use the `turso:` or `turso://` prefix when selecting Turso from a single
environment-provided DSN. Callers may still set `Driver: DriverTurso` explicitly
for raw local Turso paths.

## SQLite Pool Pattern

SQLite uses `github.com/glebarez/sqlite`, a pure-Go modernc-based GORM SQLite
dialector/driver stack.

File-backed SQLite databases use split pools:

- Write pool: one open connection, WAL, `busy_timeout(5000)`,
  `foreign_keys(1)`, `synchronous(NORMAL)`, `journal_size_limit`,
  `_txlock=immediate`, and `mode=rwc`.
- Read pool: multiple read connections, WAL, `busy_timeout(5000)`,
  `foreign_keys(1)`, `synchronous(NORMAL)`, `journal_size_limit`, `mode=ro`,
  and `query_only(1)`.

`journal_size_limit` is `JournalSizeLimit`, 64 MiB. SQLite's default is no
limit, and a WAL file then keeps the size of the longest run of writes between
two checkpoint resets. A database with a reader always open and steady writes
grew one to 22 GB (discobox-ai/discobox#2650). The limit is on every connection
because any of them, in any process that opens the file, can be the one that
resets the WAL. Local Turso is given the same pragma and ignores it.

In-memory SQLite reuses the write pool as the read pool because separate
in-memory SQLite connections do not share state.

SQLite ignores `Config.ReadDSN`; its read pool is derived from `Config.DSN`.

## Reclaiming Free Pages

SQLite keeps a page it frees in the file, for reuse, unless the file's
`auto_vacuum` mode says otherwise. In `INCREMENTAL` mode, `PRAGMA
incremental_vacuum` gives pages back when asked. `gormdb` creates each new file
in that mode, and converts an existing one when its owner asks (`reclaim.go`).

**A new file gets the mode as it is created.** The mode can change without a
`VACUUM` only before the file's first page is written, and setting WAL mode
writes it. So each connection of the write pool runs `prepareSQLiteWriter`,
which sets `auto_vacuum` on a file with no page, and then `journal_mode`. It
asks SQLite for the page count, so it needs no path from the DSN. A connection
that finds pages does not set the mode, because on a file already in it that
takes the write lock, and an open would wait for whatever writes the file.

**`Open` never converts an existing file.** It cannot tell whether its caller
owns the file. A short-lived helper or a read-only tool that ran a `VACUUM`
would hold the write lock against the process that does.

**`Pools.Reclaim` is the owner's call.** The owner is the one long-lived
process that migrates the schema. On a file in another mode, `Reclaim` runs
the one `VACUUM` that converts it, then truncates the WAL. When another
connection keeps the WAL from being truncated, the log line that ends the
conversion says so. On a file in `INCREMENTAL` mode, it frees pages in passes:

- Each pass is one `IMMEDIATE` transaction. It frees at most 1,000 pages
  (`reclaimPassMax`), and is sized from how long the one before held the lock,
  toward 100 ms (`nextReclaimPass`). The wait for the lock is not counted.
- The transaction goes through `Pools.Write`, so a caller that watches that
  handle's transactions sees each pass.
- Between passes, the write lock and the write connection are free for 100 ms.
  SQLite's busy handler polls at intervals of up to that.

**`Reclaim` ends with a checkpoint, which is what shortens the file.** In WAL
mode, a commit that frees pages at the end of the database writes only the new
length to the WAL. The file keeps its size until a checkpoint copies the whole
WAL back, and SQLite runs one by itself only after 1,000 WAL pages. So
`shrinkFile` compares the file's size on disk with the database's, and runs
checkpoints until they agree, at most ten, 100 ms apart. They are `PASSIVE`,
which waits for nobody. `TRUNCATE` and the others hold the write lock while they
wait for readers, for up to the busy timeout. When a reader outlasts them all,
`Reclaim` logs that the file keeps its size and returns no error. The next
checkpoint that reaches the end of the WAL shortens the file. A later `Reclaim`
tries again even with no page to free, because it compares the sizes.

A `VACUUM` stops when its context ends only until SQLite starts to copy the
result into the file. After that it runs to its end. The driver can also skip a
statement whose context has ended and report no error, so `Reclaim` reads the
mode after the `VACUUM` before it counts the file as converted.

**`Reclaim` tries a conversion once for each `Open`.** After one that failed or
was stopped, later calls on the same `Pools` do nothing, and the next start
tries again. An owner calls `Reclaim` first where a held write lock does no
harm, and later after each large delete, while it serves. Retried there, a
conversion that keeps failing, on a full disk for one, would hold the write
lock for a whole copy each time.

`Reclaim` reads the database before it asks for the mode. A connection opened
before another one's `VACUUM` reports the old mode until its next read.

`Reclaim` logs a conversion before and after through the standard logger, and
returns its errors for the caller to log. It does nothing on Postgres, Turso,
or an in-memory database.

## Postgres Pool Pattern

Postgres uses `gorm.io/driver/postgres`.

By default, Postgres uses the same pool for reads and writes. When
`Config.ReadDSN` is set, `gormdb` opens a separate read pool from that DSN.
`configurePostgresPool` gives each pool the same limits:

- At most 25 open connections (`postgresMaxConns`).
- At most 25 idle connections, the same number.
- A connection that is unused for 5 minutes is closed (`postgresMaxIdleTime`).

**The idle limit equals the open limit.** `database/sql` closes a returned
connection at once when the pool already holds its limit of idle ones. The
idle limit used to be 5, so a burst of 25 queries closed 20 connections, and
the next burst dialed 20 new ones. Each new connection costs a PostgreSQL
backend process and an authentication, and the query that needs the connection
waits for both. A discobox server opened about 1.5 connections per second
this way (discobox-ai/x#9).

**The idle time closes the connections that a large burst leaves behind.**
Without it, a process would keep the connections of its largest burst open
until it exits. `database/sql` reuses the most recently returned connection
first, so the connections that smaller bursts do not need stay unused and
reach the idle time.

**The open limit stays at 25 because several servers share one database.** A
default PostgreSQL server has 97 connections for ordinary users:
`max_connections` is 100, and 3 are reserved. Three servers with one pool each
open at most 75. Four servers can open 100, which is over the limit. Two
servers that also set `Config.ReadDSN` to the same PostgreSQL server can open
100 too. Those deployments need a higher `max_connections`.

## Local Turso Pool Pattern

Local Turso uses `turso.tech/database/tursogo`, a no-CGO `database/sql` driver
for the new Turso Database engine. `gormdb` reuses the GORM SQLite dialector with
the Turso driver name.

Local Turso follows the SQLite split-pool shape where the driver supports it:

- Write pool: one open connection, SQLite-compatible pragmas, and raw path DSNs.
- Read pool: separate pool derived from the write DSN.

Important local Turso differences from SQLite:

- The local Turso driver does not accept `file:` URI paths, so `gormdb` uses raw
  paths for local Turso.
- The local Turso driver does not enforce read-only mode from SQLite DSN flags,
  so `gormdb` sets the read pool to one connection and applies
  `PRAGMA query_only = 1` on that connection.
- Local Turso ignores `Config.ReadDSN`; its read pool is derived from
  `Config.DSN`.

In-memory local Turso reuses the write pool as the read pool for the same reason
as in-memory SQLite.

## Turso Cloud Sync Pattern

Turso Cloud support uses the new Turso Database sync model, not the legacy libSQL
direct client. Reads and writes go to a local Turso database file opened with
`tursogo`; callers explicitly synchronize that local database with Turso Cloud.

Use a `turso:` / `turso://` DSN to select Turso from a single DSN setting. Set
`Config.TursoDatabaseURL` to open a synced local Turso database while keeping the
remote URL out of the DSN. `Config.TursoRemoteURL` is a compatibility alias for
`TursoDatabaseURL`. A `remote_url` query parameter is still accepted for callers
that need a fully DSN-driven configuration, but explicit config fields override
it. Keep `Config.TursoAuthToken` separate so callers can source it from an
environment variable or secret store without embedding it in a logged DSN.
`gormdb` exposes the sync lifecycle as `Pools.TursoSync`:

- `Push` sends local changes to Turso Cloud.
- `Pull` fetches remote changes into the local database.
- `Checkpoint` checkpoints the local WAL.
- `Stats` returns sync statistics.

By default, synced Turso uses the same GORM pool for reads and writes. When
`Config.ReadDSN` is set, `gormdb` opens a separate read pool against the same
synced local database. `ReadDSN` acts as an opt-in for separate read-pool
ownership; the synced database path still comes from `Config.DSN`.
