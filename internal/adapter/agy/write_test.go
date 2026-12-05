package agy

import (
	"bytes"
	"database/sql"
	"encoding/json"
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
	if back.SourceID != res.ID || back.Title != "Native write test" || !adapter.SameDir(back.Cwd, `D:\Workspace\AGY\会话迁移项目`) || len(back.Events) != 5 {
		t.Fatalf("desktop read back mismatch: id=%s title=%q cwd=%q events=%d", back.SourceID, back.Title, back.Cwd, len(back.Events))
	}

	// Verify summary row reused workspace project_id, wrote Desktop-style URI, and app_data_dir='antigravity'.
	db, _ = sql.Open("sqlite", sdbPath)
	var projID, appDir, status, wsURIs string
	var stepCount, lastUserIdx int
	var rawSum []byte
	err = db.QueryRow(`SELECT project_id, app_data_dir, status, workspace_uris, step_count, last_user_input_step_index, raw_summary FROM conversation_summaries WHERE conversation_id = ?`, res.ID).
		Scan(&projID, &appDir, &status, &wsURIs, &stepCount, &lastUserIdx, &rawSum)
	db.Close()
	wantWS := `["` + DesktopFileURI(`D:\Workspace\AGY\会话迁移项目`) + `"]`
	if err != nil || projID != "proj-uuid-for-ws" || appDir != "antigravity" || status != "CASCADE_RUN_STATUS_IDLE" || wsURIs != wantWS || stepCount != 4 || lastUserIdx != 0 || len(rawSum) == 0 {
		t.Fatalf("summary row = proj:%q app:%q status:%q ws:%q steps:%d lastUser:%d raw:%d err=%v", projID, appDir, status, wsURIs, stepCount, lastUserIdx, len(rawSum), err)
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

func TestDesktopProjectMatchingAutoCreateAndRollback(t *testing.T) {
	t.Setenv("ASB_HOME", t.TempDir())
	geminiRoot := t.TempDir()
	deskHome := filepath.Join(geminiRoot, "antigravity")
	projDir := filepath.Join(geminiRoot, "config", "projects")
	if err := os.MkdirAll(deskHome, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(projDir, 0o700); err != nil {
		t.Fatal(err)
	}
	sdbPath := createFullSummariesDB(t, deskHome)

	// Seed an existing AGY project AND a legacy corrupted summary row binding
	// E:\Study\科研 to AGY's project_id — migration must NOT reuse AGY's ID!
	const agyProjID = "43da3365-19e7-4748-ada9-fb0512e7dda9"
	agyProjJSON := `{"id":"` + agyProjID + `","name":"AGY","projectResources":{"resources":[{"folderUri":"file:///d%3A/Workspace/AGY"}]},"permissionGrants":{"v2Migrated":true},"settings":{},"isWorkspaceOnly":false}`
	if err := os.WriteFile(filepath.Join(projDir, agyProjID+".json"), []byte(agyProjJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	const gitProjID = "74ec4ae9-0684-47e0-8221-bb2aa879907a"
	gitProjJSON := `{"id":"` + gitProjID + `","name":"GitRepo","projectResources":{"resources":[{"gitFolder":{"folderUri":"file:///e%3A/Study/GitRepo","defaultBranch":"main"}}]},"permissionGrants":{"v2Migrated":true},"settings":{},"isWorkspaceOnly":false}`
	if err := os.WriteFile(filepath.Join(projDir, gitProjID+".json"), []byte(gitProjJSON), 0o600); err != nil {
		t.Fatal(err)
	}

	staleConvID := "bbbb0000-0000-4000-8000-000000000001"
	createConvDB(t, filepath.Join(deskHome, "conversations", staleConvID+".db"), 1, 4, 1, staleConvID, nil, nil, false)
	db, err := sql.Open("sqlite", sdbPath)
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`INSERT INTO conversation_summaries
		(conversation_id, title, preview, step_count, last_modified_time, workspace_uris, status, source, project_id, last_user_input_time, last_user_input_step_index, app_data_dir)
		VALUES (?, 'stale', 'stale', 2, '2026-12-01 00:00:00+00:00', '["file:///E:/Study/%E7%A7%91%E7%A0%94"]', 'CASCADE_RUN_STATUS_IDLE', '', ?, '2026-12-01 00:00:00+00:00', 0, 'antigravity')`,
		staleConvID, agyProjID)
	db.Close()
	if err != nil {
		t.Fatal(err)
	}

	desk := NewDesktop(deskHome)
	desk.runningFn = func() (bool, error) { return false, nil }
	desk.versionFn = func() string { return "" }

	now := time.Date(2026, 12, 4, 8, 0, 0, 0, time.UTC)
	s := samplePortableSession("pi")
	s.Cwd = `E:\Study\科研`

	// 1. DryRun must not create a project JSON file.
	if _, err := desk.Write(s, adapter.WriteOptions{DryRun: true, Experimental: true, Now: now}); err != nil {
		t.Fatalf("dry run: %v", err)
	}
	if ents, _ := os.ReadDir(projDir); len(ents) != 2 {
		t.Fatalf("dry run created project file: %v", ents)
	}

	// 2. First real write for E:\Study\科研 creates a dedicated project JSON (never reuses AGY).
	res1, err := desk.Write(s, adapter.WriteOptions{Experimental: true, Now: now})
	if err != nil {
		t.Fatalf("write 1: %v", err)
	}
	db, _ = sql.Open("sqlite", sdbPath)
	var proj1, ws1 string
	if err := db.QueryRow(`SELECT project_id, workspace_uris FROM conversation_summaries WHERE conversation_id = ?`, res1.ID).Scan(&proj1, &ws1); err != nil {
		db.Close()
		t.Fatal(err)
	}
	db.Close()
	if proj1 == "" || proj1 == agyProjID || proj1 == gitProjID {
		t.Fatalf("write 1 got wrong project_id = %q (must not steal AGY %q)", proj1, agyProjID)
	}
	if ws1 != `["file:///e%3A/Study/%E7%A7%91%E7%A0%94"]` {
		t.Fatalf("write 1 workspace_uris = %q", ws1)
	}
	projRaw, err := os.ReadFile(filepath.Join(projDir, proj1+".json"))
	if err != nil {
		t.Fatalf("new project json missing: %v", err)
	}
	var projDoc desktopProjectFile
	if err := json.Unmarshal(projRaw, &projDoc); err != nil {
		t.Fatal(err)
	}
	if projDoc.ID != proj1 || projDoc.Name != "科研" || len(projDoc.ProjectResources.Resources) != 1 ||
		projDoc.ProjectResources.Resources[0].FolderURI != "file:///e%3A/Study/%E7%A7%91%E7%A0%94" ||
		!strings.Contains(string(projRaw), `"settings": {}`) {
		t.Fatalf("new project json = %+v raw=%s", projDoc, string(projRaw))
	}

	// 2b. Extended-length Windows path \\?\E:\Study\科研 must still match proj1.
	sExt := samplePortableSession("pi")
	sExt.Cwd = `\\?\E:\Study\科研`
	sExt.Add(ir.Event{Kind: ir.KindThinking, Text: "thought 1", Time: now.Add(5 * time.Second)})
	sExt.Add(ir.Event{Kind: ir.KindThinking, Text: "thought 2", Time: now.Add(6 * time.Second)})
	sExt.Add(ir.Event{Kind: ir.KindThinking, Text: "   ", Time: now.Add(7 * time.Second)})
	resExt, err := desk.Write(sExt, adapter.WriteOptions{Experimental: true, Now: now.Add(30 * time.Second)})
	if err != nil {
		t.Fatalf("write extended path + consecutive thinking: %v", err)
	}
	db, _ = sql.Open("sqlite", sdbPath)
	var projExt string
	_ = db.QueryRow(`SELECT project_id FROM conversation_summaries WHERE conversation_id = ?`, resExt.ID).Scan(&projExt)
	db.Close()
	if projExt != proj1 {
		t.Fatalf("extended path project_id = %q, want reuse of %q", projExt, proj1)
	}

	// 2c. Remote vscode-remote:// project must not be stolen for a local workspace.
	const sshProjID = "88880000-0000-4000-8000-000000000008"
	sshProjJSON := `{"id":"` + sshProjID + `","name":"RemoteBox","projectResources":{"resources":[{"folderUri":"vscode-remote://ssh-remote+box/home/u/repo"}]},"permissionGrants":{"v2Migrated":true},"settings":{},"isWorkspaceOnly":false}`
	if err := os.WriteFile(filepath.Join(projDir, sshProjID+".json"), []byte(sshProjJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	cat, err := desk.scanDesktopProjects(`E:\Study\LocalOnly`)
	if err != nil {
		t.Fatal(err)
	}
	if !cat.ownedByOther[sshProjID] {
		t.Fatalf("remote project %q must be marked ownedByOther", sshProjID)
	}

	// 3. Second write for the same E:\Study\科研 reuses proj1 without creating another JSON file.
	res2, err := desk.Write(s, adapter.WriteOptions{Experimental: true, Now: now.Add(time.Minute)})
	if err != nil {
		t.Fatalf("write 2: %v", err)
	}
	db, _ = sql.Open("sqlite", sdbPath)
	var proj2 string
	_ = db.QueryRow(`SELECT project_id FROM conversation_summaries WHERE conversation_id = ?`, res2.ID).Scan(&proj2)
	db.Close()
	if proj2 != proj1 {
		t.Fatalf("write 2 project_id = %q, want reuse of %q", proj2, proj1)
	}
	if ents, _ := os.ReadDir(projDir); len(ents) != 4 {
		t.Fatalf("expected 4 project files total, got %d", len(ents))
	}

	// 4. Write matching an existing gitFolder project reuses gitProjID.
	sGit := samplePortableSession("claude")
	sGit.Cwd = `E:\Study\GitRepo`
	resGit, err := desk.Write(sGit, adapter.WriteOptions{Experimental: true, Now: now.Add(2 * time.Minute)})
	if err != nil {
		t.Fatalf("write git: %v", err)
	}
	db, _ = sql.Open("sqlite", sdbPath)
	var projGit string
	_ = db.QueryRow(`SELECT project_id FROM conversation_summaries WHERE conversation_id = ?`, resGit.ID).Scan(&projGit)
	db.Close()
	if projGit != gitProjID {
		t.Fatalf("git repo project_id = %q, want %q", projGit, gitProjID)
	}

	// 5. Rollback cleans up newly created project JSON when summary insert fails.
	db, _ = sql.Open("sqlite", sdbPath)
	if _, err := db.Exec(`CREATE TRIGGER fail_insert_proj BEFORE INSERT ON conversation_summaries BEGIN SELECT RAISE(ABORT, 'fail'); END;`); err != nil {
		db.Close()
		t.Fatal(err)
	}
	db.Close()
	sFail := samplePortableSession("pi")
	sFail.Cwd = `E:\Study\BrandNewRollback`
	if _, err := desk.Write(sFail, adapter.WriteOptions{Experimental: true, Now: now.Add(3 * time.Minute)}); err == nil {
		t.Fatal("expected insert failure")
	}
	if ents, _ := os.ReadDir(projDir); len(ents) != 4 {
		t.Fatalf("rollback left orphaned project json: %v", ents)
	}
}

func TestProjectDisplayNameCrossPlatform(t *testing.T) {
	cases := map[string]string{
		`E:\Study\科研`:               "科研",
		`E:\Study\科研\`:              "科研",
		`\\?\E:\Study\科研`:           "科研",
		`\\?\UNC\server\share\repo`: "repo",
		`C:\`:                       "C:",
		`/home/u/proj/`:             "proj",
		`/`:                         "/",
		``:                          "Workspace",
	}
	for in, want := range cases {
		if got := projectDisplayName(in); got != want {
			t.Errorf("projectDisplayName(%q) = %q, want %q", in, got, want)
		}
	}
}
