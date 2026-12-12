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
