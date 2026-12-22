//go:build !race

package sqlite

import (
	"database/sql"
	"strings"
	"testing"
)

func TestSessionStartedByUserBackfill(t *testing.T) {
	const (
		before   = 20261219210000000
		upstream = 20261220092013000
		fork     = 20261220092013001
	)

	db := openMigratedDatabaseCopy(t, before)
	reference, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reference.Close() })
	reference.SetMaxOpenConns(1)
	mustExec(t, reference, `CREATE TABLE sessions (id TEXT PRIMARY KEY, kind TEXT, parent_session_id TEXT, automation_run_id TEXT, import_source TEXT, client_request_hash TEXT);
		CREATE TABLE session_telemetry (session_id TEXT, created_by TEXT)`)
	mustExec(t, db, `INSERT INTO projects (id, path, registered_at) VALUES ('p', '/p', CURRENT_TIMESTAMP)`)
	sessions := []struct {
		id, kind, creator, hash, importSource, parent, parentHost string
		want                                                      int
	}{
		{id: "mine", kind: "worker", creator: "user", hash: "v1:ab", want: 1},
		{id: "moved", kind: "worker", creator: "user", hash: "ab"},
		{id: "orch", kind: "orchestrator", creator: "user", hash: "v1:ab"},
		{id: "spawned", kind: "worker", creator: "orchestrator"},
		{id: "intake", kind: "worker", creator: "automation"},
		{id: "old", kind: "worker", hash: "v1:ab"},
		{id: "imported", kind: "worker", importSource: `{"nativeId":"native","configDir":"/provider"}`, want: 1},
		{id: "child", kind: "worker", creator: "user", hash: "v1:ab", parent: "mine", parentHost: "parent-host"},
		{id: "imported-child", kind: "worker", importSource: `{"nativeId":"child-native","configDir":"/provider"}`, parent: "mine"},
	}
	for i, s := range sessions {
		mustExec(t, db, `INSERT INTO sessions (id, project_id, num, kind, harness, activity_state, activity_last_at, created_at, updated_at, client_request_hash, import_source, parent_session_id, parent_host_id)
			VALUES (?, 'p', ?, ?, 'codex', 'idle', CURRENT_TIMESTAMP, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP, ?, ?, ?, ?)`, s.id, i+1, s.kind, s.hash, s.importSource, s.parent, s.parentHost)
		var parent any
		if s.parent != "" {
			parent = s.parent
		}
		mustExec(t, reference, `INSERT INTO sessions (id, kind, parent_session_id, import_source, client_request_hash) VALUES (?, ?, ?, ?, ?)`, s.id, s.kind, parent, s.importSource, s.hash)
		if s.creator != "" {
			mustExec(t, db, `INSERT INTO session_telemetry (session_id, created_by) VALUES (?, ?)`, s.id, s.creator)
			mustExec(t, reference, `INSERT INTO session_telemetry (session_id, created_by) VALUES (?, ?)`, s.id, s.creator)
		}
	}
	body, err := migrationsFS.ReadFile("migrations/20261220092013000_session_started_by_user.sql")
	if err != nil {
		t.Fatal(err)
	}
	up, _, ok := strings.Cut(string(body), "-- +goose Down")
	if !ok {
		t.Fatal("upstream migration has no Down boundary")
	}
	mustExec(t, reference, up)
	upTo(t, db, upstream)
	upTo(t, db, fork)
	for _, s := range sessions {
		var got, upstreamGot int
		var parent, parentHost string
		if err := db.QueryRow(`SELECT started_by_user, parent_session_id, parent_host_id FROM sessions WHERE id = ?`, s.id).Scan(&got, &parent, &parentHost); err != nil {
			t.Fatal(err)
		}
		if err := reference.QueryRow(`SELECT started_by_user FROM sessions WHERE id = ?`, s.id).Scan(&upstreamGot); err != nil {
			t.Fatal(err)
		}
		if got != s.want || got != upstreamGot {
			t.Errorf("%s: fork started_by_user = %d, upstream = %d, want %d", s.id, got, upstreamGot, s.want)
		}
		if parent != s.parent || parentHost != s.parentHost {
			t.Errorf("%s: parent = %q/%q, want %q/%q", s.id, parentHost, parent, s.parentHost, s.parent)
		}
	}
	downTo(t, db, before)
}
