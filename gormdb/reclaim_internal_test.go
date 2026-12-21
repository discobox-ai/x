package gormdb

import (
	"testing"
	"time"
)

func TestNextReclaimPass(t *testing.T) {
	for _, tc := range []struct {
		name  string
		limit int
		took  time.Duration
		want  int
	}{
		{"a slow pass shrinks to the target", 800, 4 * reclaimPassTarget, 200},
		{"a page past the target still frees one", 1, 3 * reclaimPassTarget, 1},
		{"near the target it stays", 100, reclaimPassTarget * 3 / 4, 100},
		{"well under it doubles", 125, reclaimPassTarget / 10, 250},
		{"never past reclaimPassMax", 800, time.Millisecond, reclaimPassMax},
	} {
		if got := nextReclaimPass(tc.limit, tc.took); got != tc.want {
			t.Errorf("%s: nextReclaimPass(%d, %s) = %d, want %d", tc.name, tc.limit, tc.took, got, tc.want)
		}
	}
}
