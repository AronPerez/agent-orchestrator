package store_test

import (
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/sqlitetest"
)

// A replayed piece of text is looked up while the store is being written, and a long
// chat has very many events.
func TestStoredProviderEventIsFoundByItsIndex(t *testing.T) {
	dataDir := t.TempDir()
	sqlitetest.MustOpenAt(t, dataDir)
	query, err := os.ReadFile("../queries/text_start_fork.sql")
	mustNoError(t, err)
	db, err := sql.Open("sqlite", "file:"+filepath.Join(dataDir, "ao.db"))
	mustNoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	rows, err := db.Query("EXPLAIN QUERY PLAN "+strings.TrimPrefix(string(query), "-- name: ConversationProviderEventStored :one\n"), "conversation", "frame", "text_delta")
	mustNoError(t, err)
	defer func() { _ = rows.Close() }()
	var plan []string
	for rows.Next() {
		var id, parent, unused int
		var detail string
		mustNoError(t, rows.Scan(&id, &parent, &unused, &detail))
		plan = append(plan, detail)
	}
	mustNoError(t, rows.Err())
	if got := strings.Join(plan, "; "); !strings.Contains(got, "idx_conversation_provider_events_dedupe (conversation_id=? AND provider_event_id=?)") {
		t.Fatalf("query plan = %q, want the index on the event id", got)
	}
}
