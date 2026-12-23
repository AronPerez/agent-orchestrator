package sqlite

import (
	"testing"
	"time"
)

func TestMigrateBacklogTasks(t *testing.T) {
	db := openMigratedTestDB(t)
	now := time.Now().UTC()
	if _, err := db.Exec(`INSERT INTO projects (id, path, registered_at) VALUES ('p', '/repo/p', ?)`, now); err != nil {
		t.Fatal(err)
	}
	insert := func(id string, seq int64, priority int, status string) error {
		_, err := db.Exec(`INSERT INTO backlog_tasks
			(id, project_id, name, prompt, priority, queue_seq, status, created_by, created_at, updated_at)
			VALUES (?, 'p', 'n', 'do it', ?, ?, ?, 'human', ?, ?)`, id, priority, seq, status, now, now)
		return err
	}
	if err := insert("task-1", 1, 2, "queued"); err != nil {
		t.Fatalf("insert a valid task: %v", err)
	}
	if err := insert("task-2", 1, 2, "queued"); err == nil {
		t.Fatal("a duplicate queue_seq was accepted")
	}
	if err := insert("task-3", 3, 4, "queued"); err == nil {
		t.Fatal("priority 4 was accepted")
	}
	if err := insert("task-4", 4, 1, "paused"); err == nil {
		t.Fatal("an unknown status was accepted")
	}
	var claims int64
	if err := db.QueryRow(`SELECT claim_count FROM backlog_tasks WHERE id = 'task-1'`).Scan(&claims); err != nil || claims != 0 {
		t.Fatalf("claim_count = %d, %v; want 0", claims, err)
	}
	if _, err := db.Exec(`DELETE FROM projects WHERE id = 'p'`); err != nil {
		t.Fatal(err)
	}
	var left int
	if err := db.QueryRow(`SELECT COUNT(*) FROM backlog_tasks`).Scan(&left); err != nil || left != 0 {
		t.Fatalf("tasks left after project delete = %d, %v; want 0", left, err)
	}
}

func TestBacklogOriginTurnMigratesWithQueuedTasks(t *testing.T) {
	const before, version = 20261221090000000, 20261223093558556
	db := openMigratedDatabaseCopy(t, before)
	forkMustExec(t, db, `INSERT INTO projects (id, path, registered_at) VALUES ('web', '/tmp/web', CURRENT_TIMESTAMP)`)
	forkMustExec(t, db, `INSERT INTO backlog_tasks (id, project_id, name, prompt, priority, queue_seq, status, created_by, created_at, updated_at)
		VALUES ('task-1', 'web', 'n', 'do it', 2, 1, 'queued', 'human', CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)`)

	upTo(t, db, version)
	var turn, status string
	if err := db.QueryRow(`SELECT origin_turn_id, status FROM backlog_tasks WHERE id = 'task-1'`).Scan(&turn, &status); err != nil || turn != "" || status != "queued" {
		t.Fatalf("existing task: turn = %q, status = %q, %v; want an empty turn on the queued task", turn, status, err)
	}
	downTo(t, db, before)
	upTo(t, db, version)
}
