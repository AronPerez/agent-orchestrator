package sqlite

import (
	"context"
	"database/sql"
	"fmt"
	"math"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pressly/goose/v3"

	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/gen"
)

const (
	forkBeforeDropBots = 20261219200000000
	forkDropBots       = 20261219210000000
)

// The eleven upstream tables the fork changes. Upstream's bot retirement may
// only touch the bot columns, rows and words in them.
var forkChangedTables = []string{
	"app_settings", "automation_runs", "automations", "change_log", "conversation_turns",
	"conversations", "notifications", "pr", "reports", "session_artifacts", "sessions",
}

// The Decision Ledger's own tables. The retirement must not write them.
var forkLedgerTables = []string{"decision_calls", "decision_entries", "decision_sync_peers", "decision_sync_conflicts"}

var forkDropBotsDroppedColumns = map[string][]string{
	"sessions":     {"bot_id", "bot_repo_id"},
	"app_settings": {"bots_experience"},
}

func forkColumns(t *testing.T, db *sql.DB, table string) []string {
	t.Helper()
	rows, err := db.Query(`SELECT name FROM pragma_table_info(?) ORDER BY cid`, table)
	if err != nil {
		t.Fatalf("columns of %s: %v", table, err)
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		out = append(out, name)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// forkRows reads every row of table as column name to printed value, keyed by
// the row's first column.
func forkRows(t *testing.T, db *sql.DB, table string, columns []string) map[string]map[string]string {
	t.Helper()
	rows, err := db.Query(`SELECT "` + strings.Join(columns, `", "`) + `" FROM "` + table + `"`)
	if err != nil {
		t.Fatalf("rows of %s: %v", table, err)
	}
	defer func() { _ = rows.Close() }()
	out := map[string]map[string]string{}
	for rows.Next() {
		values := make([]any, len(columns))
		targets := make([]any, len(columns))
		for i := range values {
			targets[i] = &values[i]
		}
		if err := rows.Scan(targets...); err != nil {
			t.Fatal(err)
		}
		row := map[string]string{}
		for i, column := range columns {
			if raw, ok := values[i].([]byte); ok {
				values[i] = string(raw)
			}
			row[column] = fmt.Sprintf("%T:%v", values[i], values[i])
		}
		out[row[columns[0]]] = row
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// forkSchemaObjects lists the indexes and triggers on the fork-changed tables
// and on the decision tables, by name, with their SQL.
func forkSchemaObjects(t *testing.T, db *sql.DB) map[string]string {
	t.Helper()
	rows, err := db.Query(`SELECT type || ' ' || name, COALESCE(sql, '') FROM sqlite_schema
		WHERE type IN ('index', 'trigger') AND (tbl_name IN ('` + strings.Join(forkChangedTables, `', '`) + `') OR tbl_name LIKE 'decision_%')`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	out := map[string]string{}
	for rows.Next() {
		var name, text string
		if err := rows.Scan(&name, &text); err != nil {
			t.Fatal(err)
		}
		out[name] = text
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func forkCount(t *testing.T, db *sql.DB, query string) int {
	t.Helper()
	var n int
	if err := db.QueryRow(query).Scan(&n); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return n
}

func forkSeedBotsAndDecisions(t *testing.T, db *sql.DB) {
	t.Helper()
	const at = "2026-12-19T08:00:00Z"
	forkMustExec(t, db, `INSERT INTO projects (id, path, registered_at) VALUES ('web', '/tmp/web', ?)`, at)
	forkMustExec(t, db, `UPDATE app_settings SET bots_experience = 1, a2ui_chat = 1, session_retention_days = 30`)
	forkMustExec(t, db, `INSERT INTO sessions (id, project_id, kind, num, activity_state, is_terminated, created_at, updated_at, activity_last_at)
		VALUES ('web-1', 'web', 'worker', 1, 'idle', 0, ?, ?, ?)`, at, at, at)
	// The bot, its settings, its repo, its home session and a worker linked to the repo.
	forkMustExec(t, db, `INSERT INTO bots (id, name, color, settings, created_at, updated_at)
		VALUES ('bot-1', 'Ops', 'blue', '{"version":1,"approvals":"ask"}', ?, ?)`, at, at)
	forkMustExec(t, db, `INSERT INTO bot_repos (id, bot_id, name, path, added_at) VALUES ('repo-1', 'bot-1', 'api', '/tmp/api', ?)`, at)
	forkMustExec(t, db, `INSERT INTO sessions (id, kind, bot_id, num, activity_state, is_terminated, is_pinned, pinned_at, created_at, updated_at, activity_last_at)
		VALUES ('home-1', 'bot', 'bot-1', 1, 'idle', 0, 1, ?, ?, ?, ?)`, at, at, at, at)
	forkMustExec(t, db, `INSERT INTO sessions (id, kind, bot_id, bot_repo_id, parent_session_id, parent_host_id, goal, num, activity_state, is_terminated, created_at, updated_at, activity_last_at)
		VALUES ('bw-1', 'worker', 'bot-1', 'repo-1', 'home-1', 'h_parent', 'Ship the fix', 2, 'active', 0, ?, ?, ?)`, at, at, at)
	forkMustExec(t, db, `INSERT INTO session_bot_repos (session_id, bot_repo_id, position) VALUES ('bw-1', 'repo-1', 0)`)
	forkMustExec(t, db, `UPDATE bots SET home_session_id = 'home-1', name = 'Ops bot' WHERE id = 'bot-1'`)
	// The bot's conversation, and other rows the fork-changed tables hold for its sessions.
	forkMustExec(t, db, `INSERT INTO conversations (id, scope, session_id, current_session_id, plan_mode, created_at, updated_at)
		VALUES ('conv-bot', 'session', 'home-1', 'home-1', 1, ?, ?)`, at, at)
	forkMustExec(t, db, `INSERT INTO conversation_turns (id, conversation_id, handled_by_session_id, state, provider_delivery_state, requested_at)
		VALUES ('turn-bot-1', 'conv-bot', 'home-1', 'completed', 'accepted', ?), ('turn-bot-2', 'conv-bot', 'home-1', 'completed', 'accepted', ?)`, at, at)
	forkMustExec(t, db, `INSERT INTO reports (id, session_id, project_id, state, note, created_at, available_at, verification_state)
		VALUES ('report-bot', 'bw-1', '', 'checkpoint', 'Half way', ?, ?, 'passed')`, at, at)
	forkMustExec(t, db, `INSERT INTO session_artifacts (id, session_id, path, created_at, role) VALUES ('artifact-bot', 'bw-1', 'plan.md', ?, 'plan_approval')`, at)
	forkMustExec(t, db, `INSERT INTO pr (url, session_id, number, updated_at, tamper_assessment_json)
		VALUES ('https://github.com/acme/api/pull/7', 'bw-1', 7, ?, '{"verdict":"clean","checkedFiles":3}')`, at)
	forkMustExec(t, db, `INSERT INTO automations (id, project_id, display_name, prompt, kind, rrule_text, timezone, next_run_at, runs_left, created_at, updated_at)
		VALUES ('auto-1', 'web', 'Nightly', 'Check the build', 'worker', 'FREQ=DAILY', 'UTC', ?, 3, ?, ?)`, at, at, at)
	forkMustExec(t, db, `INSERT INTO automation_runs (id, automation_id, scheduled_for, session_id, status, created_at, updated_at)
		VALUES ('run-1', 'auto-1', ?, 'bw-1', 'skipped', ?, ?)`, at, at, at)
	// The fork's Decision Ledger, written after the bot events above: entries,
	// two calls that still wait for the human (state needs_you), a sync peer and
	// a sync conflict. Their own triggers write the decision events of both kinds.
	forkMustExec(t, db, `INSERT INTO decision_entries (id, origin, origin_seq, stamp_wall, stamp_counter, call_id, kind, payload, written_at, author_kind, author_surface, author_session)
		VALUES ('entry-1', 'h_local', 1, 1, 1, 'dec_bot', 'raise', '{"title":"Ship the fix?"}', ?, 'agent', 'cli', 'bw-1'),
		       ('entry-2', 'h_local', 2, 2, 1, 'dec_web', 'raise', '{"title":"Which base?"}', ?, 'agent', 'cli', 'web-1'),
		       ('entry-3', 'h_peer', 1, 3, 1, 'dec_web', 'note', '{"text":"See the plan"}', ?, 'human', 'desktop', '')`, at, at, at)
	forkMustExec(t, db, `INSERT INTO decision_calls (call_id, origin, project_id, owner_session_id, state, raised_at, last_wall, last_counter, body)
		VALUES ('dec_bot', 'h_local', '', 'bw-1', 'needs_you', ?, 1, 1, '{"title":"Ship the fix?"}'), ('dec_web', 'h_local', 'web', 'web-1', 'needs_you', ?, 2, 1, '{"title":"Which base?"}')`, at, at)
	forkMustExec(t, db, `UPDATE decision_calls SET last_wall = 3, search_text = 'Which base? See the plan' WHERE call_id = 'dec_web'`)
	forkMustExec(t, db, `INSERT INTO decision_sync_peers (host_id, label, direction, created_at, in_sync, peer_vector) VALUES ('h_peer', 'Peer', 'outbound', ?, 1, '{"h_peer":1}')`, at)
	forkMustExec(t, db, `INSERT INTO decision_sync_conflicts (origin, origin_seq, local_entry_id, remote_entry_id, peer_host_id, detected_at) VALUES ('h_peer', 9, 'entry-x', 'entry-y', 'h_peer', ?)`, at)
	// Decision notifications. Two are unread and their calls still wait: one is
	// linked to the bot's worker, one has no session, which is how the daemon
	// writes them. The read one names a call that no longer exists. Then one
	// ordinary unread notification of the bot's worker.
	forkMustExec(t, db, `INSERT INTO notifications (id, session_id, project_id, type, title, body, status, created_at, source_key, decision_call_id, decision_origin_host_id)
		VALUES ('n-dec-bot', 'bw-1', NULL, 'decision_needed', 'Decide', 'Body', 'unread', ?, 'decision:dec_bot', 'dec_bot', 'h_local'),
		       ('n-dec-web', NULL, NULL, 'decision_needed', 'Decide', 'Body', 'unread', ?, 'decision:dec_web', 'dec_web', 'h_local'),
		       ('n-dec-read', NULL, NULL, 'decision_needed', 'Decide', 'Body', 'read', ?, 'decision:dec_old', 'dec_old', 'h_peer'),
		       ('n-stalled', 'web-1', 'web', 'session_stalled', 'Stalled', 'Body', 'unread', ?, 'stalled:web-1', '', ''),
		       ('n-bot-turn', 'bw-1', NULL, 'turn_finished', 'Done', 'Reply', 'unread', ?, 'turn:bw-1', '', '')`, at, at, at, at, at)
}

// A fork database with decision events, decision notifications and a bot that
// has settings, a repo, a session link and a conversation takes upstream's bot
// retirement: the bot rows and words go, and everything the fork stores stays.
func TestForkDropBotsKeepsForkData(t *testing.T) {
	db := openMigratedDatabaseCopy(t, forkBeforeDropBots)
	forkSeedBotsAndDecisions(t, db)
	if order := forkChangeLogWords(t, db); !slices.Equal(order, []string{"review_run_updated", "bot_created", "bot_updated", "bot_deleted", "decision_updated", "decision_sync_updated"}) {
		t.Fatalf("a fork database lists the words as %v", order)
	}
	assertForkDropBotsKeepsForkData(t, db)
}

// forkChangeLogWords returns, in the order change_log lists them, the words
// the bot and decision migrations put after review_run_updated.
func forkChangeLogWords(t *testing.T, db *sql.DB) []string {
	t.Helper()
	var text string
	if err := db.QueryRow(`SELECT sql FROM sqlite_schema WHERE type = 'table' AND name = 'change_log'`).Scan(&text); err != nil {
		t.Fatal(err)
	}
	words := []string{"review_run_updated", "bot_created", "bot_updated", "bot_deleted", "decision_updated", "decision_sync_updated"}
	words = slices.DeleteFunc(words, func(word string) bool { return !strings.Contains(text, "'"+word+"'") })
	slices.SortFunc(words, func(a, b string) int { return strings.Index(text, "'"+a+"'") - strings.Index(text, "'"+b+"'") })
	return words
}

// forkAdoptedUpstreamBotsDatabase is an upstream database that already had
// bots when it adopted the fork, stopped before the retirement: the decision
// migrations arrive late (goose's allow-missing path, as migrate() runs it)
// and insert their words in front of the bot words.
func forkAdoptedUpstreamBotsDatabase(t *testing.T) *sql.DB {
	t.Helper()
	_, db := upstreamFirstFixtureBefore(t, false, false, "20261219210000000_drop_bots.sql")
	if order := forkChangeLogWords(t, db); !slices.Equal(order, []string{"review_run_updated", "bot_created", "bot_updated", "bot_deleted"}) {
		t.Fatalf("the upstream database lists the words as %v", order)
	}
	if err := prepareForkUpstreamUpgrade(context.Background(), db); err != nil {
		t.Fatalf("prepare fork adoption: %v", err)
	}
	gooseMu.Lock()
	goose.SetBaseFS(migrationsFS)
	goose.SetLogger(goose.NopLogger())
	err := goose.SetDialect("sqlite3")
	if err == nil {
		err = goose.UpTo(db, "migrations", forkBeforeDropBots, goose.WithAllowMissing())
	}
	gooseMu.Unlock()
	if err != nil {
		t.Fatalf("adopt the fork before the bot retirement: %v", err)
	}
	if order := forkChangeLogWords(t, db); !slices.Equal(order, []string{"review_run_updated", "decision_updated", "decision_sync_updated", "bot_created", "bot_updated", "bot_deleted"}) {
		t.Fatalf("the adopted database lists the words as %v", order)
	}
	return db
}

// The same retirement on an upstream database that had bots first and adopted
// the fork afterwards, where the bot words stand after the decision words.
func TestForkDropBotsAfterAdoptingUpstreamBots(t *testing.T) {
	db := forkAdoptedUpstreamBotsDatabase(t)
	forkSeedBotsAndDecisions(t, db)
	assertForkDropBotsKeepsForkData(t, db)
}

// Going back and dropping again works on the adopted order too.
func TestForkDropBotsDownAndUpAgainAfterAdoptingUpstreamBots(t *testing.T) {
	db := forkAdoptedUpstreamBotsDatabase(t)
	forkSeedBotsAndDecisions(t, db)
	assertForkDropBotsDownAndUpAgain(t, db)
}

func assertForkDropBotsKeepsForkData(t *testing.T, db *sql.DB) {
	t.Helper()
	counts := []struct{ name, before, after string }{
		{"bots", `SELECT COUNT(*) FROM bots`, `SELECT COUNT(*) FROM sqlite_schema WHERE name = 'bots'`},
		{"bot_repos", `SELECT COUNT(*) FROM bot_repos`, `SELECT COUNT(*) FROM sqlite_schema WHERE name = 'bot_repos'`},
		{"session_bot_repos", `SELECT COUNT(*) FROM session_bot_repos`, `SELECT COUNT(*) FROM sqlite_schema WHERE name = 'session_bot_repos'`},
		{"sessions.bot_id and bot_repo_id columns", `SELECT COUNT(*) FROM pragma_table_info('sessions') WHERE name IN ('bot_id', 'bot_repo_id')`, ""},
		{"sessions of kind bot", `SELECT COUNT(*) FROM sessions WHERE kind = 'bot'`, ""},
		{"change_log bot events", `SELECT COUNT(*) FROM change_log WHERE event_type IN ('bot_created', 'bot_updated', 'bot_deleted')`, ""},
		{"change_log decision_updated", `SELECT COUNT(*) FROM change_log WHERE event_type = 'decision_updated'`, ""},
		{"change_log decision_sync_updated", `SELECT COUNT(*) FROM change_log WHERE event_type = 'decision_sync_updated'`, ""},
		{"decision notifications", `SELECT COUNT(*) FROM notifications WHERE type = 'decision_needed'`, ""},
		{"unread decision notifications", `SELECT COUNT(*) FROM notifications WHERE type = 'decision_needed' AND status = 'unread'`, ""},
		{"notifications", `SELECT COUNT(*) FROM notifications`, ""},
		{"decision_calls", `SELECT COUNT(*) FROM decision_calls`, ""},
		{"sessions", `SELECT COUNT(*) FROM sessions`, ""},
		{"conversations", `SELECT COUNT(*) FROM conversations`, ""},
		{"conversation_turns", `SELECT COUNT(*) FROM conversation_turns`, ""},
		{"reports", `SELECT COUNT(*) FROM reports`, ""},
		{"session_artifacts", `SELECT COUNT(*) FROM session_artifacts`, ""},
		{"pr", `SELECT COUNT(*) FROM pr`, ""},
		{"automations", `SELECT COUNT(*) FROM automations`, ""},
		{"automation_runs", `SELECT COUNT(*) FROM automation_runs`, ""},
		{"app_settings", `SELECT COUNT(*) FROM app_settings`, ""},
	}
	want := map[string][2]int{
		"bots": {1, 0}, "bot_repos": {1, 0}, "session_bot_repos": {1, 0},
		"sessions.bot_id and bot_repo_id columns": {2, 0}, "sessions of kind bot": {1, 0},
		"change_log bot events": {3, 0}, "change_log decision_updated": {3, 3}, "change_log decision_sync_updated": {2, 2},
		"decision notifications": {3, 3}, "unread decision notifications": {2, 2}, "notifications": {5, 5},
		"decision_calls": {2, 2}, "sessions": {3, 3}, "conversations": {1, 1}, "conversation_turns": {2, 2},
		"reports": {1, 1}, "session_artifacts": {1, 1}, "pr": {1, 1}, "automations": {1, 1}, "automation_runs": {1, 1},
		"app_settings": {1, 1},
	}

	beforeCounts := map[string]int{}
	for _, c := range counts {
		beforeCounts[c.name] = forkCount(t, db, c.before)
	}
	keptColumns := map[string][]string{}
	beforeRows := map[string]map[string]map[string]string{}
	for _, table := range forkChangedTables {
		for _, column := range forkColumns(t, db, table) {
			if !slices.Contains(forkDropBotsDroppedColumns[table], column) {
				keptColumns[table] = append(keptColumns[table], column)
			}
		}
		beforeRows[table] = forkRows(t, db, table, keptColumns[table])
	}
	beforeLedger := map[string]map[string]map[string]string{}
	for _, table := range forkLedgerTables {
		beforeLedger[table] = forkRows(t, db, table, forkColumns(t, db, table))
		if len(beforeLedger[table]) == 0 {
			t.Fatalf("%s is empty before the drop", table)
		}
	}
	beforeObjects := forkSchemaObjects(t, db)
	maxSeqBefore := forkCount(t, db, `SELECT MAX(seq) FROM change_log`)

	upTo(t, db, forkDropBots)

	for _, c := range counts {
		query := c.after
		if query == "" {
			query = c.before
		}
		after := forkCount(t, db, query)
		t.Logf("%-40s before=%d after=%d", c.name, beforeCounts[c.name], after)
		if got := [2]int{beforeCounts[c.name], after}; got != want[c.name] {
			t.Errorf("%s: before, after = %v, want %v", c.name, got, want[c.name])
		}
	}

	// The Decision Ledger's own tables are row for row what they were.
	for _, table := range forkLedgerTables {
		if after := forkRows(t, db, table, forkColumns(t, db, table)); !reflect.DeepEqual(after, beforeLedger[table]) {
			t.Errorf("%s rows changed:\nbefore %v\nafter  %v", table, beforeLedger[table], after)
		}
	}
	if n := forkCount(t, db, `SELECT COUNT(*) FROM pr WHERE tamper_assessment_json = '{"verdict":"clean","checkedFiles":3}'`); n != 1 {
		t.Errorf("the pull request lost its tamper assessment")
	}

	// No fork-changed table lost a column other than the bot ones.
	for _, table := range forkChangedTables {
		if got := forkColumns(t, db, table); !slices.Equal(got, keptColumns[table]) {
			t.Errorf("%s columns after the drop = %v, want %v", table, got, keptColumns[table])
		}
	}

	// Eight of the eleven tables are not written at all.
	for _, table := range []string{"app_settings", "automation_runs", "automations", "conversation_turns", "conversations", "pr", "reports", "session_artifacts"} {
		if after := forkRows(t, db, table, keptColumns[table]); !reflect.DeepEqual(after, beforeRows[table]) {
			t.Errorf("%s rows changed:\nbefore %v\nafter  %v", table, beforeRows[table], after)
		}
	}

	// sessions: the project session is untouched; the bot's sessions are archived
	// as upstream does (its session triggers stamp terminated_at and revision)
	// and keep every other value, the fork's lineage included.
	afterSessions := forkRows(t, db, "sessions", keptColumns["sessions"])
	archived := []string{"kind", "is_terminated", "activity_state", "is_pinned", "pinned_at", "terminated_at", "revision"}
	for id, before := range beforeRows["sessions"] {
		after := afterSessions[id]
		for column, value := range before {
			if after[column] != value && (strings.HasSuffix(id, "web-1") || !slices.Contains(archived, column)) {
				t.Errorf("session %s column %s: %s became %s", id, column, value, after[column])
			}
		}
	}
	if n := forkCount(t, db, `SELECT COUNT(*) FROM sessions WHERE id IN ('home-1', 'bw-1') AND kind = 'worker' AND is_terminated = 1 AND activity_state = 'exited' AND is_pinned = 0 AND pinned_at IS NULL`); n != 2 {
		t.Errorf("archived bot sessions = %d, want 2", n)
	}
	if n := forkCount(t, db, `SELECT COUNT(*) FROM sessions WHERE id = 'bw-1' AND parent_session_id = 'home-1' AND parent_host_id = 'h_parent' AND goal = 'Ship the fix'`); n != 1 {
		t.Errorf("the bot worker lost its fork lineage or goal")
	}

	// notifications: only the bot worker's ordinary unread notification is marked
	// read. Decision notifications, the bot worker's too, are exactly as they were.
	afterNotifications := forkRows(t, db, "notifications", keptColumns["notifications"])
	for id, before := range beforeRows["notifications"] {
		after := afterNotifications[id]
		for column, value := range before {
			if after[column] == value {
				continue
			}
			if strings.HasSuffix(id, "n-bot-turn") && column == "status" && strings.HasSuffix(after[column], ":read") {
				continue
			}
			t.Errorf("notification %s column %s: %s became %s", id, column, value, after[column])
		}
	}
	if n := forkCount(t, db, `SELECT COUNT(*) FROM notifications WHERE id = 'n-bot-turn' AND status = 'read'`); n != 1 {
		t.Errorf("the bot worker's turn notification was not marked read")
	}

	// change_log: every row that is not a bot event is byte for byte the same,
	// and the only new rows are upstream's session_updated events for the
	// archived sessions.
	afterEvents := forkRows(t, db, "change_log", keptColumns["change_log"])
	for seq, before := range beforeRows["change_log"] {
		after, kept := afterEvents[seq]
		isBot := strings.Contains(before["event_type"], ":bot_")
		if isBot == kept {
			t.Errorf("change_log %s (%s): kept=%v", seq, before["event_type"], kept)
		}
		if kept && !reflect.DeepEqual(after, before) {
			t.Errorf("change_log %s changed: %v became %v", seq, before, after)
		}
	}
	if n := forkCount(t, db, fmt.Sprintf(`SELECT COUNT(*) FROM change_log WHERE seq > %d AND event_type <> 'session_updated'`, maxSeqBefore)); n != 0 {
		t.Errorf("the drop wrote %d change events that are not session_updated", n)
	}

	// The vocabulary: the bot words are gone, the fork's words are still there
	// and still accepted, and upstream's guard counts nothing left over.
	var changeLogSQL string
	if err := db.QueryRow(`SELECT sql FROM sqlite_schema WHERE type = 'table' AND name = 'change_log'`).Scan(&changeLogSQL); err != nil {
		t.Fatal(err)
	}
	for _, word := range []string{"'review_run_updated'", "'decision_updated'", "'decision_sync_updated'"} {
		if !strings.Contains(changeLogSQL, word) {
			t.Errorf("change_log lost %s:\n%s", word, changeLogSQL)
		}
	}
	for _, word := range []string{"'bot_created'", "'bot_updated'", "'bot_deleted'"} {
		if strings.Contains(changeLogSQL, word) {
			t.Errorf("change_log still lists %s:\n%s", word, changeLogSQL)
		}
	}
	forkMustExec(t, db, `INSERT INTO change_log (event_type, payload) VALUES ('decision_updated', '{}'), ('decision_sync_updated', '{}')`)
	forkMustExec(t, db, `INSERT INTO decision_calls (call_id, origin, owner_session_id, state, raised_at, last_wall, last_counter, body)
		VALUES ('dec_after', 'h_local', 'web-1', 'open', CURRENT_TIMESTAMP, 3, 1, '{}')`)
	if n := forkCount(t, db, `SELECT COUNT(*) FROM change_log WHERE event_type = 'decision_updated' AND json_extract(payload, '$.callId') = 'dec_after'`); n != 1 {
		t.Errorf("the decision trigger wrote %d events after the drop, want 1", n)
	}
	if _, err := db.Exec(`INSERT INTO change_log (event_type, payload) VALUES ('bot_created', '{}')`); err == nil {
		t.Error("a bot_created event was accepted after the drop")
	}
	if n := forkCount(t, db, `SELECT
		(SELECT COUNT(*) FROM sqlite_schema WHERE type = 'table' AND name = 'sessions' AND instr(sql, '''bot''') > 0) +
		(SELECT COUNT(*) FROM sqlite_schema WHERE type = 'table' AND name = 'change_log' AND instr(sql, '''bot_created''') > 0) +
		(SELECT COUNT(*) FROM sqlite_schema WHERE name IN ('bots', 'bot_repos', 'session_bot_repos'))`); n != 0 {
		t.Errorf("drop_bots_guard would count %d, want 0", n)
	}

	// Indexes and triggers on the fork-changed and decision tables: only the two
	// bot indexes on sessions are gone.
	afterObjects := forkSchemaObjects(t, db)
	for name, text := range beforeObjects {
		after, kept := afterObjects[name]
		if name == "index idx_sessions_bot" || name == "index idx_sessions_bot_repo" {
			if kept {
				t.Errorf("%s survived the drop", name)
			}
			continue
		}
		if !kept || after != text {
			t.Errorf("%s changed or was dropped", name)
		}
	}
	for name := range afterObjects {
		if _, had := beforeObjects[name]; !had {
			t.Errorf("%s appeared in the drop", name)
		}
	}

	var integrity string
	if err := db.QueryRow(`PRAGMA integrity_check`).Scan(&integrity); err != nil || integrity != "ok" {
		t.Fatalf("integrity after drop = %q, %v", integrity, err)
	}
	if n := forkCount(t, db, `SELECT COUNT(*) FROM pragma_foreign_key_check`); n != 0 {
		t.Fatalf("foreign key violations after drop = %d", n)
	}

	// The daemon's stale-notification pass after the drop: both waiting calls
	// keep their unread, open notification, the session-linked one of the
	// archived bot worker included. It resolves only the one whose call is gone.
	// The daemon runs it once every migration is in, as the queries expect.
	upTo(t, db, math.MaxInt64)
	queries := gen.New(db)
	resolved, err := queries.ResolveStaleDecisionNotifications(context.Background(), sql.NullTime{Time: time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC), Valid: true})
	if err != nil {
		t.Fatalf("resolve stale decision notifications: %v", err)
	}
	if _, err := queries.DeleteStaleDismissedDecisionNotifications(context.Background()); err != nil {
		t.Fatalf("delete stale dismissed decision notifications: %v", err)
	}
	if len(resolved) != 1 || resolved[0].ID != "n-dec-read" {
		t.Errorf("reconciliation resolved %d notifications, want only n-dec-read: %+v", len(resolved), resolved)
	}
	if n := forkCount(t, db, `SELECT COUNT(*) FROM notifications WHERE id IN ('n-dec-bot', 'n-dec-web') AND type = 'decision_needed' AND status = 'unread' AND resolved_at IS NULL AND dismissed_at IS NULL`); n != 2 {
		t.Errorf("waiting decision notifications still unread after reconciliation = %d, want 2", n)
	}
	if n := forkCount(t, db, `SELECT COUNT(*) FROM notifications WHERE id = 'n-dec-bot' AND session_id = 'bw-1'`); n != 1 {
		t.Errorf("the bot worker's decision notification lost its session link")
	}
	if n := forkCount(t, db, `SELECT COUNT(*) FROM decision_calls WHERE call_id IN ('dec_bot', 'dec_web') AND state = 'needs_you'`); n != 2 {
		t.Errorf("calls still waiting after the drop = %d, want 2", n)
	}
}

// Going back puts the bot words beside the fork's decision words, and the drop
// then runs again.
func TestForkDropBotsDownAndUpAgain(t *testing.T) {
	db := openMigratedDatabaseCopy(t, forkBeforeDropBots)
	forkSeedBotsAndDecisions(t, db)
	assertForkDropBotsDownAndUpAgain(t, db)
}

func assertForkDropBotsDownAndUpAgain(t *testing.T, db *sql.DB) {
	t.Helper()
	upTo(t, db, forkDropBots)
	if order := forkChangeLogWords(t, db); !slices.Equal(order, []string{"review_run_updated", "decision_updated", "decision_sync_updated"}) {
		t.Fatalf("after the drop the words are %v", order)
	}
	downTo(t, db, forkBeforeDropBots)

	var changeLogSQL string
	if err := db.QueryRow(`SELECT sql FROM sqlite_schema WHERE type = 'table' AND name = 'change_log'`).Scan(&changeLogSQL); err != nil {
		t.Fatal(err)
	}
	if order := forkChangeLogWords(t, db); !slices.Equal(order, []string{"review_run_updated", "bot_created", "bot_updated", "bot_deleted", "decision_updated", "decision_sync_updated"}) {
		t.Errorf("after going back the words are %v", order)
	}
	for _, word := range []string{"'bot_created'", "'bot_updated'", "'bot_deleted'", "'decision_updated'", "'decision_sync_updated'"} {
		if strings.Count(changeLogSQL, word) != 1 {
			t.Errorf("change_log lists %s %d times after going back:\n%s", word, strings.Count(changeLogSQL, word), changeLogSQL)
		}
	}
	forkMustExec(t, db, `INSERT INTO bots (id, name, color, created_at, updated_at) VALUES ('bot-2', 'Again', 'blue', CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)`)
	if n := forkCount(t, db, `SELECT COUNT(*) FROM change_log WHERE event_type = 'decision_updated'`); n != 3 {
		t.Errorf("decision_updated events after going back = %d, want 3", n)
	}

	upTo(t, db, forkDropBots)
	if n := forkCount(t, db, `SELECT COUNT(*) FROM change_log WHERE event_type IN ('decision_updated', 'decision_sync_updated')`); n != 5 {
		t.Errorf("decision events after the second drop = %d, want 5", n)
	}
	if n := forkCount(t, db, `SELECT COUNT(*) FROM change_log WHERE event_type LIKE 'bot_%'`); n != 0 {
		t.Errorf("bot events after the second drop = %d, want 0", n)
	}
}
