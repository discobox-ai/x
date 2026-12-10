package gormdb

import (
	"context"
	"testing"
)

// The synced-Turso opener needs a remote database, so no test opens it; this
// checks the config it shares with every other opener.
func TestDefaultGormConfigLoggerFiltersBoundValues(t *testing.T) {
	filter, ok := defaultGormConfig(Config{}).Logger.(interface {
		ParamsFilter(ctx context.Context, sql string, params ...any) (string, []any)
	})
	if !ok {
		t.Fatal("default logger has no ParamsFilter")
	}
	const sql = "INSERT INTO rows (id, body) VALUES (?, ?)"
	gotSQL, gotParams := filter.ParamsFilter(context.Background(), sql, "a", "s3cret-row-contents")
	if gotSQL != sql {
		t.Fatalf("filtered SQL = %q, want %q", gotSQL, sql)
	}
	if len(gotParams) != 0 {
		t.Fatalf("filtered params = %v, want none", gotParams)
	}
}
