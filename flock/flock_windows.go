package flock

import "errors"

// ErrHeld is TryLock's answer when another process holds the lock.
var ErrHeld = errors.New("the lock is held")

var errWindows = errors.New("flock: not supported on Windows")

// Lock is unsupported on Windows, where there is no flock(2).
func Lock(string) (func(), error) { return nil, errWindows }

// TryLock is unsupported on Windows, where there is no flock(2).
func TryLock(string) (func(), error) { return nil, errWindows }
