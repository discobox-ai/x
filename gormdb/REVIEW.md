# gormdb review notes

- Every opener builds its GORM config with `defaultGormConfig`, never a
  `&gorm.Config{}` of its own. The synced-Turso opener once did, and fell back
  to GORM's default logger, which logs statements with their bound values.
- Keep `ParameterizedQueries` on in the default logger, and keep the `init`
  that sets `logger.RecorderParamsFilter`: `gormdb` cannot know what its
  callers store, a row can hold a credential, and the default logger writes
  every slow or failed statement to stdout. `ParameterizedQueries` alone does
  not cover `DB.Scan`, which GORM logs through `logger.Recorder`.
- The default logger hides bound values only. The driver's error text is
  logged as returned (a Postgres error can quote the value it rejected), and
  SQL built with values formatted into it is logged as written: pass values as
  bound parameters, never in the SQL string.
- A SQLite or local Turso pool is opened on `utcDB`, never with a DSN handed
  to the dialector. A pool opened from a DSN binds times in the caller's zone,
  and SQL then compares times by their wall clocks.
- A bound time is converted to text in `TimeFormat`, never only to `t.UTC()`.
  Times compare as text only when every value has one zone and a fraction
  whose trailing zeros sort right against what follows it. The Turso driver's
  RFC 3339 `Z` does not: `10:00:00Z` sorts after `10:00:00.3Z`.
- A change to the text a time is bound as is checked against the text already
  stored, not only against other bound values. A stored time in an older form
  compares by its characters against the new one: Turso's `T` sorts above a
  space, so its old rows sorted after every new bound time of the same date.
  The change ships with a `RewriteTimesUTC` that reads the older form.
- `RewriteTimesUTC` reads a page and rewrites it in one transaction on the
  write pool, never a read outside it: a write between the two would be
  overwritten with the row's old time. On SQLite `_txlock=immediate` holds
  other writers off; the Turso driver ignores `_txlock`, so on local Turso it
  is the write pool's one connection that does. Don't widen that pool or move
  the read to another connection. It pages from the smallest rowid, not from
  0, since a rowid can be 0 or below.
- A unique index's refusal is recognised with `IsUniqueViolation`, by the
  driver's error code. A backend added to `Open` is added to
  `IsUniqueViolation` and to `uniqueBackends` in the same change. Why:
  matching a refusal by its text alone missed local Turso's insert form
  `t.(a, b)`, so a duplicate on Turso went unrecognised, and nothing tested
  it (discobox-ai/discobox#2649).
- `TestIsUniqueViolationNamesTheIndex` runs on SQLite and local Turso always,
  and on Postgres only with `GORMDB_TEST_POSTGRES_DSN` set: run it with one
  for any change to `unique.go`. Synced Turso is not opened by the test; its
  connections are `tursogo`'s local ones (`driver_db.go`), so they return the
  same `ErrTursoConstraint`.
- `defaultGormConfig` never sets `TranslateError`. Why: GORM would replace a
  unique refusal with `gorm.ErrDuplicatedKey`, and `IsUniqueViolation`, which
  needs the driver's error, would answer false for every caller.
- `Open` runs no `VACUUM` and no `incremental_vacuum`, and sets `auto_vacuum`
  only on a file with no page. Why: a program that only reads a file, or runs
  briefly beside its owner, opens it the same way. Setting the pragma on a file
  already in the mode takes the write lock, so the open waits for a writer.
  `TestOpenDoesNotWaitForAWriter` covers an open and a reconnection.
- `journal_mode` for a SQLite write connection stays in `prepareSQLiteWriter`,
  after `auto_vacuum`, never in the write DSN. Why: WAL mode writes a new file's
  first page, and `auto_vacuum` set after it does nothing until a `VACUUM`.
- A pass of `Reclaim` keeps both bounds, the page cap and the time target.
  Why: passes sized by time alone doubled until one freed 51,200 pages.
- `Reclaim` begins at most one conversion for each `Open`. Why: owners call it
  again while they serve, after deletes that others can cause. A failing
  `VACUUM` retried there shuts out every other writer, each time.
- A pass runs in a transaction of `Pools.Write`, never of its `*sql.DB`. Why:
  callers wrap that handle to log transactions that hold the write connection
  (discobox's `writePool`), and one begun under it is missing from that log.
  `Reclaim`'s checkpoints and reads go through the handle too, so GORM's logger
  reports a slow one. The `VACUUM` is the only exception. It cannot run in a
  transaction, and `gorm.DB.Connection` takes a `*sql.Conn` that such a wrapper
  does not see either. `Reclaim` logs its start and end itself.
- No code runs `BEGIN` and `COMMIT` as plain statements. Use `Transaction` or
  `BeginTx`. Why: the driver can skip a statement whose context has ended and
  return no error. A skipped `COMMIT` leaves the pool's only write connection in
  an open transaction, which holds the write lock.
- A test that a file got shorter reads its size with `os.Stat` while the pools
  are open. Why: `page_count` drops when a pass commits, and the file only at a
  checkpoint. Closing the last connection also runs one, which hides a missing
  one.
- `Reclaim` checkpoints with `PASSIVE` after its passes. Why: `TRUNCATE` holds
  the write lock while it waits for readers, and owners call `Reclaim` while
  they serve. The one after a conversion is `TRUNCATE`, because the WAL then
  holds a copy of the whole database.
- Code that runs `PRAGMA wal_checkpoint` reads the row it answers. Why: SQLite
  reports a checkpoint that another connection stopped there, not as an error.
- A Postgres pool's idle limit equals its open limit, and
  `postgresMaxIdleTime` closes unused connections. Why: with an idle limit of
  5, `database/sql` closed up to 20 connections after every burst and dialed
  them again for the next one (discobox-ai/x#9). A higher `postgresMaxConns`
  is checked against the default `max_connections` of 100, which several
  servers share.
- A test of a Postgres pool's limits compares them with literal numbers, on
  both pools that `Open` returns. Why: a test that took its burst size from
  the pool's own `MaxOpenConnections` opened no connection on a pool that was
  never configured, where that value is 0, and passed.
