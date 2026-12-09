package sqlite

import (
	"database/sql"
	"testing"
)

// forkMustExec is upstream's mustExec under another name: upstream's lives in a
// !race file, and the fork's migration tests also run in the race shards.
func forkMustExec(t *testing.T, db *sql.DB, query string, args ...any) {
	t.Helper()
	if _, err := db.Exec(query, args...); err != nil {
		t.Fatalf("exec %s: %v", query, err)
	}
}
