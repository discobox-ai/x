//go:build !windows

// Package flock holds a lock file: an flock(2) on it, released when the
// file closes or the process ends, however it ends.
package flock

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
)

// ErrHeld is TryLock's answer when another process holds the lock.
var ErrHeld = errors.New("the lock is held")

// Lock waits for the lock at path, creating the file, and is its release.
func Lock(path string) (func(), error) { return lock(path, 0) }

// TryLock is Lock without waiting: ErrHeld when it's taken.
func TryLock(path string) (func(), error) { return lock(path, syscall.LOCK_NB) }

func lock(path string, flags int) (func(), error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return nil, err
	}
	for {
		err = syscall.Flock(int(file.Fd()), syscall.LOCK_EX|flags)
		if !errors.Is(err, syscall.EINTR) {
			break
		}
	}
	if err != nil {
		file.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, ErrHeld
		}
		return nil, err
	}
	return func() { file.Close() }, nil
}
