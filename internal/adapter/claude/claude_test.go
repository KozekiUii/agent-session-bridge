package claude

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/KozekiUii/agent-session-bridge/internal/adapter"
	"github.com/KozekiUii/agent-session-bridge/internal/errs"
	"github.com/KozekiUii/agent-session-bridge/internal/ir"
)

const fixtureID = "11111111-1111-4111-8111-111111111111"

func fixtureHome(t *testing.T) (home, path string) {
	t.Helper()
	home = t.TempDir()
	dir := filepath.Join(home, "projects", "D--work-calc")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join("testdata", "basic.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	path = filepath.Join(dir, fixtureID+".jsonl")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return home, path
}

func summarize(evs []ir.Event) []string {
	out := make([]string, len(evs))
	for i, e := range evs {
		out[i] = fmt.Sprintf("%s|%s|%s|%s|%s|%s|%v", e.Kind, e.Role, e.Text, e.ToolCallID, e.ToolName, e.ArgsJSON, e.IsError)
	}
	return out
}

func TestReadBasic(t *testing.T) {
	_, path := fixtureHome(t)
	s, err := New("unused").Read(path)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"message|user|Fix the failing test in calc.go||||false",
		"thinking||private plan||||false",
		"message|assistant|Let me run the tests.||||false",
		`tool_call|||toolu_1|Bash|{"command":"go test ./..."}|false`,
		"tool_result||FAIL: TestAdd|toolu_1|||true",
		"message|assistant|The Add function subtracts; fixed it.||||false",
		"message|user|Thanks!||||false",
	}
	if got := summarize(s.Events); !reflect.DeepEqual(got, want) {
		t.Fatalf("events:\n got %q\nwant %q", got, want)
	}
	if s.Losses.String() != "ignored:meta=1, ignored:system=1" {
		t.Fatalf("losses = %s", s.Losses)
	}
	if s.Cwd != `D:\work\calc` || s.Model != "claude-test" || s.SourceID != fixtureID {
		t.Fatalf("meta = %q %q %q", s.Cwd, s.Model, s.SourceID)
	}
}

func TestListBasic(t *testing.T) {
	home, _ := fixtureHome(t)
	a := New(home)
	list, err := a.List(adapter.ListFilter{})
	if err != nil || len(list) != 1 {
		t.Fatalf("list = %+v, %v", list, err)
	}
	if list[0].ID != fixtureID || list[0].Title != "Fix the failing test in calc.go" || list[0].Cwd != `D:\work\calc` {
		t.Fatalf("info = %+v", list[0])
	}
	if other, _ := a.List(adapter.ListFilter{Cwd: `D:\elsewhere`}); len(other) != 0 {
		t.Fatalf("cwd filter leaked: %+v", other)
	}
}

func TestWriteRoundTrip(t *testing.T) {
	_, path := fixtureHome(t)
	src, err := New("x").Read(path)
	if err != nil {
		t.Fatal(err)
	}
	dst := New(t.TempDir())
	if err := dst.Preflight(adapter.WriteOptions{}); err != nil {
		t.Fatal(err)
	}
	opt := adapter.WriteOptions{Now: time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC)}
	res, err := dst.Write(src, opt)
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(dst.Home(), "projects", "D--work-calc", res.ID+".jsonl"); res.Path != want {
		t.Fatalf("path = %s, want %s", res.Path, want)
	}
	back, err := dst.Read(res.Path)
	if err != nil {
		t.Fatal(err)
	}
	var wantNoThink []ir.Event
	for _, e := range src.Events {
		if e.Kind != ir.KindThinking {
			wantNoThink = append(wantNoThink, e)
		}
	}
	if !reflect.DeepEqual(summarize(back.Events), summarize(wantNoThink)) {
		t.Fatalf("round trip mismatch:\n got %q\nwant %q", summarize(back.Events), summarize(wantNoThink))
	}
	res2, err := dst.Write(src, opt)
	if err != nil || res2.ID == res.ID {
		t.Fatalf("second write must create a new session: %v %s", err, res2.ID)
	}
}

func TestWriteDryRunWritesNothing(t *testing.T) {
	_, path := fixtureHome(t)
	src, _ := New("x").Read(path)
	dst := New(t.TempDir())
	res, err := dst.Write(src, adapter.WriteOptions{DryRun: true, Now: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(res.Path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("dry run created %s", res.Path)
	}
}

func TestPreflightMissingHome(t *testing.T) {
	err := New(filepath.Join(t.TempDir(), "nope")).Preflight(adapter.WriteOptions{})
	if !errors.Is(err, errs.ErrNotFound) {
		t.Fatalf("err = %v", err)
	}
}

func TestEncodeDir(t *testing.T) {
	cases := map[string]string{`D:\work\calc`: "D--work-calc", `E:\Study\科研`: "E--Study---", `C:\a.b_c`: "C--a-b-c"}
	for in, want := range cases {
		if got := EncodeDir(in); got != want {
			t.Errorf("EncodeDir(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestTaskNotificationIgnored(t *testing.T) {
	data := []byte(`{"type":"user","uuid":"u1","parentUuid":null,"isSidechain":false,"cwd":"D:\\work\\calc","timestamp":"2026-12-01T10:00:00.000Z","message":{"role":"user","content":"<task-notification>background job done</task-notification>"}}
{"type":"user","uuid":"u2","parentUuid":"u1","isSidechain":false,"cwd":"D:\\work\\calc","timestamp":"2026-12-01T10:00:01.000Z","message":{"role":"user","content":"Real prompt"}}
`)
	s, err := parse(data, "notif.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	if len(s.Events) != 1 || s.Events[0].Text != "Real prompt" {
		t.Fatalf("events = %+v", s.Events)
	}
	if s.DisplayTitle() != "Real prompt" || s.Losses["ignored:command"] != 1 {
		t.Fatalf("title=%q losses=%s", s.DisplayTitle(), s.Losses)
	}
}

func TestListFindsMessagesBeyondHeadWindow(t *testing.T) {
	home := t.TempDir()
	dir := filepath.Join(home, "projects", "D--work-calc")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	padLine := fmt.Sprintf(`{"type":"attachment","uuid":"att","payload":"%s"}`+"\n", strings.Repeat("x", 4000))
	for b.Len() < 540<<10 {
		b.WriteString(padLine)
	}
	b.WriteString(`{"type":"user","uuid":"u1","parentUuid":null,"isSidechain":false,"cwd":"D:\\work\\calc","timestamp":"2026-12-01T10:00:00.000Z","message":{"role":"user","content":"Late user message"}}` + "\n")
	b.WriteString(`{"type":"assistant","uuid":"a1","parentUuid":"u1","isSidechain":false,"cwd":"D:\\work\\calc","timestamp":"2026-12-01T10:00:01.000Z","message":{"role":"assistant","model":"claude-test","content":[{"type":"text","text":"Late reply"}]}}` + "\n")
	p := filepath.Join(dir, fixtureID+".jsonl")
	if err := os.WriteFile(p, []byte(b.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	list, err := New(home).List(adapter.ListFilter{})
	if err != nil || len(list) != 1 {
		t.Fatalf("list = %+v, err = %v", list, err)
	}
	if list[0].Empty || list[0].Cwd != `D:\work\calc` || list[0].Title != "Late user message" {
		t.Fatalf("info = %+v", list[0])
	}
}

func TestWriteZeroNowFallsBackToCurrentTime(t *testing.T) {
	s := ir.NewSession("claude", "src")
	s.Cwd = `D:\work\calc`
	s.Add(ir.Event{Kind: ir.KindMessage, Role: ir.RoleUser, Text: "Hello"})
	dst := New(t.TempDir())
	res, err := dst.Write(s, adapter.WriteOptions{})
	if err != nil {
		t.Fatal(err)
	}
	back, err := dst.Read(res.Path)
	if err != nil {
		t.Fatal(err)
	}
	if back.CreatedAt.Year() < 2020 {
		t.Fatalf("CreatedAt = %v, want >= 2020", back.CreatedAt)
	}
}

func TestListSkipsCompactSummaryAndStripsSkillPreamble(t *testing.T) {
	home := t.TempDir()
	dir := filepath.Join(home, "projects", "E--Study---")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	data := []byte(strings.Join([]string{
		`{"type":"user","uuid":"u0","parentUuid":null,"isSidechain":false,"isCompactSummary":true,"cwd":"E:\\Study\\科研","timestamp":"2026-12-01T10:00:00.000Z","message":{"role":"user","content":"This session is being continued from a previous conversation..."}}`,
		`{"type":"user","uuid":"u1","parentUuid":"u0","isSidechain":false,"cwd":"E:\\Study\\科研","timestamp":"2026-12-01T10:00:01.000Z","message":{"role":"user","content":[{"type":"text","text":"<local-command-caveat>ignore</local-command-caveat>"},{"type":"text","text":"Call the ` + "`Skill`" + ` tool with each of these ids before answering this request, in order: \"docx\". Follow the loaded skill instructions.\n\n检查第三章公式"}]}}`,
	}, "\n") + "\n")
	p := filepath.Join(dir, fixtureID+".jsonl")
	if err := os.WriteFile(p, data, 0o600); err != nil {
		t.Fatal(err)
	}
	list, err := New(home).List(adapter.ListFilter{})
	if err != nil || len(list) != 1 || list[0].Title != "检查第三章公式" {
		t.Fatalf("list = %+v, err = %v", list, err)
	}
	s, err := New(home).Read(p)
	if err != nil {
		t.Fatal(err)
	}
	if len(s.Events) != 2 || s.Events[0].Kind != ir.KindCompaction || s.Events[1].Text != "检查第三章公式" || s.DisplayTitle() != "检查第三章公式" {
		t.Fatalf("session = %+v", s.Events)
	}
}
