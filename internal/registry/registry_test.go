package registry

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/KozekiUii/agent-session-bridge/internal/errs"
	"github.com/klauspost/compress/zstd"
)

func copyFile(t *testing.T, src, dst string) {
	t.Helper()
	b, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	os.MkdirAll(filepath.Dir(dst), 0o700)
	if err := os.WriteFile(dst, b, 0o600); err != nil {
		t.Fatal(err)
	}
}

// homes builds temp homes holding one fixture session per tool.
func homes(t *testing.T) map[string]string {
	root := t.TempDir()
	h := map[string]string{
		"claude":      filepath.Join(root, "claude"),
		"codex":       filepath.Join(root, "codex"),
		"pi":          filepath.Join(root, "pi"),
		"agy-desktop": filepath.Join(root, "agy-desktop"),
		"agy-cli":     filepath.Join(root, "agy-cli"),
	}
	copyFile(t, "../adapter/claude/testdata/basic.jsonl",
		filepath.Join(h["claude"], "projects", "D--work-calc", "11111111-1111-4111-8111-111111111111.jsonl"))
	copyFile(t, "../adapter/codex/testdata/paginated.jsonl",
		filepath.Join(h["codex"], "sessions", "2026", "12", "01", "rollout-2026-12-01T10-00-00-01900000-0000-7000-8000-000000000001.jsonl"))
	copyFile(t, "../adapter/pi/testdata/basic.jsonl",
		filepath.Join(h["pi"], "sessions", "--D--work-calc--", "2026-12-01T10-00-00-000Z_01900000-0000-7000-8000-0000000000aa.jsonl"))
	return h
}

func TestResolveHomesPrecedence(t *testing.T) {
	env := map[string]string{"ASB_CODEX_HOME": `X:\asb-codex`, "CODEX_HOME": `X:\native-codex`, "CLAUDE_CONFIG_DIR": `X:\claude-native`}
	got, err := ResolveHomes(map[string]string{"pi": `X:\flag-pi`}, func(k string) string { return env[k] }, `C:\Users\u`)
	if err != nil {
		t.Fatal(err)
	}
	if got["pi"] != `X:\flag-pi` || got["codex"] != `X:\asb-codex` || got["claude"] != `X:\claude-native` {
		t.Fatalf("got %v", got)
	}
	got, _ = ResolveHomes(nil, func(string) string { return "" }, `C:\Users\u`)
	if got["pi"] != filepath.Join(`C:\Users\u`, ".pi", "agent") ||
		got["agy-desktop"] != filepath.Join(`C:\Users\u`, ".gemini", "antigravity") ||
		got["agy-cli"] != filepath.Join(`C:\Users\u`, ".gemini", "antigravity-cli") {
		t.Fatalf("default homes = %v", got)
	}
	envAgy := map[string]string{"ASB_AGY_DESKTOP_HOME": `X:\desk`, "ASB_AGY_CLI_HOME": `X:\cli`}
	gotAgy, err := ResolveHomes(nil, func(k string) string { return envAgy[k] }, `C:\Users\u`)
	if err != nil || gotAgy["agy-desktop"] != `X:\desk` || gotAgy["agy-cli"] != `X:\cli` {
		t.Fatalf("agy env override = %v, %v", gotAgy, err)
	}
	if _, err := ResolveHomes(map[string]string{"nope": "x"}, func(string) string { return "" }, "u"); !errors.Is(err, errs.ErrUsage) {
		t.Fatalf("unknown --home key accepted: %v", err)
	}
}

func TestFind(t *testing.T) {
	r := New(homes(t))
	a, info, err := r.Find("codex:0190", "")
	if err != nil || a.Name() != "codex" || info.ID != "01900000-0000-7000-8000-000000000001" {
		t.Fatalf("tool:prefix = %v %+v %v", a, info, err)
	}
	if _, _, err := r.Find("0190", ""); !errors.Is(err, errs.ErrUsage) {
		t.Fatalf("ambiguous prefix (codex+pi) must be a usage error, got %v", err)
	}
	if a, _, err := r.Find("1111", ""); err != nil || a.Name() != "claude" {
		t.Fatalf("unique prefix: %v %v", a, err)
	}
	if _, _, err := r.Find("zzzz", ""); !errors.Is(err, errs.ErrNotFound) {
		t.Fatalf("missing: %v", err)
	}
	p := filepath.Join(r.adapters["pi"].Home(), "sessions", "--D--work-calc--", "2026-12-01T10-00-00-000Z_01900000-0000-7000-8000-0000000000aa.jsonl")
	if a, info, err := r.Find(p, ""); err != nil || a.Name() != "pi" || info.Path != p {
		t.Fatalf("path sniff: %v %+v %v", a, info, err)
	}
}

func TestLatest(t *testing.T) {
	r := New(homes(t))
	a, info, err := r.Latest("claude", `D:\work\calc`)
	if err != nil || a.Name() != "claude" || info.Tool != "claude" {
		t.Fatalf("latest = %v %+v %v", a, info, err)
	}
	if _, _, err := r.Latest("", `D:\nowhere`); !errors.Is(err, errs.ErrNotFound) {
		t.Fatalf("err = %v", err)
	}
}

func TestSniffCodexZst(t *testing.T) {
	raw, err := os.ReadFile("../adapter/codex/testdata/paginated.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	w, err := zstd.NewWriter(&buf)
	if err != nil {
		t.Fatal(err)
	}
	w.Write(raw)
	w.Close()
	p := filepath.Join(t.TempDir(), "rollout-2026-12-01T10-00-00-01900000-0000-7000-8000-000000000001.jsonl.zst")
	if err := os.WriteFile(p, buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	tool, err := Sniff(p)
	if err != nil || tool != "codex" {
		t.Fatalf("Sniff(.jsonl.zst) = %q, %v", tool, err)
	}
	r := New(homes(t))
	a, info, err := r.Find(p, "")
	if err != nil || a.Name() != "codex" || info.Path != p {
		t.Fatalf("Find(.jsonl.zst) = %v %+v %v", a, info, err)
	}
}

func TestSniffAntigravitySQLite(t *testing.T) {
	root := t.TempDir()
	deskDB := filepath.Join(root, "antigravity", "conversations", "desk-1.db")
	cliDB := filepath.Join(root, "antigravity-cli", "conversations", "cli-1.db")
	magic := append([]byte("SQLite format 3\x00"), make([]byte, 84)...)
	for _, p := range []string{deskDB, cliDB} {
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, magic, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if tool, err := Sniff(deskDB); err != nil || tool != "agy-desktop" {
		t.Fatalf("Sniff(desk) = %q, %v", tool, err)
	}
	if tool, err := Sniff(cliDB); err != nil || tool != "agy-cli" {
		t.Fatalf("Sniff(cli) = %q, %v", tool, err)
	}
	// Custom --home agy-cli=<dir> without "antigravity-cli" in path must resolve to agy-cli in Find.
	h := homes(t)
	customCLI := filepath.Join(root, "my-custom-cli-store")
	customDB := filepath.Join(customCLI, "conversations", "c2.db")
	if err := os.MkdirAll(filepath.Dir(customDB), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(customDB, magic, 0o600); err != nil {
		t.Fatal(err)
	}
	h["agy-cli"] = customCLI
	a, _, err := New(h).Find(customDB, "")
	if err != nil || a.Name() != "agy-cli" {
		t.Fatalf("Find(custom agy-cli home) = %v, %v", a, err)
	}
	// Relative path inside antigravity-cli/conversations must still sniff as agy-cli.
	t.Chdir(filepath.Join(root, "antigravity-cli"))
	if tool, err := Sniff(filepath.Join("conversations", "cli-1.db")); err != nil || tool != "agy-cli" {
		t.Fatalf("Sniff(relative cli) = %q, %v", tool, err)
	}
}
