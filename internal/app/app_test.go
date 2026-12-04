package app

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/KozekiUii/agent-session-bridge/internal/errs"
	"github.com/KozekiUii/agent-session-bridge/internal/ir"
	"github.com/KozekiUii/agent-session-bridge/internal/registry"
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
	return registry.New(homes), homes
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
