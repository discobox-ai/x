package sharedfile

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

func TestReadFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "f")
	if err := os.WriteFile(path, []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	data, err := ReadFile(path, 0)
	if err != nil || string(data) != "hello" {
		t.Fatalf("ReadFile = %q, %v", data, err)
	}
	if _, err := ReadFile(filepath.Join(t.TempDir(), "missing"), 0); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("ReadFile of a missing file: got %v, want fs.ErrNotExist", err)
	}
}

func TestRetryReturnsOtherErrorsAtOnce(t *testing.T) {
	calls := 0
	want := errors.New("boom")
	if err := Retry(func() error { calls++; return want }, SharingTimeout); err != want || calls != 1 {
		t.Fatalf("Retry = %v after %d calls, want %v after 1", err, calls, want)
	}
}
