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
