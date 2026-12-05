package app

import (
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/KozekiUii/agent-session-bridge/internal/errs"
	"github.com/KozekiUii/agent-session-bridge/internal/ir"
	"github.com/KozekiUii/agent-session-bridge/internal/pbwire"
	"github.com/KozekiUii/agent-session-bridge/internal/registry"
	_ "modernc.org/sqlite"
)

var fixtures = map[string][2]string{ // tool -> {fixture, relative destination inside home}
	"claude": {"../adapter/claude/testdata/basic.jsonl", "projects/D--work-calc/11111111-1111-4111-8111-111111111111.jsonl"},
	"codex":  {"../adapter/codex/testdata/legacy.jsonl", "sessions/2026/12/01/rollout-2026-12-01T10-00-00-01900000-0000-7000-8000-000000000002.jsonl"},
	"pi":     {"../adapter/pi/testdata/basic.jsonl", "sessions/--D--work-calc--/2026-12-01T10-00-00-000Z_01900000-0000-7000-8000-0000000000aa.jsonl"},
}

// setup creates fresh homes with one fixture per tool and a private ASB_HOME.
func setup(t *testing.T) (*registry.Registry, map[string]string) {
	t.Helper()
	t.Setenv("ASB_HOME", t.TempDir())
	root := t.TempDir()
	homes := map[string]string{}
	for tool, f := range fixtures {
		homes[tool] = filepath.Join(root, tool)
		data, err := os.ReadFile(f[0])
		if err != nil {
			t.Fatal(err)
		}
		dst := filepath.Join(homes[tool], filepath.FromSlash(f[1]))
		os.MkdirAll(filepath.Dir(dst), 0o700)
		if err := os.WriteFile(dst, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	homes["agy-desktop"] = filepath.Join(root, "agy-desktop")
	homes["agy-cli"] = filepath.Join(root, "agy-cli")
	writeAgyFixture(t, homes["agy-desktop"], "22222222-2222-4222-8222-222222222222", 1)
	writeAgyFixture(t, homes["agy-cli"], "33333333-3333-4333-8333-333333333333", 17)
	writeAgySummariesDB(t, homes["agy-desktop"])
	writeAgySummariesDB(t, homes["agy-cli"])
	return registry.New(homes), homes
}

func writeAgySummariesDB(t *testing.T, home string) {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(home, "conversation_summaries.db"))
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
		last_user_input_time DATETIME NOT NULL,
		last_user_input_step_index INTEGER NOT NULL DEFAULT -1,
		app_data_dir TEXT NOT NULL DEFAULT "",
		raw_summary BLOB
	);`)
	if err != nil {
		t.Fatal(err)
	}
}

func writeAgyFixture(t *testing.T, home, id string, source int) {
	t.Helper()
	p := filepath.Join(home, "conversations", id+".db")
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", p)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, q := range []string{
		`PRAGMA user_version=1;`,
		`CREATE TABLE trajectory_meta (trajectory_id TEXT PRIMARY KEY, cascade_id TEXT, trajectory_type INTEGER, source INTEGER);`,
		`CREATE TABLE steps (idx INTEGER PRIMARY KEY, step_type INTEGER NOT NULL DEFAULT 0, status INTEGER NOT NULL DEFAULT 0, metadata BLOB, step_payload BLOB, step_format INTEGER NOT NULL DEFAULT 0);`,
		`CREATE TABLE trajectory_metadata_blob (id TEXT PRIMARY KEY, data BLOB);`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	t0 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	var mainBlob []byte
	mainBlob = pbwire.AppendTimestamp(mainBlob, 2, t0)
	mainBlob = pbwire.AppendString(mainBlob, 7, `file:///D:/work/calc`)
	if _, err := db.Exec(`INSERT INTO trajectory_meta VALUES (?, ?, 4, ?)`, "traj-"+id, id, source); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO trajectory_metadata_blob VALUES ('main', ?)`, mainBlob); err != nil {
		t.Fatal(err)
	}
	mkStep := func(st int, ts time.Time, linked, body []byte, bodyField uint32) []byte {
		meta := pbwire.AppendTimestamp(nil, 1, ts)
		if len(linked) > 0 {
			meta = pbwire.AppendMessage(meta, 4, linked)
		}
		var b []byte
		b = pbwire.AppendVarint(b, 1, uint64(st))
		b = pbwire.AppendVarint(b, 4, 3)
		b = pbwire.AppendMessage(b, 5, meta)
		b = pbwire.AppendMessage(b, bodyField, body)
		return b
	}
	tc := pbwire.AppendString(pbwire.AppendString(pbwire.AppendString(nil, 1, "tc_1"), 2, "Bash"), 3, `{"command":"go test ./..."}`)
	s0 := mkStep(14, t0, nil, pbwire.AppendString(nil, 2, "Fix the failing test in calc.go"), 19)
	s1Body := pbwire.AppendMessage(pbwire.AppendString(nil, 1, "Let me run the tests."), 7, tc)
	s1 := mkStep(15, t0.Add(time.Second), nil, s1Body, 20)
	s2 := mkStep(132, t0.Add(2*time.Second), tc, pbwire.AppendMessage(nil, 2, pbwire.AppendString(nil, 1, "FAIL: TestAdd")), 140)
	s3 := mkStep(15, t0.Add(3*time.Second), nil, pbwire.AppendString(nil, 1, "Fixed."), 20)
	for i, step := range []struct {
		st int
		b  []byte
	}{{14, s0}, {15, s1}, {132, s2}, {15, s3}} {
		if _, err := db.Exec(`INSERT INTO steps (idx, step_type, status, step_payload, step_format) VALUES (?, ?, 3, ?, 0)`, i, step.st, step.b); err != nil {
			t.Fatal(err)
		}
	}
}

func toolSession() *ir.Session {
	s := ir.NewSession("claude", "x")
	s.Add(ir.Event{Kind: ir.KindMessage, Role: ir.RoleUser, Text: "hi"})
	s.Add(ir.Event{Kind: ir.KindToolCall, ToolCallID: "c1", ToolName: "Bash", ArgsJSON: `{}`})
	s.Add(ir.Event{Kind: ir.KindToolResult, ToolCallID: "c1", Text: "ok"})
	return s
}

func TestPrepare(t *testing.T) {
	same, err := Prepare(toolSession(), "claude")
	if err != nil || same.Events[1].Kind != ir.KindToolCall {
		t.Fatalf("same-format must keep tools: %+v %v", same, err)
	}
	cross, err := Prepare(toolSession(), "codex")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range cross.Events {
		if e.Kind != ir.KindMessage {
			t.Fatalf("cross-format left a %s event", e.Kind)
		}
	}
	if cross.Losses["tool_as_text"] != 1 {
		t.Fatalf("losses = %v", cross.Losses)
	}
	if _, err := Prepare(ir.NewSession("pi", "empty"), "codex"); !errors.Is(err, errs.ErrUnsupported) {
		t.Fatalf("empty session err = %v", err)
	}

	// Antigravity target preserves thinking, compaction, and structured tool calls.
	rich := ir.NewSession("pi", "rich")
	rich.Add(ir.Event{Kind: ir.KindCompaction, Text: "earlier summary"})
	rich.Add(ir.Event{Kind: ir.KindMessage, Role: ir.RoleUser, Text: "hi"})
	rich.Add(ir.Event{Kind: ir.KindThinking, Text: "step A"})
	rich.Add(ir.Event{Kind: ir.KindThinking, Text: "step B"})
	rich.Add(ir.Event{Kind: ir.KindToolCall, ToolCallID: "c1", ToolName: "powershell", ArgsJSON: `{"cmd":"ls"}`})
	rich.Add(ir.Event{Kind: ir.KindToolResult, ToolCallID: "c1", ToolName: "powershell", Text: "ok"})
	rich.Add(ir.Event{Kind: ir.KindMessage, Role: ir.RoleAssistant, Text: "done"})
	agyPrep, err := Prepare(rich, "agy-desktop")
	if err != nil {
		t.Fatalf("Prepare agy-desktop: %v", err)
	}
	if len(agyPrep.Events) != 6 ||
		agyPrep.Events[0].Kind != ir.KindCompaction ||
		agyPrep.Events[2].Kind != ir.KindThinking || agyPrep.Events[2].Text != "step A\n\nstep B" ||
		agyPrep.Events[3].Kind != ir.KindToolCall || agyPrep.Events[4].Kind != ir.KindToolResult {
		t.Fatalf("agy prepared events = %+v", agyPrep.Events)
	}
	if agyPrep.Losses["tool_as_text"] != 0 || agyPrep.Losses["thinking"] != 0 || agyPrep.Losses["compaction_as_text"] != 0 {
		t.Fatalf("agy losses = %s", agyPrep.Losses)
	}

	// Non-Antigravity target drops thinking, textifies cross-format tools, and converts compactions.
	claudePrep, err := Prepare(rich, "claude")
	if err != nil {
		t.Fatalf("Prepare claude: %v", err)
	}
	if claudePrep.Losses["thinking"] != 2 || claudePrep.Losses["tool_as_text"] != 1 || claudePrep.Losses["compaction_as_text"] != 1 {
		t.Fatalf("claude losses = %s", claudePrep.Losses)
	}
}

func TestMigrateNativeWritesSessionAndManifest(t *testing.T) {
	reg, _ := setup(t)
	src, info, err := reg.Find("claude:1111", "")
	if err != nil {
		t.Fatal(err)
	}
	res, err := Migrate(reg, src, info, Options{To: "codex"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Mode != ModeNative || res.ID == "" || res.Manifest == "" || res.SourceSHA256 == "" {
		t.Fatalf("result = %+v", res)
	}
	dst, _ := reg.Get("codex")
	if _, err := dst.Read(res.Path); err != nil {
		t.Fatalf("written session unreadable: %v", err)
	}
	if _, err := os.Stat(res.Manifest); err != nil {
		t.Fatalf("manifest missing: %v", err)
	}
}

func TestMigrateFallsBackToHandoffWhenTargetMissing(t *testing.T) {
	reg, homes := setup(t)
	homes["pi"] = filepath.Join(t.TempDir(), "no-pi")
	reg = registry.New(homes)
	src, info, _ := reg.Find("claude:1111", "")
	res, err := Migrate(reg, src, info, Options{To: "pi"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Mode != ModeHandoff || res.FallbackReason == "" || res.TargetSHA256 == "" {
		t.Fatalf("result = %+v", res)
	}
	if b, err := os.ReadFile(res.Path); err != nil || len(b) == 0 {
		t.Fatalf("handoff file: %v", err)
	}
	if _, err := Migrate(reg, src, info, Options{To: "pi", Mode: ModeNative}); !errors.Is(err, errs.ErrNotFound) {
		t.Fatalf("explicit native must fail, got %v", err)
	}
}

func TestMigrateDryRunWritesNothing(t *testing.T) {
	reg, homes := setup(t)
	src, info, _ := reg.Find("claude:1111", "")
	res, err := Migrate(reg, src, info, Options{To: "pi", DryRun: true})
	if err != nil || !res.DryRun {
		t.Fatalf("%+v %v", res, err)
	}
	entries, _ := os.ReadDir(filepath.Join(homes["pi"], "sessions"))
	if len(entries) != 1 { // only the fixture bucket
		t.Fatalf("dry run touched pi home: %v", entries)
	}
	if entries, _ := os.ReadDir(os.Getenv("ASB_HOME")); len(entries) != 0 {
		t.Fatalf("dry run wrote state: %v", entries)
	}
}

func TestExportAndInspect(t *testing.T) {
	reg, _ := setup(t)
	src, info, err := reg.Find("pi:0190", "")
	if err != nil {
		t.Fatal(err)
	}
	md, err := Export(src, info, "md", 0)
	if err != nil || len(md) == 0 {
		t.Fatalf("export md: %v", err)
	}
	if _, err := Export(src, info, "pdf", 0); !errors.Is(err, errs.ErrUsage) {
		t.Fatalf("bad format err = %v", err)
	}
	st, err := Inspect(src, info)
	if err != nil || st.Counts["tool_call"] != 1 || st.Title != "Calc fix" {
		t.Fatalf("inspect = %+v %v", st, err)
	}
}
