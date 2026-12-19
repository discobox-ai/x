# x

Generic Go libraries shared across Discobox projects. Nothing here knows about
Discobox itself; each package stands alone and is useful outside it.

| Package | What it is |
| --- | --- |
| [`config`](config) | A server's configuration from one file plus environment overrides: the Config struct is the source of truth, env names derive from key paths (`<PREFIX>_<KEY_PATH>`), unknown keys and misspelled variables fail, secrets accept `file:<path>`, and it generates the JSON schema and commented example file. |
| [`declared`](declared) | A directory of declared-by-file things: `.yaml` files that are metadata only, and scripts carrying a front-matter block. Derives each file's id, name and description, and lists a file it cannot use with the reason rather than dropping it. |
| [`diff`](pkg/diff) | A deterministic Myers shortest edit script over exact string tokens, with deletion preferred on tied frontier choices and a caller-supplied work budget. |
| [`gormdb`](gormdb) | GORM connection pools for SQLite, Postgres, and Turso, opened from a DSN. SQLite gets the split write/read pool that WAL wants: one writer with `_txlock=immediate`, many readers with `mode=ro`. SQLite and local Turso bind every time as UTC text, and `RewriteTimesUTC` rewrites times stored before. `IsUniqueViolation` says whether a write was refused by a given unique index, on every backend. `Pools.Reclaim` gives a SQLite file back the pages its database has freed. |
| [`filelock`](filelock) | Advisory exclusive locks on files, on Unix and Windows, released by the kernel when the holder dies however it dies: `TryAcquire` answers `ErrBusy` and records the holder (`ReadHolder` names it for a message), `Acquire` waits. |
| [`frontmatter`](frontmatter) | A script with a YAML metadata block at the top, delimited by `---`, `#---` or `//---`, and a stable id derived from its filename. Normalizes key spelling and value shape; what the fields mean is the reader's. |
| [`fsdurable`](fsdurable) | The calls that make a staged-and-renamed write durable rather than merely visible: flushing the file and its directory's entries, inside an `os.Root` when the tree is writable by others. |
| [`gitutil`](gitutil) | Running `git` as a subprocess and reading what it says — repository roots, status, refs. |
| [`id`](id) | Prefixed random identifiers: `<prefix>_<16 Crockford base32 chars>`, plus short-form resolution and the hyphenated spelling an ID takes in a hostname. |
| [`sharedrun`](pkg/sharedrun) | One call at a time, shared by the callers that overlap it and canceled once they have all gone, unless it has committed. A panic in the call is returned to its callers as an error. |
| [`selection`](selection) | Mouse gestures over a cell grid turned into a text selection: drag, double-click for a word, triple-click for a line, block mode. Reports the spans to highlight and the text they hold; it draws nothing and touches no clipboard. |
| [`sharedfile`](sharedfile) | The retry a file operation needs on Windows while another handle holds the file, for files shared between processes by renaming them into place. Elsewhere it is the call alone. |
| [`shorttmp`](shorttmp) | A temporary directory short enough to hold a Unix socket, for tests that bind one. |
| [`skillinstall`](skillinstall) | A program's agent skill installed into the skills directories agents read (`.claude/skills`, `.agents/skills`) in a home or a git worktree, and removed again: it replaces only a copy it recognizes as the program's own, writes it whole before renaming it in, and recovers an install stopped midway. |
| [`sse`](sse) | A server-sent events stream reader, and the heartbeat interval a server pings at and its readers time out on. |

## Versioning

Consumed at the latest commit on `main`; there are no tags yet.

```
go get github.com/discobox-ai/x@main
```
