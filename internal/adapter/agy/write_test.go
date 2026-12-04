package agy

import (
	"bytes"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/KozekiUii/agent-session-bridge/internal/adapter"
	"github.com/KozekiUii/agent-session-bridge/internal/errs"
	"github.com/KozekiUii/agent-session-bridge/internal/ir"
	"github.com/KozekiUii/agent-session-bridge/internal/pbwire"
	_ "modernc.org/sqlite"
)

func createFullSummariesDB(t *testing.T, home string) string {
	t.Helper()
	p := filepath.Join(home, "conversation_summaries.db")
	db, err := sql.Open("sqlite", p)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	_, err = db.Exec(`CREATE TABLE conversation_summaries (
		conversation_id TEXT PRIMARY KEY,
		title TEXT NOT NULL DEFAULT "",
		preview TEXT NOT NULL DEFAULT "",
		step_count INTEGER NOT NULL DEFAULT 0,
		last_modified_time DATETIME NOT NULL,
		workspace_uris TEXT NOT NULL,
		status TEXT NOT NULL DEFAULT "",
		source TEXT NOT NULL DEFAULT "",
		project_id TEXT NOT NULL DEFAULT "",
		agent_name TEXT NOT NULL DEFAULT "",
		parent_conversation_id TEXT NOT NULL DEFAULT "",
		nesting_depth INTEGER NOT NULL DEFAULT 0,
		battle_id TEXT NOT NULL DEFAULT "",
		winning_conversation_id TEXT NOT NULL DEFAULT "",
		not_fully_idle NUMERIC NOT NULL DEFAULT false,
		killed NUMERIC NOT NULL DEFAULT false,
		last_user_input_time DATETIME NOT NULL,
		last_user_input_step_index INTEGER NOT NULL DEFAULT -1,
		app_data_dir TEXT NOT NULL DEFAULT "",
		raw_summary BLOB,
		group_id TEXT NOT NULL DEFAULT ""
	);`)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func samplePortableSession(tool string) *ir.Session {
	t0 := time.Date(2026, 12, 4, 5, 0, 0, 0, time.UTC)
	s := ir.NewSession(tool, "src-1")
	s.Cwd = `D:\Workspace\AGY\会话迁移项目`
	s.Title = "Native write test"
	s.Add(ir.Event{Kind: ir.KindMessage, Role: ir.RoleUser, Text: "Fix the failing test", Time: t0})
	s.Add(ir.Event{Kind: ir.KindMessage, Role: ir.RoleAssistant, Text: "Checking now.", Time: t0.Add(time.Second)})
	s.Add(ir.Event{Kind: ir.KindToolCall, ToolCallID: "call_1", ToolName: "run_command", ArgsJSON: `{"cmd":"go test"}`, Time: t0.Add(2 * time.Second)})
	s.Add(ir.Event{Kind: ir.KindToolResult, ToolCallID: "call_1", ToolName: "run_command", Text: "PASS", IsError: false, Time: t0.Add(3 * time.Second)})
	s.Add(ir.Event{Kind: ir.KindMessage, Role: ir.RoleAssistant, Text: "All green.", Time: t0.Add(4 * time.Second)})
	s.Finish()
	return s
}

func TestPreflightGates(t *testing.T) {
	t.Setenv("ASB_HOME", t.TempDir())

	// 1. Missing home -> ErrNotFound.
	missing := NewCLI(filepath.Join(t.TempDir(), "does-not-exist"))
	missing.runningFn = func() (bool, error) { return false, nil }
	if err := missing.Preflight(adapter.WriteOptions{Experimental: true}); !errors.Is(err, errs.ErrNotFound) {
		t.Fatalf("missing home err = %v, want ErrNotFound", err)
	}

	// 2. Running process check must fire BEFORE snapshotting conversation_summaries.db.
	home := t.TempDir()
	a := NewCLI(home)
	a.runningFn = func() (bool, error) { return true, nil }
	a.versionFn = func() string { return "1.5.23" }
	if err := a.Preflight(adapter.WriteOptions{Experimental: true}); !errors.Is(err, errs.ErrTargetRunning) {
		t.Fatalf("running process without summaries db err = %v, want ErrTargetRunning", err)
	}

	// 3. Missing conversation_summaries.db (when not running) -> ErrUnsupported.
	a.runningFn = func() (bool, error) { return false, nil }
	if err := a.Preflight(adapter.WriteOptions{Experimental: true}); !errors.Is(err, errs.ErrUnsupported) {
		t.Fatalf("missing summaries db err = %v, want ErrUnsupported", err)
	}

	// 4. Schema mismatch (old minimal 6-col table) -> ErrUnsupported.
	createSummariesDB(t, home, nil)
	if err := a.Preflight(adapter.WriteOptions{Experimental: true}); !errors.Is(err, errs.ErrUnsupported) {
		t.Fatalf("incomplete summaries schema err = %v, want ErrUnsupported", err)
	}

	// Replace with full summaries schema.
	if err := os.Remove(filepath.Join(home, "conversation_summaries.db")); err != nil {
		t.Fatal(err)
	}
	sdb := createFullSummariesDB(t, home)

	// 5. Verified agy-cli 1.5.23 passes without --experimental.
	if err := a.Preflight(adapter.WriteOptions{}); err != nil {
		t.Fatalf("verified 1.5.23 preflight failed: %v", err)
	}

	// 6. Unverified version without --experimental -> ErrUnsupported (exit code 4).
	a.versionFn = func() string { return "9.9.9-unverified" }
	if err := a.Preflight(adapter.WriteOptions{}); !errors.Is(err, errs.ErrUnsupported) {
		t.Fatalf("unverified version without experimental err = %v, want ErrUnsupported", err)
	}

	// 7. With --experimental -> nil!
	if err := a.Preflight(adapter.WriteOptions{Experimental: true}); err != nil {
		t.Fatalf("preflight with --experimental failed: %v", err)
	}

	// 8. Unknown NOT NULL column without DEFAULT -> ErrUnsupported during Preflight.
	db, err := sql.Open("sqlite", sdb)
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`DROP TABLE conversation_summaries; CREATE TABLE conversation_summaries (
		conversation_id TEXT PRIMARY KEY,
		title TEXT NOT NULL DEFAULT "",
		preview TEXT NOT NULL DEFAULT "",
		step_count INTEGER NOT NULL DEFAULT 0,
		last_modified_time DATETIME NOT NULL,
		workspace_uris TEXT NOT NULL,
		status TEXT NOT NULL DEFAULT "",
		source TEXT NOT NULL DEFAULT "",
		project_id TEXT NOT NULL DEFAULT "",
		last_user_input_time DATETIME NOT NULL,
		last_user_input_step_index INTEGER NOT NULL DEFAULT -1,
		app_data_dir TEXT NOT NULL DEFAULT "",
		raw_summary BLOB,
		brand_new_required_col TEXT NOT NULL
	);`)
	db.Close()
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Preflight(adapter.WriteOptions{Experimental: true}); !errors.Is(err, errs.ErrUnsupported) {
		t.Fatalf("extra NOT NULL without DEFAULT err = %v, want ErrUnsupported", err)
	}
}

func TestWriteNativeRoundTripDesktopAndCLI(t *testing.T) {
	t.Setenv("ASB_HOME", t.TempDir())
	now := time.Date(2026, 12, 4, 6, 0, 0, 0, time.UTC)

	// --- Desktop: preserves unknown outer proto field f2 and reuses workspace project_id ---
	deskHome := t.TempDir()
	sdbPath := createFullSummariesDB(t, deskHome)
	existingConvID := "aaaa0000-0000-4000-8000-000000000001"
	createConvDB(t, filepath.Join(deskHome, "conversations", existingConvID+".db"), 1, 4, 1, existingConvID, nil, nil, false)
	db, err := sql.Open("sqlite", sdbPath)
	if err != nil {
		t.Fatal(err)
	}
	wsJSON := `["` + PathToFileURI(`D:\Workspace\AGY\会话迁移项目`) + `"]`
	_, err = db.Exec(`INSERT INTO conversation_summaries
		(conversation_id, title, preview, step_count, last_modified_time, workspace_uris, status, source, project_id, last_user_input_time, last_user_input_step_index, app_data_dir)
		VALUES (?, 'old', 'old', 2, '2026-12-01 00:00:00+00:00', ?, 'CASCADE_RUN_STATUS_IDLE', '', 'proj-uuid-for-ws', '2026-12-01 00:00:00+00:00', 0, 'antigravity')`,
		existingConvID, wsJSON)
	db.Close()
	if err != nil {
		t.Fatal(err)
	}

	var initProto []byte
	ent1 := pbwire.AppendBytes(pbwire.AppendString(nil, 1, existingConvID), 2, pbwire.AppendString(nil, 1, "old"))
	initProto = pbwire.AppendMessage(initProto, 1, ent1)
	initProto = pbwire.AppendBytes(initProto, 2, []byte("desktop-unknown-f2"))
	deskProto := filepath.Join(deskHome, DesktopVariant.SummaryProto)
	if err := os.WriteFile(deskProto, initProto, 0o600); err != nil {
		t.Fatal(err)
	}

	desk := NewDesktop(deskHome)
	desk.runningFn = func() (bool, error) { return false, nil }
	desk.versionFn = func() string { return "" }

	// DryRun must not write any files.
	dryRes, err := desk.Write(samplePortableSession(NameDesktop), adapter.WriteOptions{DryRun: true, Experimental: true, Now: now})
	if err != nil {
		t.Fatalf("desktop DryRun: %v", err)
	}
	if _, err := os.Stat(dryRes.Path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("DryRun created %s", dryRes.Path)
	}

	// Real write.
	res, err := desk.Write(samplePortableSession(NameDesktop), adapter.WriteOptions{Experimental: true, Now: now})
	if err != nil {
		t.Fatalf("desktop Write: %v", err)
	}
	if strings.Contains(res.ResumeHint, "Native write test") || strings.Contains(res.ResumeHint, "Fix the failing test") {
		t.Fatalf("desktop ResumeHint must not quote user text: %q", res.ResumeHint)
	}
	back, err := desk.Read(res.Path)
	if err != nil {
		t.Fatalf("desktop Read back: %v", err)
	}
	if back.SourceID != res.ID || back.Title != "Native write test" || back.Cwd != `D:\Workspace\AGY\会话迁移项目` || len(back.Events) != 5 {
		t.Fatalf("desktop read back mismatch: id=%s title=%q cwd=%q events=%d", back.SourceID, back.Title, back.Cwd, len(back.Events))
	}

	// Verify summary row reused workspace project_id and app_data_dir='antigravity'.
	db, _ = sql.Open("sqlite", sdbPath)
	var projID, appDir, status string
	var stepCount, lastUserIdx int
	var rawSum []byte
	err = db.QueryRow(`SELECT project_id, app_data_dir, status, step_count, last_user_input_step_index, raw_summary FROM conversation_summaries WHERE conversation_id = ?`, res.ID).
		Scan(&projID, &appDir, &status, &stepCount, &lastUserIdx, &rawSum)
	db.Close()
	if err != nil || projID != "proj-uuid-for-ws" || appDir != "antigravity" || status != "CASCADE_RUN_STATUS_IDLE" || stepCount != 4 || lastUserIdx != 0 || len(rawSum) == 0 {
		t.Fatalf("summary row = proj:%q app:%q status:%q steps:%d lastUser:%d raw:%d err=%v", projID, appDir, status, stepCount, lastUserIdx, len(rawSum), err)
	}

	// Verify proto cache preserved initProto verbatim and added the new entry.
	gotProto, err := os.ReadFile(deskProto)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.HasPrefix(gotProto, initProto) || len(gotProto) <= len(initProto) {
		t.Fatalf("desktop proto cache did not preserve prefix or append entry")
	}

	// --- CLI: default-cli-project + resume hint ---
	cliHome := t.TempDir()
	createFullSummariesDB(t, cliHome)
	cli := NewCLI(cliHome)
	cli.runningFn = func() (bool, error) { return false, nil }
	cli.versionFn = func() string { return "1.5.23" }

	cliRes, err := cli.Write(samplePortableSession(NameCLI), adapter.WriteOptions{Experimental: true, Now: now})
	if err != nil {
		t.Fatalf("cli Write: %v", err)
	}
	if !strings.Contains(cliRes.ResumeHint, "agy --conversation "+cliRes.ID) {
		t.Fatalf("cli resume hint = %q", cliRes.ResumeHint)
	}
	list, err := cli.List(adapter.ListFilter{Cwd: `D:\Workspace\AGY\会话迁移项目`})
	if err != nil || len(list) != 1 || list[0].ID != cliRes.ID {
		t.Fatalf("cli List = %+v, err=%v", list, err)
	}
}

func TestWriteRollsBackOnSummaryFailure(t *testing.T) {
	t.Setenv("ASB_HOME", t.TempDir())
	home := t.TempDir()
	sdb := createFullSummariesDB(t, home)
	// Inject a SQLite trigger that aborts any INSERT into conversation_summaries.
	db, err := sql.Open("sqlite", sdb)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TRIGGER fail_insert BEFORE INSERT ON conversation_summaries BEGIN SELECT RAISE(ABORT, 'injected failure'); END;`); err != nil {
		t.Fatal(err)
	}
	db.Close()

	cli := NewCLI(home)
	cli.runningFn = func() (bool, error) { return false, nil }
	cli.versionFn = func() string { return "1.5.23" }

	if _, err := cli.Write(samplePortableSession(NameCLI), adapter.WriteOptions{Experimental: true}); err == nil {
		t.Fatal("expected summary insert failure")
	}
	ents, _ := os.ReadDir(filepath.Join(home, "conversations"))
	if len(ents) != 0 {
		t.Fatalf("rollback failed: leftover conversation DBs: %v", ents)
	}
}

func TestWriteRollsBackOnCorruptProtoCache(t *testing.T) {
	t.Setenv("ASB_HOME", t.TempDir())
	home := t.TempDir()
	sdb := createFullSummariesDB(t, home)
	// Corrupt proto cache file.
	if err := os.WriteFile(filepath.Join(home, CLIVariant.SummaryProto), []byte{0x00, 0x01}, 0o600); err != nil {
		t.Fatal(err)
	}

	cli := NewCLI(home)
	cli.runningFn = func() (bool, error) { return false, nil }
	cli.versionFn = func() string { return "1.5.23" }

	if _, err := cli.Write(samplePortableSession(NameCLI), adapter.WriteOptions{Experimental: true}); !errors.Is(err, errs.ErrUnsupported) {
		t.Fatalf("corrupt proto err = %v, want ErrUnsupported", err)
	}
	if ents, _ := os.ReadDir(filepath.Join(home, "conversations")); len(ents) != 0 {
		t.Fatalf("rollback left conversation DB: %v", ents)
	}
	db, _ := sql.Open("sqlite", sdb)
	var cnt int
	db.QueryRow(`SELECT COUNT(*) FROM conversation_summaries`).Scan(&cnt)
	db.Close()
	if cnt != 0 {
		t.Fatalf("rollback left %d summary rows", cnt)
	}
}

func TestWriteSkipsProtoUpdateWhenConcurrentlyModified(t *testing.T) {
	t.Setenv("ASB_HOME", t.TempDir())
	home := t.TempDir()
	createFullSummariesDB(t, home)
	protoPath := filepath.Join(home, CLIVariant.SummaryProto)
	orig := pbwire.AppendMessage(nil, 1, pbwire.AppendBytes(pbwire.AppendString(nil, 1, "old-1"), 2, pbwire.AppendString(nil, 1, "old")))
	if err := os.WriteFile(protoPath, orig, 0o600); err != nil {
		t.Fatal(err)
	}
	concurrent := append(append([]byte(nil), orig...), pbwire.AppendMessage(nil, 1, pbwire.AppendBytes(pbwire.AppendString(nil, 1, "external-2"), 2, pbwire.AppendString(nil, 1, "ext")))...)

	cli := NewCLI(home)
	cli.runningFn = func() (bool, error) { return false, nil }
	cli.versionFn = func() string { return "1.5.23" }
	cli.beforeProtoSwapFn = func(p string) {
		_ = os.WriteFile(p, concurrent, 0o600)
	}

	res, err := cli.Write(samplePortableSession(NameCLI), adapter.WriteOptions{Experimental: true})
	if err != nil {
		t.Fatalf("Write should succeed when skipping concurrently modified proto cache: %v", err)
	}
	got, _ := os.ReadFile(protoPath)
	if !bytes.Equal(got, concurrent) {
		t.Fatal("concurrent proto cache modification was overwritten")
	}
	if !strings.Contains(strings.ToLower(res.ResumeHint), "restart") {
		t.Fatalf("expected restart note in ResumeHint, got %q", res.ResumeHint)
	}
	if _, err := cli.Read(res.Path); err != nil {
		t.Fatalf("written conversation DB must remain readable: %v", err)
	}
	// Ensure no staged .asb-*.tmp file leaked in home when cache update was skipped.
	ents, _ := os.ReadDir(home)
	for _, e := range ents {
		if strings.HasPrefix(e.Name(), ".asb-") {
			t.Fatalf("leaked temp file in home: %s", e.Name())
		}
	}
}
