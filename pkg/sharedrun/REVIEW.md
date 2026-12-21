# Shared run review notes

- Finish the run in `call`'s defer: clear `Group.running`, cancel its context
  and close `done`, on a panic too. A run left in `running` with `done` open
  holds every later caller until its context ends, and none of them starts a
  call of its own.
- `committed` and `abandoned` are decided under `Group.mu`, and at most one is
  ever set. A last waiter leaving and the call committing race: the lock
  makes the call either see it was abandoned or be committed before anyone
  can abandon it.
- A test of overlap counts how many calls run at once, not only how many ran:
  the failure this package prevents is a second call starting beside one that
  was canceled and has not returned yet.
