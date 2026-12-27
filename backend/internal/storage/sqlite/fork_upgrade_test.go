package sqlite

import (
	"context"
	"database/sql"
	"fmt"
	"io/fs"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/pressly/goose/v3"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

var forkOnlyUpgradeMigrations = map[string]bool{
	"20261103045339017_session_parent_lineage.sql":                    true,
	"20261117154920868_tracker_intake_handled.sql":                    true,
	"20261117154943678_session_contract.sql":                          true,
	"20261117155101469_decision_ledger.sql":                           true,
	"20261117173439521_session_contract_supervision.sql":              true,
	"20261117180942523_session_overlap_notices.sql":                   true,
	"20261117183702303_allow_session_stalled_notifications.sql":       true,
	"20261117205507109_session_parent_host_lineage.sql":               true,
	"20261117212535459_report_verification.sql":                       true,
	"20261117222321128_pr_tamper_assessment.sql":                      true,
	"20261118045922851_verified_report_snapshot.sql":                  true,
	"20261118182508156_plan_first_state.sql":                          true,
	"20261118195032454_conversation_turn_provider_delivery_state.sql": true,
	"20261118232626352_decision_notifications.sql":                    true,
	"20261118232824790_decision_board.sql":                            true,
	"20261119220659132_decision_sync.sql":                             true,
	"20261120003512417_decision_identity_repair.sql":                  true,
	"20261125043000000_conversation_plan_mode.sql":                    true,
	"20261202000241867_a2ui_chat.sql":                                 true,
	"20261202183838940_backlog_tasks.sql":                             true,
	"20261206032731621_backlog_dispatch_marker.sql":                   true,
	"20261207082243655_automation_schedule_end.sql":                   true,
	"20261207082256398_automation_run_skipped_status.sql":             true,
	"20261216080113093_pr_watches.sql":                                true,
	"20261223093558556_backlog_origin_turn.sql":                       true,
	"20261224224125409_drop_a2ui_chat.sql":                            true,
	"20261227180538567_bot_reply_turns.sql":                           true,
	"20261227200209947_swarm_ended_notifications.sql":                 true,
}

func upstreamFirstFixture(t *testing.T, forkLineage, stalled bool) (string, *sql.DB) {
	t.Helper()
	dir, db := upstreamFirstFixtureBefore(t, forkLineage, stalled, "")
	forkMustExec(t, db, `INSERT INTO projects(id,path,registered_at) VALUES('upstream','/synthetic',CURRENT_TIMESTAMP);
 INSERT INTO sessions(id,project_id,num,activity_last_at,created_at,updated_at) VALUES
 ('parent','upstream',1,CURRENT_TIMESTAMP,CURRENT_TIMESTAMP,CURRENT_TIMESTAMP),
 ('child','upstream',2,CURRENT_TIMESTAMP,CURRENT_TIMESTAMP,CURRENT_TIMESTAMP);
 UPDATE sessions SET parent_session_id='parent' WHERE id='child';`)
	return dir, db
}

// upstreamFirstFixtureBefore builds the upstream-only schema from the
// migrations whose file names sort before stop (an empty stop takes them all)
// and holds no rows of its own.
func upstreamFirstFixtureBefore(t *testing.T, forkLineage, stalled bool, stop string) (string, *sql.DB) {
	t.Helper()
	files := fstest.MapFS{}
	entries, err := fs.ReadDir(migrationsFS, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		excluded := forkOnlyUpgradeMigrations[entry.Name()]
		if forkLineage && entry.Name() == "20261103045339017_session_parent_lineage.sql" || stalled && entry.Name() == "20261117183702303_allow_session_stalled_notifications.sql" {
			excluded = false
		}
		if excluded || stop != "" && entry.Name() >= stop {
			continue
		}
		name := "migrations/" + entry.Name()
		data, err := migrationsFS.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		text := string(data)
		switch entry.Name() {
		case "20261123180000000_browser_approval_notifications.sql",
			"20261215102110633_orchestrator_wake_outcomes.sql",
			"20261216132855659_retire_browser_approval_notifications.sql",
			"20261219163000000_turn_finished_notifications.sql":
			text = strings.ReplaceAll(text, "'needs_input', 'session_stalled',", "'needs_input',")
			text = strings.ReplaceAll(text, "'decision_needed', 'browser_approval'", "'browser_approval'")
			text = strings.ReplaceAll(text, "'decision_needed', 'orchestrator_message'", "'orchestrator_message'")
			text = strings.ReplaceAll(text, "session_id TEXT REFERENCES", "session_id TEXT NOT NULL REFERENCES")
			text = strings.ReplaceAll(text, ",\n    decision_call_id TEXT NOT NULL DEFAULT '',\n    decision_origin_host_id TEXT NOT NULL DEFAULT ''", "")
			text = strings.ReplaceAll(text, ",\n    decision_call_id, decision_origin_host_id", "")
			text = strings.ReplaceAll(text, ",\n       decision_call_id, decision_origin_host_id", "")
			text = strings.ReplaceAll(text, "CREATE UNIQUE INDEX idx_notifications_decision_call\n    ON notifications(decision_call_id) WHERE decision_call_id <> '';", "")
		case "20261130152106924_bots.sql":
			if forkLineage {
				break
			}
			text = strings.Replace(text, "ALTER TABLE sessions ADD COLUMN bot_id", "ALTER TABLE sessions ADD COLUMN parent_session_id TEXT REFERENCES sessions (id) ON DELETE SET NULL;\nCREATE INDEX idx_sessions_parent ON sessions (parent_session_id) WHERE parent_session_id IS NOT NULL;\nALTER TABLE sessions ADD COLUMN bot_id", 1)
		}
		files[name] = &fstest.MapFile{Data: []byte(text)}
	}
	dir := t.TempDir()
	db, err := sql.Open("ao-sqlite", databaseURI(dir)+pragmas)
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = db.Close() })
	gooseMu.Lock()
	goose.SetBaseFS(files)
	goose.SetLogger(goose.NopLogger())
	err = goose.SetDialect("sqlite3")
	if err == nil {
		err = goose.Up(db, "migrations", goose.WithAllowMissing())
	}
	goose.SetBaseFS(migrationsFS)
	gooseMu.Unlock()
	if err != nil {
		t.Fatalf("synthetic upstream pre-V2 schema: %v", err)
	}
	return dir, db
}

func TestForkUpgradeUpstreamFirst(t *testing.T) {
	dir, db := upstreamFirstFixture(t, false, false)
	forkMustExec(t, db, `CREATE INDEX upstream_custom_session_index ON sessions(display_name);`)
	_ = db.Close()
	for range 2 {
		store, err := Open(dir)
		if err != nil {
			t.Fatalf("open upstream-first: %v", err)
		}
		for _, tc := range []struct{ id, parent string }{{"parent", ""}, {"child", "parent"}} {
			got, found, err := store.GetSession(context.Background(), domain.SessionID(tc.id))
			if err != nil || !found || string(got.ParentSessionID) != tc.parent {
				t.Fatalf("read session %s: parent=%q found=%v err=%v", tc.id, got.ParentSessionID, found, err)
			}
		}
		for _, parent := range []domain.SessionID{"", "parent", "remote-parent"} {
			created, err := store.CreateSession(context.Background(), domain.SessionRecord{ProjectID: "upstream", Kind: "worker", Harness: "codex", Mode: "chat", ParentSessionID: parent})
			if err != nil {
				t.Fatalf("create session with parent %q: %v", parent, err)
			}
			got, found, err := store.GetSession(context.Background(), created.ID)
			if err != nil || !found || got.ParentSessionID != parent {
				t.Fatalf("read created session with parent %q: parent=%q found=%v err=%v", parent, got.ParentSessionID, found, err)
			}
		}
		_ = store.Close()
	}
	db, err := sql.Open("ao-sqlite", databaseURI(dir)+pragmas)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if _, err := db.Exec(`INSERT INTO notifications(id,session_id,type,title,created_at) VALUES('retired-approval','parent','browser_approval','no',CURRENT_TIMESTAMP)`); err == nil {
		t.Fatal("retired browser_approval kind was re-admitted after upstream-first reopen")
	}
	assertForkUpgradeSchema(t, db)
	for _, index := range []string{"idx_messages_sender_created", "idx_sessions_parent", "idx_sessions_remote_parent", "idx_sessions_live_subagents", "upstream_custom_session_index", "idx_notifications_decision_call", "idx_notifications_open_dedupe", "idx_notifications_source_dedupe"} {
		var count int
		if err := db.QueryRow(`SELECT count(*) FROM sqlite_master WHERE type='index' AND name=?`, index).Scan(&count); err != nil || count != 1 {
			t.Fatalf("index %s: %d %v", index, count, err)
		}
	}
}

func assertForkUpgradeSchema(t *testing.T, db *sql.DB) {
	t.Helper()
	var incoming int
	if err := db.QueryRow(`SELECT count(*) FROM goose_db_version WHERE is_applied=1 AND version_id IN(20261221150535087,20261222063955221,20261223093558556)`).Scan(&incoming); err != nil || incoming != 3 {
		t.Fatalf("incoming and newer fork migration receipts: %d %v", incoming, err)
	}
	if _, err := db.Exec(`SELECT cloud_origin FROM sessions; SELECT session_id, controller_generation, prompt_key FROM orchestrator_prompt_launches;`); err != nil {
		t.Fatalf("incoming upstream schema: %v", err)
	}
	for i, kind := range []domain.NotificationType{domain.NotificationNeedsInput, domain.NotificationSessionStalled, domain.NotificationReadyToMerge, domain.NotificationPRMerged, domain.NotificationPRClosedUnmerged, domain.NotificationReviewCompleted, domain.NotificationReviewChangesRequested, domain.NotificationDecisionNeeded} {
		id := fmt.Sprintf("invariant-%d", i)
		forkMustExec(t, db, `INSERT INTO notifications(id,session_id,type,title,source_key,created_at) VALUES(?,'parent',?,'invariant',?,CURRENT_TIMESTAMP)`, id, string(kind), id)
	}
	if _, err := db.Exec(`INSERT INTO notifications(id,session_id,type,title,created_at) VALUES('invalid','parent','unknown_type','invalid',CURRENT_TIMESTAMP)`); err == nil {
		t.Fatal("invalid notification type admitted")
	}
	forkMustExec(t, db, `INSERT INTO notifications(id,type,title,decision_call_id,decision_origin_host_id,created_at) VALUES('sessionless', 'decision_needed','call','call-id','host-id',CURRENT_TIMESTAMP)`)
	for index, predicate := range map[string]string{
		"idx_sessions_parent":         "WHERE parent_session_id <> ''",
		"idx_messages_sender_created": "WHERE sender_session_id <> ''",
		"idx_sessions_remote_parent":  "WHERE parent_host_id <> '' AND parent_session_id <> ''",
		"idx_sessions_live_subagents": "WHERE kind = 'subagent' AND is_terminated = 0",
	} {
		var ddl string
		if err := db.QueryRow(`SELECT sql FROM sqlite_master WHERE type='index' AND name=?`, index).Scan(&ddl); err != nil || !strings.Contains(strings.Join(strings.Fields(ddl), " "), predicate) {
			t.Fatalf("index %s predicate: %q err=%v", index, ddl, err)
		}
	}
	var parentNotNull, parentFK, foreignKeys int
	var parentDefault string
	if err := db.QueryRow(`SELECT "notnull", dflt_value FROM pragma_table_info('sessions') WHERE name='parent_session_id'`).Scan(&parentNotNull, &parentDefault); err != nil || parentNotNull != 1 || parentDefault != "''" {
		t.Fatalf("parent column shape: notnull=%d default=%q err=%v", parentNotNull, parentDefault, err)
	}
	if err := db.QueryRow(`SELECT count(*) FROM pragma_foreign_key_list('sessions') WHERE "from"='parent_session_id'`).Scan(&parentFK); err != nil || parentFK != 0 {
		t.Fatalf("parent foreign key remains: %d %v", parentFK, err)
	}
	if err := db.QueryRow(`PRAGMA foreign_keys`).Scan(&foreignKeys); err != nil || foreignKeys != 1 {
		t.Fatalf("foreign keys disabled: %d %v", foreignKeys, err)
	}
	for _, statement := range []string{
		`INSERT INTO notifications(id,session_id,type,title,created_at) VALUES('missing-session','absent','needs_input','invalid',CURRENT_TIMESTAMP)`,
		`INSERT INTO notifications(id,session_id,type,title,status,created_at) VALUES('invalid-status','parent','needs_input','invalid','unknown',CURRENT_TIMESTAMP)`,
		`INSERT INTO notifications(id,type,title,decision_call_id,created_at) VALUES('duplicate-call','decision_needed','duplicate','call-id',CURRENT_TIMESTAMP)`,
	} {
		if _, err := db.Exec(statement); err == nil {
			t.Fatalf("constraint lost: %s", statement)
		}
	}
	var integrity string
	if err := db.QueryRow(`PRAGMA integrity_check`).Scan(&integrity); err != nil || integrity != "ok" {
		t.Fatalf("integrity: %s %v", integrity, err)
	}
	rows, err := db.Query(`PRAGMA foreign_key_check`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	if rows.Next() {
		t.Fatal("foreign key violation")
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
}

func TestForkUpgradeNotificationRebuilds(t *testing.T) {
	for _, stalled := range []bool{false, true} {
		t.Run(fmt.Sprintf("stalled=%v", stalled), func(t *testing.T) {
			dir, db := upstreamFirstFixture(t, true, stalled)
			_ = db.Close()
			store, err := Open(dir)
			if err != nil {
				t.Fatalf("open with pending notification rebuilds: %v", err)
			}
			_ = store.Close()
			db, err = sql.Open("ao-sqlite", databaseURI(dir)+pragmas)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = db.Close() }()
			assertForkUpgradeSchema(t, db)
		})
	}
}

func TestForkUpgradeAtomicFailureAndRetry(t *testing.T) {
	dir, db := upstreamFirstFixture(t, false, false)
	forkMustExec(t, db, `INSERT INTO notifications(id,session_id,type,title,body,source_key,created_at) VALUES('approval','parent','needs_input','Needs input','keep','approval-key',CURRENT_TIMESTAMP);
 CREATE TRIGGER reject_fork_upgrade BEFORE INSERT ON goose_db_version WHEN NEW.version_id=20261118232626352 BEGIN SELECT RAISE(ABORT,'injected upgrade failure'); END;`)
	var before string
	if err := db.QueryRow(`SELECT group_concat(sql,';') FROM (SELECT sql FROM sqlite_master WHERE sql IS NOT NULL ORDER BY name)`).Scan(&before); err != nil {
		t.Fatal(err)
	}
	err := prepareForkUpstreamUpgrade(context.Background(), db)
	if err == nil || !strings.Contains(err.Error(), "injected upgrade failure") {
		t.Fatalf("expected injected error, got %v", err)
	}
	var after string
	if err := db.QueryRow(`SELECT group_concat(sql,';') FROM (SELECT sql FROM sqlite_master WHERE sql IS NOT NULL ORDER BY name)`).Scan(&after); err != nil {
		t.Fatal(err)
	}
	if before != after {
		t.Fatal("failed upgrade changed schema or indexes")
	}
	var receipts, nulls, rows, writable int
	if err := db.QueryRow(`SELECT count(*) FROM goose_db_version WHERE version_id IN(20261103045339017,20261117183702303,20261118232626352)`).Scan(&receipts); err != nil || receipts != 0 {
		t.Fatalf("failed upgrade recorded receipts: %d %v", receipts, err)
	}
	if err := db.QueryRow(`SELECT count(*) FROM sessions WHERE parent_session_id IS NULL`).Scan(&nulls); err != nil || nulls != 1 {
		t.Fatalf("failed upgrade changed roots: %d %v", nulls, err)
	}
	if err := db.QueryRow(`SELECT count(*) FROM notifications WHERE id='approval' AND body='keep'`).Scan(&rows); err != nil || rows != 1 {
		t.Fatalf("failed upgrade changed approvals: %d %v", rows, err)
	}
	if err := db.QueryRow(`PRAGMA writable_schema`).Scan(&writable); err != nil || writable != 0 {
		t.Fatalf("writable_schema left on: %d %v", writable, err)
	}
	forkMustExec(t, db, `DROP TRIGGER reject_fork_upgrade`)
	_ = db.Close()
	store, err := Open(dir)
	if err != nil {
		t.Fatalf("retry Open: %v", err)
	}
	_ = store.Close()
}

func TestForkUpgradeMissingLowerReceipts(t *testing.T) {
	dir := t.TempDir()
	store, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	_ = store.Close()
	db, err := sql.Open("ao-sqlite", databaseURI(dir)+pragmas)
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	defer func() { _ = db.Close() }()
	forkMustExec(t, db, `INSERT INTO projects(id,path,registered_at) VALUES('upstream','/synthetic',CURRENT_TIMESTAMP);
 INSERT INTO sessions(id,project_id,num,activity_last_at,created_at,updated_at) VALUES('parent','upstream',1,CURRENT_TIMESTAMP,CURRENT_TIMESTAMP,CURRENT_TIMESTAMP);
 INSERT INTO notifications(id,type,title,body,source_key,decision_call_id,decision_origin_host_id,created_at) VALUES('decision','decision_needed','Keep','keep decision','decision-source','original-call','original-host',CURRENT_TIMESTAMP);
 INSERT INTO notifications(id,session_id,type,title,body,created_at) VALUES('stalled','parent','session_stalled','Stalled','keep stalled',CURRENT_TIMESTAMP);
 CREATE INDEX fork_custom_notification_index ON notifications(title);
 DROP INDEX idx_messages_sender_created;
 DROP TABLE orchestrator_prompt_launches;
 ALTER TABLE sessions DROP COLUMN cloud_origin;
 DELETE FROM goose_db_version WHERE version_id IN(20261103045339017,20261117183702303,20261118232626352,20261221150535087,20261222063955221);`)
	var latest int
	if err := db.QueryRow(`SELECT count(*) FROM goose_db_version`).Scan(&latest); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()
	for range 2 {
		store, err = Open(dir)
		if err != nil {
			t.Fatalf("missing lower receipts: %v", err)
		}
		_ = store.Close()
	}
	db, err = sql.Open("ao-sqlite", databaseURI(dir)+pragmas)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	var body, call, host, source string
	if err := db.QueryRow(`SELECT body,decision_call_id,decision_origin_host_id,source_key FROM notifications WHERE id='decision'`).Scan(&body, &call, &host, &source); err != nil || body != "keep decision" || call != "original-call" || host != "original-host" || source != "decision-source" {
		t.Fatalf("decision metadata changed: %q %q %q %q %v", body, call, host, source, err)
	}
	var count int
	if err := db.QueryRow(`SELECT count(*) FROM notifications WHERE id IN('decision','stalled')`).Scan(&count); err != nil || count != 2 {
		t.Fatalf("notification data lost: %d %v", count, err)
	}
	if err := db.QueryRow(`SELECT count(*) FROM goose_db_version`).Scan(&count); err != nil || count != latest+5 {
		t.Fatalf("receipts not idempotent: %d want %d %v", count, latest+5, err)
	}
	if err := db.QueryRow(`SELECT count(*) FROM sqlite_master WHERE name IN('fork_custom_notification_index','idx_messages_sender_created')`).Scan(&count); err != nil || count != 2 {
		t.Fatalf("indexes lost: %d %v", count, err)
	}
	if _, err := db.Exec(`INSERT INTO notifications(id,session_id,type,title,created_at) VALUES('retired-approval','parent','browser_approval','no',CURRENT_TIMESTAMP)`); err == nil {
		t.Fatal("retired browser_approval kind was re-admitted after reopening with missing lower receipts")
	}
	assertForkUpgradeSchema(t, db)
}

func TestForkUpgradeFreshSchema(t *testing.T) {
	dir := t.TempDir()
	for range 2 {
		store, err := Open(dir)
		if err != nil {
			t.Fatalf("fresh Open: %v", err)
		}
		_ = store.Close()
	}
	db, err := sql.Open("ao-sqlite", databaseURI(dir)+pragmas)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if _, err := db.Exec(`INSERT INTO notifications(id,session_id,type,title,created_at) VALUES('retired-approval',NULL,'browser_approval','no',CURRENT_TIMESTAMP)`); err == nil {
		t.Fatal("retired browser_approval kind was re-admitted after two fresh Opens")
	}
	forkMustExec(t, db, `INSERT INTO sessions(id,num,activity_last_at,created_at,updated_at) VALUES('parent',1,CURRENT_TIMESTAMP,CURRENT_TIMESTAMP,CURRENT_TIMESTAMP)`)
	assertForkUpgradeSchema(t, db)
}

func TestForkUpgradeAlreadyAppliedWithoutBrowserType(t *testing.T) {
	dir := t.TempDir()
	store, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	_ = store.Close()
	db, err := sql.Open("ao-sqlite", databaseURI(dir)+pragmas)
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	defer func() { _ = db.Close() }()
	forkMustExec(t, db, `INSERT INTO sessions(id,num,activity_last_at,created_at,updated_at) VALUES('parent',1,CURRENT_TIMESTAMP,CURRENT_TIMESTAMP,CURRENT_TIMESTAMP);
 INSERT INTO notifications(id,type,title,decision_call_id,decision_origin_host_id,created_at) VALUES('decision','decision_needed','Keep','original-call','original-host',CURRENT_TIMESTAMP);
 PRAGMA writable_schema=ON;
 UPDATE sqlite_master SET sql=replace(sql, ', ''browser_approval''', '') WHERE type='table' AND name='notifications';
 PRAGMA writable_schema=RESET;`)
	if _, err := db.Exec(`INSERT INTO notifications(id,session_id,type,title,created_at) VALUES('before','parent','browser_approval','Approve',CURRENT_TIMESTAMP)`); err == nil {
		t.Fatal("fixture still admits browser approvals")
	}
	var receipts int
	if err := db.QueryRow(`SELECT count(*) FROM goose_db_version`).Scan(&receipts); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()
	store, err = Open(dir)
	if err != nil {
		t.Fatalf("previously affected Open: %v", err)
	}
	_ = store.Close()
	db, err = sql.Open("ao-sqlite", databaseURI(dir)+pragmas)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	var count int
	if err := db.QueryRow(`SELECT count(*) FROM goose_db_version`).Scan(&count); err != nil || count != receipts {
		t.Fatalf("existing receipts changed: %d want %d %v", count, receipts, err)
	}
	if err := db.QueryRow(`SELECT count(*) FROM notifications WHERE id='decision' AND decision_call_id='original-call' AND decision_origin_host_id='original-host'`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("decision changed: %d %v", count, err)
	}
	assertForkUpgradeSchema(t, db)
}

func TestForkUpgradeRefusesNonnullableDecisionSessions(t *testing.T) {
	_, db := upstreamFirstFixture(t, true, false)
	forkMustExec(t, db, `PRAGMA writable_schema=ON;
 UPDATE sqlite_master SET sql=replace(sql,'session_id TEXT NOT NULL REFERENCES sessions(id)','session_id TEXT NOT NULL REFERENCES sessions (id)') WHERE name='notifications' AND type='table';
 PRAGMA writable_schema=RESET;`)
	var before string
	if err := db.QueryRow(`SELECT sql FROM sqlite_master WHERE name='notifications'`).Scan(&before); err != nil {
		t.Fatal(err)
	}
	err := prepareForkUpstreamUpgrade(context.Background(), db)
	if err == nil || !strings.Contains(err.Error(), "notifications.session_id shape") {
		t.Fatalf("unsupported shape accepted: %v", err)
	}
	var after string
	if err := db.QueryRow(`SELECT sql FROM sqlite_master WHERE name='notifications'`).Scan(&after); err != nil {
		t.Fatal(err)
	}
	if before != after {
		t.Fatal("unsupported notification layout changed")
	}
	var receipts int
	if err := db.QueryRow(`SELECT count(*) FROM goose_db_version WHERE version_id IN(20261117183702303,20261118232626352)`).Scan(&receipts); err != nil || receipts != 0 {
		t.Fatalf("unsupported shape adopted: receipts=%d err=%v", receipts, err)
	}
}

func TestForkUpgradeDeletedParentKeepsLineage(t *testing.T) {
	dir, db := upstreamFirstFixture(t, false, false)
	forkMustExec(t, db, `UPDATE sessions SET is_terminated=1 WHERE id='parent';`)
	_ = db.Close()
	store, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if deleted, err := store.DeleteTerminatedSession(context.Background(), "parent"); err != nil || !deleted {
		_ = store.Close()
		t.Fatalf("delete parent: deleted=%v err=%v", deleted, err)
	}
	_ = store.Close()
	store, err = Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	got, found, err := store.GetSession(context.Background(), "child")
	if err != nil || !found || string(got.ParentSessionID) != "parent" {
		t.Fatalf("lineage after the parent was deleted: parent=%q found=%v err=%v", got.ParentSessionID, found, err)
	}
}
