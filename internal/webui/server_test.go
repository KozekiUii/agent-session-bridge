package webui

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/KozekiUii/agent-session-bridge/internal/adapter/agy"
	"github.com/KozekiUii/agent-session-bridge/internal/errs"
	"github.com/KozekiUii/agent-session-bridge/internal/pbwire"
	"github.com/KozekiUii/agent-session-bridge/internal/registry"
	_ "modernc.org/sqlite"
)

func setupTestServer(t *testing.T) (*Server, *httptest.Server, map[string]string) {
	t.Helper()
	t.Setenv("ASB_HOME", t.TempDir())
	restoreRun := agy.SetRunningCheck(func(func(string) bool) (bool, error) { return false, nil })
	t.Cleanup(restoreRun)
	restoreVer := agy.SetVersionCheck(func(string, ...string) string { return "1.5.23" })
	t.Cleanup(restoreVer)

	root := t.TempDir()
	homes := map[string]string{
		"claude":      filepath.Join(root, "claude"),
		"codex":       filepath.Join(root, "codex"),
		"pi":          filepath.Join(root, "pi"),
		"agy-desktop": filepath.Join(root, "agy-desktop"),
		"agy-cli":     filepath.Join(root, "agy-cli"),
	}
	copyFixture(t, "../adapter/claude/testdata/basic.jsonl",
		filepath.Join(homes["claude"], "projects", "D--work-calc", "11111111-1111-4111-8111-111111111111.jsonl"))
	copyFixture(t, "../adapter/codex/testdata/legacy.jsonl",
		filepath.Join(homes["codex"], "sessions", "2026", "12", "01", "rollout-2026-12-01T10-00-00-01900000-0000-7000-8000-000000000002.jsonl"))
	copyFixture(t, "../adapter/pi/testdata/basic.jsonl",
		filepath.Join(homes["pi"], "sessions", "--D--work-calc--", "2026-12-01T10-00-00-000Z_01900000-0000-7000-8000-0000000000aa.jsonl"))

	writeAgyTestStore(t, homes["agy-desktop"], "22222222-2222-4222-8222-222222222222", 1)
	writeAgyTestStore(t, homes["agy-cli"], "33333333-3333-4333-8333-333333333333", 17)

	reg := registry.New(homes)
	srv := New(reg, "test-1.0")
	ts := httptest.NewUnstartedServer(nil)
	srv.bindAddr(ts.Listener.Addr().String())
	ts.Config.Handler = srv.Handler()
	ts.Start()
	t.Cleanup(ts.Close)
	return srv, ts, homes
}

func copyFixture(t *testing.T, src, dst string) {
	t.Helper()
	b, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dst, b, 0o600); err != nil {
		t.Fatal(err)
	}
}

func writeAgyTestStore(t *testing.T, home, id string, source int) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(home, "conversations"), 0o700); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", filepath.Join(home, "conversation_summaries.db"))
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

	p := filepath.Join(home, "conversations", id+".db")
	cdb, err := sql.Open("sqlite", p)
	if err != nil {
		t.Fatal(err)
	}
	defer cdb.Close()
	for _, q := range []string{
		`PRAGMA user_version=1;`,
		`CREATE TABLE trajectory_meta (trajectory_id TEXT PRIMARY KEY, cascade_id TEXT, trajectory_type INTEGER, source INTEGER);`,
		`CREATE TABLE steps (idx INTEGER PRIMARY KEY, step_type INTEGER NOT NULL DEFAULT 0, status INTEGER NOT NULL DEFAULT 0, metadata BLOB, step_payload BLOB, step_format INTEGER NOT NULL DEFAULT 0);`,
		`CREATE TABLE trajectory_metadata_blob (id TEXT PRIMARY KEY, data BLOB);`,
	} {
		if _, err := cdb.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	t0 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	mainBlob := pbwire.AppendString(pbwire.AppendTimestamp(nil, 2, t0), 7, `file:///D:/work/other`)
	cdb.Exec(`INSERT INTO trajectory_meta VALUES (?, ?, 4, ?)`, "traj-"+id, id, source)
	cdb.Exec(`INSERT INTO trajectory_metadata_blob VALUES ('main', ?)`, mainBlob)
	s0 := pbwire.AppendMessage(pbwire.AppendMessage(pbwire.AppendVarint(pbwire.AppendVarint(nil, 1, 14), 4, 3), 5, pbwire.AppendTimestamp(nil, 1, t0)), 19, pbwire.AppendString(nil, 2, "Fix the failing test in calc.go"))
	s1 := pbwire.AppendMessage(pbwire.AppendMessage(pbwire.AppendVarint(pbwire.AppendVarint(nil, 1, 15), 4, 3), 5, pbwire.AppendTimestamp(nil, 1, t0.Add(time.Second))), 20, pbwire.AppendString(nil, 1, "Fixed."))
	cdb.Exec(`INSERT INTO steps (idx, step_type, status, step_payload, step_format) VALUES (0, 14, 3, ?, 0)`, s0)
	cdb.Exec(`INSERT INTO steps (idx, step_type, status, step_payload, step_format) VALUES (1, 15, 3, ?, 0)`, s1)
}

func apiReq(t *testing.T, ts *httptest.Server, srv *Server, method, path string, body any) *http.Response {
	t.Helper()
	var r io.Reader
	if body != nil {
		switch v := body.(type) {
		case string:
			r = strings.NewReader(v)
		default:
			b, err := json.Marshal(v)
			if err != nil {
				t.Fatal(err)
			}
			r = bytes.NewReader(b)
		}
	}
	req, err := http.NewRequest(method, ts.URL+path, r)
	if err != nil {
		t.Fatal(err)
	}
	if srv != nil {
		req.Header.Set("X-ASB-Token", srv.Token())
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json; charset=utf-8")
	}
	resp, err := ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

func TestNormalizeLoopbackAddr(t *testing.T) {
	valid := []struct {
		in   string
		want string
	}{
		{"", "127.0.0.1:0"},
		{"127.0.0.1:0", "127.0.0.1:0"},
		{"localhost:8080", "127.0.0.1:8080"},
		{"LOCALHOST:0", "127.0.0.1:0"},
		{"[::1]:9090", "[::1]:9090"},
	}
	for _, c := range valid {
		got, _, _, err := NormalizeLoopbackAddr(c.in)
		if err != nil || got != c.want {
			t.Errorf("NormalizeLoopbackAddr(%q) = %q, %v; want %q", c.in, got, err, c.want)
		}
	}
	invalid := []string{
		"0.0.0.0:8080",
		":8080",
		"127.0.0.2:8080",
		"192.168.1.5:8080",
		"[::]:8080",
		"[::ffff:127.0.0.1]:8080",
		"[::1%lo]:8080",
		"example.com:8080",
		"127.0.0.1:70000",
		"127.0.0.1:-1",
		"not-an-addr",
	}
	for _, bad := range invalid {
		if got, _, _, err := NormalizeLoopbackAddr(bad); !errors.Is(err, errs.ErrUsage) {
			t.Errorf("NormalizeLoopbackAddr(%q) = %q, %v; want ErrUsage", bad, got, err)
		}
	}
}

func TestSecurityMiddleware(t *testing.T) {
	srv, ts, _ := setupTestServer(t)

	// 1. Root SPA shell works without token and sets strict security headers.
	resp, err := ts.Client().Get(ts.URL + "/")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET / status = %d", resp.StatusCode)
	}
	if !strings.Contains(resp.Header.Get("Content-Security-Policy"), "object-src 'none'") {
		t.Fatalf("missing strict CSP: %q", resp.Header.Get("Content-Security-Policy"))
	}
	if resp.Header.Get("Cache-Control") != "no-store" || resp.Header.Get("Cross-Origin-Resource-Policy") != "same-origin" {
		t.Fatalf("missing security headers: %+v", resp.Header)
	}
	if !strings.Contains(string(body), "test-1.0") {
		t.Fatalf("version not rendered in index.html")
	}

	// 2. Unknown root path returns 404 (not caught by GET /{$}).
	resp, _ = ts.Client().Get(ts.URL + "/does-not-exist")
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("unknown path status = %d, want 404", resp.StatusCode)
	}

	// 3. Missing or wrong token on /api/* -> 403.
	resp = apiReq(t, ts, nil, "GET", "/api/doctor", nil)
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("missing token status = %d, want 403", resp.StatusCode)
	}

	// 4. Spoofed Host header (DNS rebinding) -> 403.
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "http://evil.com/api/doctor", nil)
	req.Host = "evil.com"
	req.Header.Set("X-ASB-Token", srv.Token())
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("spoofed Host status = %d, want 403", rec.Code)
	}

	// 5. Cross-origin Origin header -> 403.
	rec = httptest.NewRecorder()
	req = httptest.NewRequest("GET", ts.URL+"/api/doctor", nil)
	req.Header.Set("X-ASB-Token", srv.Token())
	req.Header.Set("Origin", "http://127.0.0.1:9999")
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("cross-port Origin status = %d, want 403", rec.Code)
	}

	// 6. Sec-Fetch-Site: same-site (another localhost port) -> 403 on /api/* and /assets/*.
	for _, p := range []string{"/api/doctor", "/assets/app.js"} {
		rec = httptest.NewRecorder()
		req = httptest.NewRequest("GET", ts.URL+p, nil)
		req.Header.Set("X-ASB-Token", srv.Token())
		req.Header.Set("Sec-Fetch-Site", "same-site")
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("Sec-Fetch-Site same-site on %s = %d, want 403", p, rec.Code)
		}
	}

	// 7. Wrong Content-Type -> 415.
	req, _ = http.NewRequest("POST", ts.URL+"/api/inspect", strings.NewReader(`{"tool":"claude","id":"x"}`))
	req.Header.Set("X-ASB-Token", srv.Token())
	req.Header.Set("Content-Type", "text/plain")
	resp, _ = ts.Client().Do(req)
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnsupportedMediaType {
		t.Fatalf("wrong Content-Type status = %d, want 415", resp.StatusCode)
	}

	// 8. Unknown JSON field (typo dryRun instead of dry_run) -> 400!
	resp = apiReq(t, ts, srv, "POST", "/api/migrate", `{"items":[{"tool":"claude","id":"11111111-1111-4111-8111-111111111111"}],"to":"pi","dryRun":true}`)
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("unknown JSON field status = %d, want 400", resp.StatusCode)
	}

	// 8b. >1 MiB trailing whitespace after valid JSON -> 413 payload_too_large.
	oversized := `{"tool":"claude","id":"11111111-1111-4111-8111-111111111111"}` + strings.Repeat(" ", (1<<20)+64)
	resp = apiReq(t, ts, srv, "POST", "/api/inspect", oversized)
	resp.Body.Close()
	if resp.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized trailing body status = %d, want 413", resp.StatusCode)
	}

	// 9. Path traversal / prefix match rejected in inspect.
	for _, badID := range []string{"", "../secret", `a\b`, "1111", "abc\x00def"} {
		resp = apiReq(t, ts, srv, "POST", "/api/inspect", map[string]string{"tool": "claude", "id": badID})
		resp.Body.Close()
		if resp.StatusCode != http.StatusBadRequest && resp.StatusCode != http.StatusNotFound {
			t.Fatalf("badID %q status = %d, want 400 or 404", badID, resp.StatusCode)
		}
	}
}

func TestAPIEndToEnd(t *testing.T) {
	srv, ts, _ := setupTestServer(t)

	// 1. /api/doctor exposes capabilities cleanly.
	resp := apiReq(t, ts, srv, "GET", "/api/doctor", nil)
	var doc struct {
		Version string `json:"version"`
		Tools   []struct {
			Tool              string `json:"tool"`
			DefaultMode       string `json:"default_mode"`
			NativeVerified    bool   `json:"native_verified"`
			BlocksWhenRunning bool   `json:"blocks_when_running"`
		} `json:"tools"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&doc); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 || len(doc.Tools) != 5 {
		t.Fatalf("doctor = %d %+v", resp.StatusCode, doc)
	}
	for _, tool := range doc.Tools {
		switch tool.Tool {
		case "codex":
			if tool.BlocksWhenRunning || !tool.NativeVerified || tool.DefaultMode != "native" {
				t.Fatalf("codex caps = %+v", tool)
			}
		case "agy-cli":
			if !tool.BlocksWhenRunning || !tool.NativeVerified || tool.DefaultMode != "handoff" {
				t.Fatalf("agy-cli caps = %+v", tool)
			}
		case "agy-desktop":
			if !tool.BlocksWhenRunning || tool.NativeVerified || tool.DefaultMode != "handoff" {
				t.Fatalf("agy-desktop caps = %+v", tool)
			}
		}
	}

	// 2. /api/sessions returns all 5 sessions and pre-filter cwds.
	resp = apiReq(t, ts, srv, "GET", "/api/sessions?cwd=D:\\work\\calc", nil)
	var sessResp struct {
		Sessions []map[string]any `json:"sessions"`
		Cwds     []string         `json:"cwds"`
		Warnings []string         `json:"warnings"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&sessResp); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if len(sessResp.Sessions) != 3 {
		t.Fatalf("filtered sessions = %d, want 3", len(sessResp.Sessions))
	}
	// cwds must include BOTH D:\work\calc and D:\work\other (collected before cwd filter!).
	if len(sessResp.Cwds) != 2 {
		t.Fatalf("cwds = %v, want 2 distinct dirs", sessResp.Cwds)
	}

	// 3. /api/inspect returns stats without message bodies.
	resp = apiReq(t, ts, srv, "POST", "/api/inspect", map[string]string{
		"tool": "claude",
		"id":   "11111111-1111-4111-8111-111111111111",
	})
	var stats map[string]any
	json.NewDecoder(resp.Body).Decode(&stats)
	resp.Body.Close()
	if resp.StatusCode != 200 || stats["title"] != "Fix the failing test in calc.go" {
		t.Fatalf("inspect = %d %+v", resp.StatusCode, stats)
	}

	// 4. /api/export returns safe Markdown download with sanitized Content-Disposition.
	resp = apiReq(t, ts, srv, "POST", "/api/export", map[string]any{
		"tool": "claude",
		"id":   "11111111-1111-4111-8111-111111111111",
	})
	md, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || !strings.Contains(resp.Header.Get("Content-Type"), "text/markdown") ||
		!strings.Contains(resp.Header.Get("Content-Disposition"), "claude-11111111-1111-41.md") ||
		!strings.Contains(string(md), "# Session handoff") {
		t.Fatalf("export = %d ct=%q cd=%q len=%d", resp.StatusCode, resp.Header.Get("Content-Type"), resp.Header.Get("Content-Disposition"), len(md))
	}

	// 5. /api/migrate batch (1 valid + 1 missing) isolates per-item errors and supports dry_run.
	resp = apiReq(t, ts, srv, "POST", "/api/migrate", map[string]any{
		"items": []map[string]string{
			{"tool": "claude", "id": "11111111-1111-4111-8111-111111111111"},
			{"tool": "pi", "id": "does-not-exist"},
		},
		"to":      "codex",
		"dry_run": true,
	})
	var migResp struct {
		Results []struct {
			OK        bool           `json:"ok"`
			Result    map[string]any `json:"result"`
			Error     string         `json:"error"`
			ErrorCode string         `json:"error_code"`
		} `json:"results"`
	}
	json.NewDecoder(resp.Body).Decode(&migResp)
	resp.Body.Close()
	if resp.StatusCode != 200 || len(migResp.Results) != 2 || !migResp.Results[0].OK || migResp.Results[1].OK || migResp.Results[1].Result != nil || migResp.Results[1].ErrorCode != "not_found" {
		t.Fatalf("batch migrate = %d %+v", resp.StatusCode, migResp)
	}

	// 6. Duplicate items rejected with 400.
	resp = apiReq(t, ts, srv, "POST", "/api/migrate", map[string]any{
		"items": []map[string]string{
			{"tool": "claude", "id": "11111111-1111-4111-8111-111111111111"},
			{"tool": "claude", "id": "11111111-1111-4111-8111-111111111111"},
		},
		"to": "pi",
	})
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("duplicate items status = %d, want 400", resp.StatusCode)
	}

	// 7. Concurrent migration returns 409 busy.
	srv.migrateMu.Lock()
	resp = apiReq(t, ts, srv, "POST", "/api/migrate", map[string]any{
		"items":   []map[string]string{{"tool": "claude", "id": "11111111-1111-4111-8111-111111111111"}},
		"to":      "pi",
		"dry_run": true,
	})
	srv.migrateMu.Unlock()
	resp.Body.Close()
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("busy migrate status = %d, want 409", resp.StatusCode)
	}
}

func TestServeAndShutdownGracefully(t *testing.T) {
	t.Setenv("ASB_HOME", t.TempDir())
	srv := New(registry.New(map[string]string{}), "dev")
	ln, launchURL, err := srv.Listen("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	if err := validateLaunchURL(launchURL); err != nil {
		t.Fatalf("launchURL %q invalid: %v", launchURL, err)
	}

	done := make(chan error, 1)
	go func() {
		done <- srv.Serve(context.Background(), ln)
	}()

	// Trigger graceful shutdown via POST /api/shutdown.
	base := strings.Split(launchURL, "?")[0]
	req, _ := http.NewRequest("POST", strings.TrimSuffix(base, "/")+"/api/shutdown", nil)
	req.Header.Set("X-ASB-Token", srv.Token())
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("shutdown req: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("shutdown status = %d", resp.StatusCode)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Serve returned err = %v, want nil", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Serve did not exit after /api/shutdown")
	}
}

func TestStaticAssetsOfflineAndNoInnerHTML(t *testing.T) {
	for _, name := range []string{"static/index.html", "static/app.css", "static/app.js"} {
		b, err := staticFS.ReadFile(name)
		if err != nil {
			t.Fatalf("read embedded %s: %v", name, err)
		}
		txt := string(b)
		if strings.Contains(txt, "http://") || strings.Contains(txt, "https://") {
			t.Errorf("%s contains external URL", name)
		}
		if strings.HasSuffix(name, ".html") && strings.Contains(strings.ToLower(txt), "style=") {
			t.Errorf("%s must not use inline style attributes (blocked by CSP style-src 'self')", name)
		}
		if strings.HasSuffix(name, ".js") {
			if strings.Contains(txt, "innerHTML") {
				t.Errorf("%s must not use innerHTML", name)
			}
			if strings.Contains(txt, ".style.") || strings.Contains(txt, "insertAdjacentHTML") {
				t.Errorf("%s must not mutate inline styles or use insertAdjacentHTML", name)
			}
		}
	}
}

func TestValidateLaunchURLRejectsSmuggling(t *testing.T) {
	tok := strings.Repeat("a", 64)
	for _, good := range []string{
		"http://127.0.0.1:8080/?token=" + tok,
		"http://[::1]:9090/?token=" + tok,
	} {
		if err := validateLaunchURL(good); err != nil {
			t.Errorf("valid URL %q rejected: %v", good, err)
		}
	}
	for _, bad := range []string{
		"http://127.0.0.1:8080/?token=" + tok + "&;payload",
		"http://127.0.0.1:8080/?token=" + tok + "&%ZZ",
		"http://127.0.0.1:8080/?token=" + tok + "#",
		"http://127.0.0.1:8080/?%74oken=" + tok,
		"http://127.0.0.1:8080/?token=" + tok + "&extra=1",
		"http://127.0.0.1:@evil.com/?token=" + tok,
		"http://localhost:8080/?token=" + tok,
	} {
		if err := validateLaunchURL(bad); !errors.Is(err, errs.ErrUsage) {
			t.Errorf("smuggled URL %q err = %v, want ErrUsage", bad, err)
		}
	}
}
