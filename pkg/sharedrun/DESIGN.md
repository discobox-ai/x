# Shared runs

- `Group[T].Do` runs one call at a time. A caller that arrives while a call
  runs joins it and gets its result. `golang.org/x/sync/singleflight` does
  the same per key, but its call runs on whatever context the first caller
  gave it, and it never stops when the callers leave.
- The call runs on a context of its own, detached from the first caller's
  with `context.WithoutCancel`, so that caller leaving does not end the call
  the others wait on. That context ends when the last waiting caller leaves.
- `commit` is the point past which stopping would leave work half done. A
  committed call runs to its end whoever waits, and a later caller joins it.
  `commit` returns false on a call already abandoned, which then returns.
- A caller that arrives while an abandoned call is still returning waits for
  it and then starts its own. Two calls never run at once, which is what a
  caller uses a `Group` for: a poll on a deadline that would otherwise start a
  second computation beside the one it gave up on.
- The call runs on a goroutine of its own, where nothing else recovers a
  panic. `Do` recovers it as a `*PanicError` with its stack, reports a call
  that ended with `runtime.Goexit` as `ErrExited`, and the run is
  finished in a defer whatever happens, so a later caller never joins a run
  that will never end.
