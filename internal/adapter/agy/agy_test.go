package agy

import (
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

type testSummary struct {
	ID            string
	Title         string
	StepCount     int
	WorkspaceURIs string
	LastUserIdx   int
}

func createConvDB(t *testing.T, path string, userVersion, trajType, source int, cid string, mainBlob []byte, rows []StepRow, keepWALOpen bool) *sql.DB {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	ddl := []string{
		`PRAGMA journal_mode=WAL;`,
		`PRAGMA wal_autocheckpoint=0;`,
		`CREATE TABLE trajectory_meta (trajectory_id TEXT PRIMARY KEY, cascade_id TEXT, trajectory_type INTEGER, source INTEGER);`,
		`CREATE TABLE steps (idx INTEGER PRIMARY KEY, step_type INTEGER NOT NULL DEFAULT 0, status INTEGER NOT NULL DEFAULT 0, metadata BLOB, step_payload BLOB, step_format INTEGER NOT NULL DEFAULT 0);`,
		`CREATE TABLE trajectory_metadata_blob (id TEXT PRIMARY KEY, data BLOB);`,
	}
	for _, q := range ddl {
		if _, err := db.Exec(q); err != nil {
			db.Close()
			t.Fatalf("ddl %q: %v", q, err)
		}
	}
	if _, err := db.Exec(`PRAGMA user_version = ` + itoa(userVersion)); err != nil {
		db.Close()
		t.Fatal(err)
	}
	if trajType >= 0 {
		if _, err := db.Exec(`INSERT INTO trajectory_meta VALUES (?, ?, ?, ?)`, "traj-"+cid, cid, trajType, source); err != nil {
			db.Close()
			t.Fatal(err)
		}
	}
	if len(mainBlob) > 0 {
		if _, err := db.Exec(`INSERT INTO trajectory_metadata_blob VALUES ('main', ?)`, mainBlob); err != nil {
			db.Close()
			t.Fatal(err)
		}
	}
	if keepWALOpen {
		// Checkpoint schema first so step inserts remain solely in -wal.
		if _, err := db.Exec(`PRAGMA wal_checkpoint(TRUNCATE);`); err != nil {
			db.Close()
			t.Fatal(err)
		}
	}
	for _, r := range rows {
		if _, err := db.Exec(`INSERT INTO steps (idx, step_type, status, metadata, step_payload, step_format) VALUES (?, ?, ?, ?, ?, ?)`,
			r.Idx, r.StepType, r.Status, r.Metadata, r.Payload, r.StepFormat); err != nil {
			db.Close()
			t.Fatal(err)
		}
	}
	if keepWALOpen {
		return db
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	return nil
}

func createSummariesDB(t *testing.T, home string, entries []testSummary) {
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
		step_count INTEGER NOT NULL DEFAULT 0,
		last_modified_time DATETIME NOT NULL,
		workspace_uris TEXT NOT NULL,
		last_user_input_step_index INTEGER NOT NULL DEFAULT -1
	);`)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		_, err := db.Exec(`INSERT INTO conversation_summaries VALUES (?, ?, ?, ?, ?, ?)`,
			e.ID, e.Title, e.StepCount, "2026-12-04T03:30:00Z", e.WorkspaceURIs, e.LastUserIdx)
		if err != nil {
			t.Fatal(err)
		}
	}
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var digits [12]byte
	i := len(digits)
	neg := n < 0
	if neg {
		n = -n
	}
	for n > 0 {
		i--
		digits[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		digits[i] = '-'
	}
	return string(digits[i:])
}

func sampleRows(t0 time.Time) ([]byte, []StepRow) {
	var mainBlob []byte
	mainBlob = pbwire.AppendTimestamp(mainBlob, 2, t0)
	mainBlob = pbwire.AppendString(mainBlob, 7, `file:///D:/work/calc`)

	s14 := pbwire.AppendString(nil, 2, "Fix the failing test in calc.go")
	tc := buildToolCall("tc_1", "run_command", `{"cmd":"go test ./..."}`)
	var s15 []byte
	s15 = pbwire.AppendString(s15, 1, "Let me run the tests.")
	s15 = pbwire.AppendString(s15, 3, "PRIVATE_THOUGHT_NEVER_EMIT")
	s15 = pbwire.AppendMessage(s15, 7, tc)

	s132 := pbwire.AppendMessage(nil, 2, pbwire.AppendString(nil, 1, "PASS ok"))
	s101 := pbwire.AppendString(nil, 1, "checkpoint")

	rows := []StepRow{
		{Idx: 0, StepType: 14, Status: 3, Payload: buildStepPayload(14, 3, t0, nil, 19, s14)},
		{Idx: 1, StepType: 15, Status: 3, Payload: buildStepPayload(15, 3, t0.Add(time.Second), nil, 20, s15)},
		{Idx: 2, StepType: 132, Status: 3, Payload: buildStepPayload(132, 3, t0.Add(2*time.Second), tc, 140, s132)},
		{Idx: 3, StepType: 101, Status: 3, Payload: buildStepPayload(101, 3, t0.Add(3*time.Second), nil, 100, s101)},
	}
	return mainBlob, rows
}

func TestDesktopAndCLIListReadAndPreflight(t *testing.T) {
	t.Setenv("ASB_HOME", t.TempDir())
	t0 := time.Date(2026, 12, 4, 3, 0, 0, 0, time.UTC)
	mainBlob, rows := sampleRows(t0)

	// Desktop home: 1 live WAL conversation + 1 empty conversation + 1 cross-root summary distractor.
	deskHome := t.TempDir()
	liveID := "aaaa1111-1111-4111-8111-111111111111"
	emptyID := "bbbb2222-2222-4222-8222-222222222222"
	livePath := filepath.Join(deskHome, "conversations", liveID+".db")
	emptyPath := filepath.Join(deskHome, "conversations", emptyID+".db")

	liveConn := createConvDB(t, livePath, 1, 4, 1, liveID, mainBlob, rows, true)
	defer liveConn.Close()
	createConvDB(t, emptyPath, 0, 4, 1, emptyID, mainBlob, []StepRow{
		{Idx: 0, StepType: 101, Status: 3, Payload: buildStepPayload(101, 3, t0, nil, 100, pbwire.AppendString(nil, 1, "init"))},
	}, false)
	createSummariesDB(t, deskHome, []testSummary{
		{ID: liveID, Title: "Calc fix title", StepCount: 4, WorkspaceURIs: `["file:///D:/work/calc"]`, LastUserIdx: 0},
		{ID: "cccc3333-cli-only-cross-ref", Title: "Should NOT appear in desktop", StepCount: 2, WorkspaceURIs: `["file:///D:/work/calc"]`, LastUserIdx: 0},
	})

	desk := NewDesktop(deskHome)
	desk.runningFn = func() (bool, error) { return false, nil }
	if desk.Name() != NameDesktop {
		t.Fatalf("name = %q", desk.Name())
	}
	if inst := desk.Detect(); !inst.HomeExists || inst.Sessions != 2 {
		t.Fatalf("detect = %+v", inst)
	}

	// Default List hides empty sessions and never enumerates cross-root summary IDs.
	list, err := desk.List(adapter.ListFilter{})
	if err != nil || len(list) != 1 {
		t.Fatalf("list = %+v, err = %v", list, err)
	}
	if list[0].ID != liveID || list[0].Title != "Calc fix title" || list[0].Cwd != `D:\work\calc` || list[0].Empty {
		t.Fatalf("list[0] = %+v", list[0])
	}

	// IncludeEmpty reveals the empty session too, still excluding cross-root summary ID.
	allList, err := desk.List(adapter.ListFilter{IncludeEmpty: true})
	if err != nil || len(allList) != 2 {
		t.Fatalf("allList = %+v, err = %v", allList, err)
	}

	// Read captures WAL rows, enriches title, never leaks thinking.
	sess, err := desk.Read(livePath)
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	if sess.SourceTool != NameDesktop || sess.SourceID != liveID || sess.Title != "Calc fix title" || sess.Cwd != `D:\work\calc` {
		t.Fatalf("meta = %+v", sess)
	}
	if len(sess.Events) != 4 || sess.Events[0].Role != ir.RoleUser || sess.Events[2].Kind != ir.KindToolCall || sess.Events[3].Kind != ir.KindToolResult {
		t.Fatalf("events = %+v", sess.Events)
	}
	for _, e := range sess.Events {
		if strings.Contains(e.Text, "PRIVATE_THOUGHT_NEVER_EMIT") {
			t.Fatalf("thinking leaked: %+v", e)
		}
	}
	if sess.Losses["thinking"] != 1 || sess.Losses["opaque:agy-step-101"] != 1 {
		t.Fatalf("losses = %s", sess.Losses)
	}

	// Preflight and Write return ErrUnsupported in M2.
	if err := desk.Preflight(adapter.WriteOptions{}); !errors.Is(err, errs.ErrUnsupported) {
		t.Fatalf("Preflight err = %v, want ErrUnsupported", err)
	}
	if _, err := desk.Write(sess, adapter.WriteOptions{}); !errors.Is(err, errs.ErrUnsupported) {
		t.Fatalf("Write err = %v, want ErrUnsupported", err)
	}

	// CLI home without conversation_summaries.db falls back to reading .db metadata directly.
	cliHome := t.TempDir()
	cliID := "dddd4444-4444-4444-8444-444444444444"
	cliPath := filepath.Join(cliHome, "conversations", cliID+".db")
	createConvDB(t, cliPath, 1, 4, 17, cliID, mainBlob, rows, false)

	cli := NewCLI(cliHome)
	cliList, err := cli.List(adapter.ListFilter{Cwd: `D:\work\calc`})
	if err != nil || len(cliList) != 1 {
		t.Fatalf("cliList = %+v, err = %v", cliList, err)
	}
	if cliList[0].ID != cliID || cliList[0].Title != "Fix the failing test in calc.go" || cliList[0].Cwd != `D:\work\calc` {
		t.Fatalf("cliList[0] = %+v", cliList[0])
	}
}

func TestReadRejectsUnsupportedVersionAndMeta(t *testing.T) {
	t.Setenv("ASB_HOME", t.TempDir())
	t0 := time.Date(2026, 12, 4, 3, 0, 0, 0, time.UTC)
	mainBlob, rows := sampleRows(t0)
	desk := NewDesktop(t.TempDir())

	badVer := filepath.Join(t.TempDir(), "badver.db")
	createConvDB(t, badVer, 2, 4, 1, "v2", mainBlob, rows, false)
	if _, err := desk.Read(badVer); !errors.Is(err, errs.ErrUnsupported) {
		t.Fatalf("user_version=2 err = %v, want ErrUnsupported", err)
	}

	badType := filepath.Join(t.TempDir(), "badtype.db")
	createConvDB(t, badType, 1, 99, 1, "t99", mainBlob, rows, false)
	if _, err := desk.Read(badType); !errors.Is(err, errs.ErrUnsupported) {
		t.Fatalf("trajectory_type=99 err = %v, want ErrUnsupported", err)
	}

	badSource := filepath.Join(t.TempDir(), "badsrc.db")
	createConvDB(t, badSource, 1, 4, 99, "s99", mainBlob, rows, false)
	if _, err := desk.Read(badSource); !errors.Is(err, errs.ErrUnsupported) {
		t.Fatalf("source=99 err = %v, want ErrUnsupported", err)
	}
}

func TestExeMatchers(t *testing.T) {
	if !matchDesktopExe(`C:\Users\u\AppData\Local\Programs\antigravity\Antigravity.exe`) {
		t.Fatal("desktop exe not matched")
	}
	if !matchDesktopExe(`C:\Users\u\AppData\Local\Programs\antigravity\resources\language_server.exe`) {
		t.Fatal("desktop language_server not matched")
	}
	if matchDesktopExe(`C:\Users\u\AppData\Local\Programs\OtherIDE\language_server.exe`) {
		t.Fatal("foreign language_server falsely matched")
	}
	if !matchCLIExe(`C:\Users\u\AppData\Local\agy\bin\agy.exe`) {
		t.Fatal("cli exe not matched")
	}
	if matchCLIExe(`C:\Users\u\AppData\Local\Programs\antigravity\Antigravity.exe`) {
		t.Fatal("desktop exe falsely matched cli")
	}
}

func TestReadUsesStoreOwnSummariesOnly(t *testing.T) {
	t.Setenv("ASB_HOME", t.TempDir())
	t0 := time.Date(2026, 12, 4, 3, 0, 0, 0, time.UTC)
	mainBlob, rows := sampleRows(t0)
	id := "eeee5555-5555-4555-8555-555555555555"

	liveHome := t.TempDir()
	createSummariesDB(t, liveHome, []testSummary{
		{ID: id, Title: "LIVE HOME TITLE", StepCount: 4, WorkspaceURIs: `["file:///D:/live"]`, LastUserIdx: 0},
	})
	backupHome := t.TempDir()
	backupPath := filepath.Join(backupHome, "conversations", id+".db")
	createConvDB(t, backupPath, 1, 4, 1, id, mainBlob, rows, false)
	createSummariesDB(t, backupHome, []testSummary{
		{ID: id, Title: "BACKUP STORE TITLE", StepCount: 4, WorkspaceURIs: `["file:///D:/backup"]`, LastUserIdx: 0},
	})

	desk := NewDesktop(liveHome)
	s, err := desk.Read(backupPath)
	if err != nil {
		t.Fatal(err)
	}
	if s.Title != "BACKUP STORE TITLE" {
		t.Fatalf("backup DB title = %q, want BACKUP STORE TITLE", s.Title)
	}

	standalone := filepath.Join(t.TempDir(), id+".db")
	createConvDB(t, standalone, 1, 4, 1, id, mainBlob, rows, false)
	s2, err := desk.Read(standalone)
	if err != nil {
		t.Fatal(err)
	}
	if s2.Title == "LIVE HOME TITLE" {
		t.Fatalf("standalone DB was contaminated by live home summaries: %q", s2.Title)
	}
}
