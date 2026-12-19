//go:build !windows

package flock

import (
	"errors"
	"path/filepath"
	"testing"
)

func TestTryLockHeldUntilReleased(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sub", "lock")
	release, err := Lock(path)
	if err != nil {
		t.Fatalf("Lock: %v", err)
	}
	if _, err := TryLock(path); !errors.Is(err, ErrHeld) {
		t.Fatalf("TryLock while held: got %v, want ErrHeld", err)
	}
	release()
	again, err := TryLock(path)
	if err != nil {
		t.Fatalf("TryLock after release: %v", err)
	}
	again()
}
