package sqlite

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"
)

func TestTimestampFenceInterruptedAndRetried(t *testing.T) {
	dir := t.TempDir()
	db := openMigratedTestDBIn(t, dir)
	if _, err := db.Exec(`WITH RECURSIVE ids(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM ids WHERE i<257)
 INSERT INTO sessions(id,num,harness,activity_state,activity_last_at,is_terminated,created_at,updated_at)
 SELECT 'fence-'||i,i,'aider','idle','2026-10-21 09:00:00 +0530 IST',0,'2026-10-21 09:00:00 +0530 IST','2026-10-21 09:00:00 +0530 IST' FROM ids`); err != nil {
		t.Fatal(err)
	}
	columns, err := timestampColumns(context.Background(), db)
	if err != nil {
		t.Fatal(err)
	}
	var group []timestampColumn
	for _, c := range columns {
		if c.table == "sessions" {
			group = append(group, c)
		}
	}
	if _, done, err := repairTimestampBatch(context.Background(), db, group, -1<<63); err != nil || done {
		t.Fatalf("first committed batch: done=%v err=%v", done, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := repairTimestamps(ctx, db); !errors.Is(err, context.Canceled) {
		t.Fatalf("interrupted fence: %v", err)
	}
	var remaining int
	if err := db.QueryRow(`SELECT count(*) FROM sessions WHERE CAST(created_at AS TEXT) LIKE '%IST'`).Scan(&remaining); err != nil || remaining != 1 {
		t.Fatalf("remaining=%d err=%v", remaining, err)
	}
	if _, err := db.Exec(`CREATE TABLE aaa_repair(at TIMESTAMP); INSERT INTO aaa_repair VALUES('2026-10-21 09:00:00 +0530 IST'); CREATE TRIGGER block_background BEFORE UPDATE ON aaa_repair BEGIN SELECT RAISE(ABORT,'background blocked'); END`); err != nil {
		t.Fatal(err)
	}
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := db.QueryRow(`SELECT count(*) FROM sessions WHERE CAST(created_at AS TEXT) LIKE '%IST'`).Scan(&remaining); err != nil || remaining != 0 {
		t.Fatalf("retry left %d legacy rows: %v", remaining, err)
	}
}

func TestTimestampFenceFailureDoesNotPublishReaders(t *testing.T) {
	dir := t.TempDir()
	db := openMigratedTestDBIn(t, dir)
	if _, err := db.Exec(`INSERT INTO projects(id,path,registered_at) VALUES('fence','/tmp/fence','2026-10-21 03:30:00 +0000 UTC'); INSERT INTO sessions(id,num,harness,activity_state,activity_last_at,is_terminated,created_at,updated_at)
 VALUES('fence',1,'aider','idle','2026-10-21 09:00:00 +0530 IST',0,'2026-10-21 09:00:00 +0530 IST','2026-10-21 09:00:00 +0530 IST');
 INSERT INTO reports(id,session_id,project_id,created_at,available_at) VALUES('blocked','fence','fence','2026-10-21 09:00:00 +0530 IST','2026-10-21 09:00:00 +0530 IST');
 CREATE TRIGGER block_fence BEFORE UPDATE ON reports BEGIN SELECT RAISE(ABORT,'fence blocked'); END;`); err != nil {
		t.Fatal(err)
	}
	first, err := Open(dir)
	if err == nil {
		_ = first.Close()
		t.Fatal("failed ordering repair published readers")
	}
	var raw string
	if err := db.QueryRow(`SELECT CAST(created_at AS TEXT) FROM sessions`).Scan(&raw); err != nil || !strings.HasSuffix(raw, "+0000 UTC") {
		t.Fatalf("later table stalled: %q %v", raw, err)
	}
	if _, err := db.Exec(`DROP TRIGGER block_fence`); err != nil {
		t.Fatal(err)
	}
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
}

func TestTimestampRepairTriggerInventory(t *testing.T) {
	db := openMigratedTestDB(t)
	columns, err := timestampColumns(context.Background(), db)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, column := range columns {
		seen[column.table] = true
	}
	for table := range timestampFenceTables {
		if !seen[table] {
			t.Errorf("fence table %q has no timestamp columns", table)
		}
	}
	// Every trigger on a repaired table must be reviewed for representation-only
	// updates. CDC is removed transactionally; only sessions changes revision.
	rows, err := db.Query(`SELECT name,sql FROM sqlite_master WHERE type='trigger'
 AND tbl_name IN (SELECT m.name FROM sqlite_master m,pragma_table_info(m.name) p
 WHERE m.type='table' AND upper(p.type) IN ('TIMESTAMP','DATETIME','DATE')) ORDER BY name`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	hash := sha256.New()
	for rows.Next() {
		var name, sql string
		if err := rows.Scan(&name, &sql); err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(hash, "%s\n%s\n", name, sql)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	// 2026-11-18: decision_calls_cdc_{insert,update,delete} write change_log,
	// which PreserveRepresentation removes; see TestRepairDoesNotPublishDecisionEvents.
	// 2026-11-19: decision_sync_{peers,conflicts}_cdc_* write change_log the same
	// way; see TestRepairDoesNotPublishDecisionSyncEvents.
	// review_run_worker_notice_pending only fires on status updates. Timestamp
	// repair preserves notice state (TestTimestampRepairPreservesReviewDoneNotices).
	// pr_cdc_update also watches the merge queue columns, which repair never writes.
	// PR update triggers ignore timestamp values. Repair preserves the NULL
	// status of review_observed_at and never inserts or deletes rows in the
	// PR, details, review or comment tables.
	// sessions_cdc_update also watches role_agent, owner_name, reviewer_harness,
	// and reviewer_agent_config, none of which repair writes, and stamps
	// CURRENT_TIMESTAMP into change_log.created_at when updated_at is preserved;
	// repair already removes emitted CDC rows transactionally.
	// review_cdc_insert and review_cdc_update fire only on inserts or updates OF
	// non-timestamp review-surface columns, so timestamp repair never fires them.
	// telemetry_lifetime_work_sessions_* fire on INSERT and on
	// is_task_preparation updates; repair does neither.
	// chat_attachment_leases_commit_* fire on inserts, or on updates OF text and
	// delivery_content_json only, so a representation-only timestamp rewrite
	// never fires them.
	// 2026-12-01: the upstream sync combines the decision triggers above with
	// upstream's sessions_cdc_update, telemetry_lifetime_work_sessions_* and
	// chat_attachment_leases_commit_*; the fork redefines none of them.
	// 2026-12-09: the sync with main redefines sessions_cdc_update (preserved
	// updated_at) and usage_bindings_cdc_update, which now fires only on state
	// or last_error_code changes that repair never writes, and adds the standard
	// timestamp guards of usage_browser_tool_counts. All are upstream's; the
	// fork redefines none of them.
	// 2026-12-20: the sync with main drops upstream's bots_cdc_* and
	// bot_repos_cdc_* triggers with the bot tables (20261219210000000). The
	// fork redefines no trigger there.
	// pr_checks_cdc_update also compares url, which repair never writes.
	// conversation_turn_settings_cdc_update fires only on updates OF the turn
	// settings columns and config_options_revision, none of which repair writes.
	// session_reads_cdc_* fire on inserts and on reply_at/read_at changes. Its
	// rows only ever hold canonical timestamps (the table postdates the legacy
	// encodings), and repair removes any emitted CDC rows transactionally.
	// Conversation message CDC changes only on inserts or revision changes, which repair never writes.
	// swarm_stop_mark_outlived fires only on updates of conversation_turns.state, which repair never writes.
	// swarm_requests_project_removed fires only when archived_at goes from NULL to set; repair keeps NULL and set as they are.
	// session_folders_cdc_* and session_folder_members_cdc_* fire on inserts, deletes, and
	// name or folder_id changes, none of which repair writes; a folder of standalone sessions has a NULL project_id.
	// sessions_cdc_update also watches manager_session_id, which repair never writes.
	// conversation_activities_settled_session_cdc fires only on status changes, and
	// conversation_turns_rolled_back_interaction_session_cdc only when rolled_back_at stops being NULL; repair does neither.
	// review_idle_stop_cdc_update fires only when idle_stopped_at is set or cleared; repair keeps NULL and set as they are.
	// swarm_keep_deleted_subagent_start fires AFTER DELETE on sessions. Repair only updates sessions.
	const reviewed = "b51e2f962cadcea407989b099250454424487406550e261af834bbb052083894"
	if got := fmt.Sprintf("%x", hash.Sum(nil)); got != reviewed {
		t.Fatalf("timestamp trigger inventory changed; review preservation logic before updating fingerprint: %s", got)
	}
}

func TestTimestampRepairIndexedBounds(t *testing.T) {
	db := openRepairDB(t)
	if _, err := db.Exec(`CREATE INDEX repair_at ON repair_times(at);
 WITH RECURSIVE ids(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM ids WHERE i<600)
 INSERT INTO repair_times(id,at) SELECT i,'2026-10-21 09:00:00 +0530 IST' FROM ids`); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	columns := []timestampColumn{{table: "repair_times", column: "at"}}
	first, last, done, err := timestampRepairBounds(ctx, db, columns)
	if err != nil || done || first != 1 || last != 600 {
		t.Fatalf("dense bounds=%d,%d done=%v err=%v", first, last, done, err)
	}
	batches := 0
	for !done {
		first, done, err = repairTimestampBatchMode(ctx, db, columns, first, true, last, nil)
		if err != nil {
			t.Fatal(err)
		}
		batches++
	}
	if batches != 3 {
		t.Fatalf("dense repair took %d batches, want 3", batches)
	}
	if _, _, done, err := timestampRepairBounds(ctx, db, columns); err != nil || !done {
		t.Fatalf("clean index done=%v err=%v", done, err)
	}
	if _, err := db.Exec(`UPDATE repair_times SET at='2026-10-21 09:00:00 +0530 IST' WHERE id=300`); err != nil {
		t.Fatal(err)
	}
	if first, last, done, err := timestampRepairBounds(ctx, db, columns); err != nil || done || first != 300 || last != 300 {
		t.Fatalf("sparse bounds=%d,%d done=%v err=%v", first, last, done, err)
	}
}

func TestOpenRetriesCommittedProgressAfterStartupRepairDeadline(t *testing.T) {
	dir := t.TempDir()
	db := openMigratedTestDBIn(t, dir)
	if _, err := db.Exec(`WITH RECURSIVE ids(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM ids WHERE i<2000)
 INSERT INTO sessions(id,num,harness,activity_state,activity_last_at,is_terminated,created_at,updated_at)
 SELECT 'late-'||i,i,'aider','idle','2026-10-21 09:00:00 +0530 IST',0,'2026-10-21 09:00:00 +0530 IST','2026-10-21 09:00:00 +0530 IST' FROM ids`); err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	defer slog.SetDefault(previous)
	counts, done := &repairScanCounts{}, make(chan struct{})
	counts.expireAfterBatch.Store(true)
	opts := repairScanOptions(t, counts, done)
	// Use the production budget so the injected deadline controls this test
	// even when race-instrumented SQLite takes longer to repair the fixture.
	opts.fenceBudget = timestampFenceTimeout
	// Inject a deadline into the second scan after one committed batch.
	// Committed progress must survive and the background pass resumes.
	s, err := openWithTimestampOptions(dir, opts)
	if !errors.Is(err, context.DeadlineExceeded) {
		if s != nil {
			_ = s.Close()
		}
		t.Fatalf("deadline must withhold readers: %v", err)
	}
	if n := counts.fenceRows.Load(); n != timestampRepairBatch {
		t.Errorf("fence repaired %d rows before its deadline, want %d", n, timestampRepairBatch)
	}
	if strings.Contains(logs.String(), "timestamp startup fence completed") {
		t.Fatalf("misleading deadline log: %s", logs.String())
	}
	// Already committed rows survive; retry the unfinished table on reopen.
	retryOpts := repairScanOptions(t, counts, done)
	retryOpts.fenceBudget = timestampFenceTimeout
	s, err = openWithTimestampOptions(dir, retryOpts)
	if err != nil {
		t.Fatal(err)
	}
	<-done
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	var legacy int
	if err := db.QueryRow(`SELECT count(*) FROM sessions WHERE CAST(created_at AS TEXT) LIKE '%IST'`).Scan(&legacy); err != nil || legacy != 0 {
		t.Fatalf("reopen left %d legacy rows: %v", legacy, err)
	}
}
