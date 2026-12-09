package sqlite

import "testing"

// Existing definitions and run history must come through unchanged: no limit,
// not ended, and the same rule, next run and statuses.
func TestAutomationScheduleEndMigrationKeepsExistingRows(t *testing.T) {
	const baseline int64 = 20261206032731621
	db := openMigratedDatabaseCopy(t, baseline)
	forkMustExec(t, db, `INSERT INTO automations(id,project_id,display_name,prompt,kind,harness,rrule_text,timezone,next_run_at,created_at,updated_at)
		VALUES ('daily',NULL,'Digest','Summarise','worker','codex','FREQ=DAILY;BYHOUR=9;BYMINUTE=0;BYSECOND=0','America/Chicago','2026-12-08 15:00:00+00:00',CURRENT_TIMESTAMP,CURRENT_TIMESTAMP)`)
	run := `INSERT INTO automation_runs(id,automation_id,scheduled_for,status,created_at,updated_at) VALUES (?,'daily',?,?,CURRENT_TIMESTAMP,CURRENT_TIMESTAMP)`
	forkMustExec(t, db, run, "done", "2026-12-06 15:00:00+00:00", "completed")
	if _, err := db.Exec(run, "early", "2026-12-07 15:00:00+00:00", "skipped"); err == nil {
		t.Fatal("a skipped run was stored before the migration")
	}

	upTo(t, db, 20261207082256398)
	var rule, next, status string
	var runsLeft, endedAt any
	if err := db.QueryRow(`SELECT rrule_text, next_run_at, runs_left, ended_at FROM automations WHERE id='daily'`).Scan(&rule, &next, &runsLeft, &endedAt); err != nil {
		t.Fatal(err)
	}
	if rule != "FREQ=DAILY;BYHOUR=9;BYMINUTE=0;BYSECOND=0" || runsLeft != nil || endedAt != nil {
		t.Fatalf("existing definition changed: %q next=%s runsLeft=%v endedAt=%v", rule, next, runsLeft, endedAt)
	}
	if err := db.QueryRow(`SELECT status FROM automation_runs WHERE id='done'`).Scan(&status); err != nil || status != "completed" {
		t.Fatalf("existing run = %q, %v", status, err)
	}
	forkMustExec(t, db, run, "later", "2026-12-07 15:00:00+00:00", "skipped")
	var integrity string
	if err := db.QueryRow(`PRAGMA integrity_check`).Scan(&integrity); err != nil || integrity != "ok" {
		t.Fatalf("integrity %s: %v", integrity, err)
	}

	downTo(t, db, baseline)
	if err := db.QueryRow(`SELECT status FROM automation_runs WHERE id='later'`).Scan(&status); err != nil || status != "failed" {
		t.Fatalf("skipped run after rollback = %q, %v; want failed", status, err)
	}
}
