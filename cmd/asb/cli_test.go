package main

import (
	"bufio"
	"bytes"
	"database/sql"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/KozekiUii/agent-session-bridge/internal/adapter/agy"
	_ "modernc.org/sqlite"
)

func TestVersionCommand(t *testing.T) {
	var out, errOut bytes.Buffer
	if code := run([]string{"version"}, &out, &errOut); code != 0 || !strings.HasPrefix(out.String(), "asb ") {
		t.Fatalf("code=%d out=%q err=%q", code, out.String(), errOut.String())
	}
}

func TestUnknownCommandIsUsageError(t *testing.T) {
	var out, errOut bytes.Buffer
	if code := run([]string{"nope"}, &out, &errOut); code != 2 {
		t.Fatalf("exit code = %d, want 2", code)
	}
}

// homeArgs copies fixtures into temp homes; cwd replaces the fixtures' D:\work\calc.
func homeArgs(t *testing.T, cwd string) []string {
	t.Helper()
	t.Setenv("ASB_HOME", t.TempDir())
	root := t.TempDir()
	esc := strings.ReplaceAll(cwd, `\`, `\\`)
	files := map[string][2]string{
		"claude": {"../../internal/adapter/claude/testdata/basic.jsonl", "projects/x/11111111-1111-4111-8111-111111111111.jsonl"},
		"codex":  {"../../internal/adapter/codex/testdata/legacy.jsonl", "sessions/2026/12/01/rollout-2026-12-01T10-00-00-01900000-0000-7000-8000-000000000002.jsonl"},
		"pi":     {"../../internal/adapter/pi/testdata/basic.jsonl", "sessions/--x--/2026-12-01T10-00-00-000Z_01900000-0000-7000-8000-0000000000aa.jsonl"},
	}
	var args []string
	for tool, f := range files {
		data, err := os.ReadFile(f[0])
		if err != nil {
			t.Fatal(err)
		}
		data = bytes.ReplaceAll(data, []byte(`D:\\work\\calc`), []byte(esc))
		dst := filepath.Join(root, tool, filepath.FromSlash(f[1]))
		os.MkdirAll(filepath.Dir(dst), 0o700)
		os.WriteFile(dst, data, 0o600)
		args = append(args, "--home", tool+"="+filepath.Join(root, tool))
	}
	args = append(args,
		"--home", "agy-desktop="+filepath.Join(root, "agy-desktop"),
		"--home", "agy-cli="+filepath.Join(root, "agy-cli"),
	)
	return args
}

func TestListJSON(t *testing.T) {
	var out, errOut bytes.Buffer
	args := append([]string{"list", "--all", "--json"}, homeArgs(t, `D:\work\calc`)...)
	if code := run(args, &out, &errOut); code != 0 {
		t.Fatalf("code=%d err=%s", code, errOut.String())
	}
	var list []map[string]any
	if err := json.Unmarshal(out.Bytes(), &list); err != nil || len(list) != 3 {
		t.Fatalf("list = %s (%v)", out.String(), err)
	}
}

func TestMigrateDryRunJSONAndFlagOrder(t *testing.T) {
	var out, errOut bytes.Buffer
	args := append([]string{"migrate", "claude:1111", "--to", "pi", "--dry-run", "--json"}, homeArgs(t, `D:\work\calc`)...)
	if code := run(args, &out, &errOut); code != 0 {
		t.Fatalf("code=%d err=%s", code, errOut.String())
	}
	var res map[string]any
	if err := json.Unmarshal(out.Bytes(), &res); err != nil || res["mode"] != "native" || res["dry_run"] != true {
		t.Fatalf("result = %s", out.String())
	}
}

func TestMigrateUsageErrors(t *testing.T) {
	var out, errOut bytes.Buffer
	h := homeArgs(t, `D:\work\calc`)
	if code := runWith(append([]string{"migrate", "claude:1111"}, h...), strings.NewReader(""), &out, &errOut, false); code != 2 {
		t.Fatalf("missing --to: code=%d", code)
	}
	if code := runWith(append([]string{"migrate", "--to", "pi"}, h...), strings.NewReader(""), &out, &errOut, false); code != 2 {
		t.Fatalf("non-TTY without session: code=%d", code)
	}
}

func TestInteractivePicker(t *testing.T) {
	dir := t.TempDir()
	h := homeArgs(t, dir) // read fixtures before changing directory
	t.Chdir(dir)
	var out, errOut bytes.Buffer
	args := append([]string{"migrate", "--from", "claude", "--to", "pi", "--dry-run"}, h...)
	if code := runWith(args, strings.NewReader("1\n"), &out, &errOut, true); code != 0 {
		t.Fatalf("code=%d out=%s err=%s", code, out.String(), errOut.String())
	}
	if !strings.Contains(out.String(), "Select a session number") || !strings.Contains(out.String(), "Dry run:") {
		t.Fatalf("out = %s", out.String())
	}
}

func TestMigrateFilePathPrintsRealSessionID(t *testing.T) {
	var out, errOut bytes.Buffer
	h := homeArgs(t, `D:\work\calc`)
	// Locate the copied codex rollout file from h (--home codex=<dir>).
	var codexHome string
	for i := 0; i < len(h)-1; i++ {
		if h[i] == "--home" && strings.HasPrefix(h[i+1], "codex=") {
			codexHome = strings.TrimPrefix(h[i+1], "codex=")
		}
	}
	rollout := filepath.Join(codexHome, "sessions", "2026", "12", "01", "rollout-2026-12-01T10-00-00-01900000-0000-7000-8000-000000000002.jsonl")
	args := append([]string{"migrate", rollout, "--to", "claude", "--dry-run"}, h...)
	if code := run(args, &out, &errOut); code != 0 {
		t.Fatalf("code=%d err=%s", code, errOut.String())
	}
	if strings.Contains(out.String(), "codex:rollout-") {
		t.Fatalf("printed filename instead of session ID:\n%s", out.String())
	}
	if !strings.Contains(out.String(), "codex:01900000-0000-7000-8000-000000000002") {
		t.Fatalf("missing real session ID in output:\n%s", out.String())
	}
	out.Reset()
	errOut.Reset()
	if code := run(append([]string{"inspect", rollout}, h...), &out, &errOut); code != 0 {
		t.Fatalf("inspect code=%d err=%s", code, errOut.String())
	}
	if strings.Contains(out.String(), "codex:rollout-") || !strings.Contains(out.String(), "codex:01900000-0000-7000-8000-000000000002") {
		t.Fatalf("inspect printed wrong session ID:\n%s", out.String())
	}
}

func TestDoctorShowsFiveEndpoints(t *testing.T) {
	var out, errOut bytes.Buffer
	args := append([]string{"doctor", "--json"}, homeArgs(t, `D:\work\calc`)...)
	if code := run(args, &out, &errOut); code != 0 {
		t.Fatalf("code=%d err=%s", code, errOut.String())
	}
	var payload struct {
		Tools []struct {
			Tool string `json:"tool"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(out.Bytes(), &payload); err != nil || len(payload.Tools) != 5 {
		t.Fatalf("doctor json = %s (%v)", out.String(), err)
	}
}

func TestMigrateAntigravityNativeExperimentalFlag(t *testing.T) {
	restoreRun := agy.SetRunningCheck(func(func(string) bool) (bool, error) { return false, nil })
	defer restoreRun()
	restoreVer := agy.SetVersionCheck(func(string, ...string) string { return "9.9.9-unverified" })
	defer restoreVer()

	h := homeArgs(t, `D:\work\calc`)
	var cliHome string
	for i := 0; i < len(h)-1; i++ {
		if h[i] == "--home" && strings.HasPrefix(h[i+1], "agy-cli=") {
			cliHome = strings.TrimPrefix(h[i+1], "agy-cli=")
		}
	}
	if err := os.MkdirAll(cliHome, 0o700); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", filepath.Join(cliHome, "conversation_summaries.db"))
	if err != nil {
		t.Fatal(err)
	}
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
	db.Close()
	if err != nil {
		t.Fatal(err)
	}

	// Without --experimental: must fail with exit code 4 (ErrUnsupported).
	var out, errOut bytes.Buffer
	argsNoExp := append([]string{"migrate", "claude:1111", "--to", "agy-cli", "--mode", "native"}, h...)
	if code := run(argsNoExp, &out, &errOut); code != 4 {
		t.Fatalf("without --experimental: code=%d out=%s err=%s, want 4", code, out.String(), errOut.String())
	}

	// With --experimental: must succeed natively.
	out.Reset()
	errOut.Reset()
	argsExp := append([]string{"migrate", "claude:1111", "--to", "agy-cli", "--mode", "native", "--experimental", "--json"}, h...)
	if code := run(argsExp, &out, &errOut); code != 0 {
		t.Fatalf("with --experimental: code=%d err=%s", code, errOut.String())
	}
	var res map[string]any
	if err := json.Unmarshal(out.Bytes(), &res); err != nil || res["mode"] != "native" || res["id"] == "" {
		t.Fatalf("result = %s (%v)", out.String(), err)
	}

	// Verified version 1.5.23 succeeds with --mode native without --experimental.
	restoreVer2 := agy.SetVersionCheck(func(string, ...string) string { return "1.5.23" })
	defer restoreVer2()
	out.Reset()
	errOut.Reset()
	argsVer := append([]string{"migrate", "claude:1111", "--to", "agy-cli", "--mode", "native", "--json"}, h...)
	if code := run(argsVer, &out, &errOut); code != 0 {
		t.Fatalf("verified 1.5.23 without --experimental: code=%d err=%s", code, errOut.String())
	}
}

func TestNoArgsNonTTYReturnsUsage(t *testing.T) {
	var out, errOut bytes.Buffer
	if code := runWith(nil, strings.NewReader(""), &out, &errOut, false); code != 2 || !strings.Contains(errOut.String(), "asb ui") {
		t.Fatalf("no-arg non-TTY: code=%d err=%q", code, errOut.String())
	}
}

func TestUIFlagValidation(t *testing.T) {
	cases := [][]string{
		{"ui", "--addr", "0.0.0.0:9999"},
		{"ui", "--json"},
		{"ui", "unexpected-positional"},
	}
	for _, args := range cases {
		var out, errOut bytes.Buffer
		if code := runWith(args, strings.NewReader(""), &out, &errOut, false); code != 2 {
			t.Errorf("%v: code=%d err=%q, want 2", args, code, errOut.String())
		}
	}
}

func TestUICommandLifecycle(t *testing.T) {
	h := homeArgs(t, `D:\work\calc`)
	pr, pw := io.Pipe()
	var errOut bytes.Buffer
	codeCh := make(chan int, 1)
	go func() {
		args := append([]string{"ui", "--no-open", "--addr", "127.0.0.1:0"}, h...)
		codeCh <- runWith(args, strings.NewReader(""), pw, &errOut, false)
		pw.Close()
	}()

	br := bufio.NewReader(pr)
	line, err := br.ReadString('\n')
	if err != nil {
		t.Fatalf("read startup line: %v (stderr=%s)", err, errOut.String())
	}
	go io.Copy(io.Discard, br)

	idx := strings.Index(line, "http://127.0.0.1:")
	if idx < 0 {
		t.Fatalf("unexpected startup output: %q", line)
	}
	launchURL := strings.TrimSpace(line[idx:])
	base, token, ok := strings.Cut(launchURL, "/?token=")
	if !ok || len(token) != 64 {
		t.Fatalf("malformed launchURL: %q", launchURL)
	}

	// Verify /api/doctor responds while running.
	req, _ := http.NewRequest("GET", base+"/api/doctor", nil)
	req.Header.Set("X-ASB-Token", token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("doctor req: resp=%v err=%v", resp, err)
	}
	resp.Body.Close()

	// Shut down cleanly via /api/shutdown.
	sreq, _ := http.NewRequest("POST", base+"/api/shutdown", nil)
	sreq.Header.Set("X-ASB-Token", token)
	sresp, err := http.DefaultClient.Do(sreq)
	if err != nil || sresp.StatusCode != 200 {
		t.Fatalf("shutdown req: resp=%v err=%v", sresp, err)
	}
	sresp.Body.Close()

	select {
	case code := <-codeCh:
		if code != 0 {
			t.Fatalf("ui exit code = %d, want 0 (stderr=%s)", code, errOut.String())
		}
	case <-time.After(5 * time.Second):
		t.Fatal("ui command did not exit after shutdown")
	}
}
