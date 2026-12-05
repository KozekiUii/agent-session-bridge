package pi

import (
	"bytes"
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

func summarize(evs []ir.Event) []string {
	out := make([]string, len(evs))
	for i, e := range evs {
		out[i] = fmt.Sprintf("%s|%s|%s|%s|%s|%s|%v", e.Kind, e.Role, e.Text, e.ToolCallID, e.ToolName, e.ArgsJSON, e.IsError)
	}
	return out
}

func fixture(t *testing.T) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "basic.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestReadBasic(t *testing.T) {
	s, err := parse(fixture(t), "basic.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"message|user|Fix the failing test in calc.go||||false",
		"thinking||plan||||false",
		"message|assistant|Let me run the tests.||||false",
		`tool_call|||call_1|bash|{"command":"go test ./..."}|false`,
		"tool_result||FAIL: TestAdd|call_1|bash||true",
		"message|assistant|Fixed.||||false",
	}
	if got := summarize(s.Events); !reflect.DeepEqual(got, want) {
		t.Fatalf("events:\n got %q\nwant %q", got, want)
	}
	if s.Title != "Calc fix" || s.Model != "model-x" || s.Cwd != `D:\work\calc` {
		t.Fatalf("meta = %q %q %q", s.Title, s.Model, s.Cwd)
	}
	if s.Losses.String() != "ignored:model_change=1, ignored:session_info=1, ignored:system=1" {
		t.Fatalf("losses = %s", s.Losses)
	}
}

func TestRejectsOtherVersion(t *testing.T) {
	data := bytes.Replace(fixture(t), []byte(`"version":3`), []byte(`"version":2`), 1)
	if _, err := parse(data, "v2.jsonl"); !errors.Is(err, errs.ErrUnsupported) {
		t.Fatalf("err = %v", err)
	}
}

func TestEncodeDir(t *testing.T) {
	cases := map[string]string{
		`C:\Users\Komoribi\.orca\bots\bot-2`: "--C--Users-Komoribi-.orca-bots-bot-2--",
		`E:\Study\科研`:                        "--E--Study-科研--",
	}
	for in, want := range cases {
		if got := EncodeDir(in); got != want {
			t.Errorf("EncodeDir(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestListSkipsBridgeDirs(t *testing.T) {
	h := t.TempDir()
	for _, d := range []string{"--D--work-calc--", "__pi-desktop-usage-bridge__"} {
		os.MkdirAll(filepath.Join(h, "sessions", d), 0o700)
		os.WriteFile(filepath.Join(h, "sessions", d, "2026-12-01T10-00-00-000Z_x.jsonl"), fixture(t), 0o600)
	}
	list, err := New(h).List(adapter.ListFilter{})
	if err != nil || len(list) != 1 || list[0].Title != "Calc fix" || list[0].ID != "01900000-0000-7000-8000-0000000000aa" {
		t.Fatalf("list = %+v, %v", list, err)
	}
}

func TestWriteRoundTrip(t *testing.T) {
	src, err := parse(fixture(t), "basic.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	a := New(t.TempDir())
	res, err := a.Write(src, adapter.WriteOptions{Now: time.Date(2026, 12, 4, 1, 2, 3, 4e6, time.UTC)})
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Base(filepath.Dir(res.Path)) != "--D--work-calc--" ||
		!strings.HasPrefix(filepath.Base(res.Path), "2026-12-04T01-02-03-004Z_"+res.ID) {
		t.Fatalf("path = %s", res.Path)
	}
	back, err := a.Read(res.Path)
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
	if back.Title != "Calc fix" {
		t.Fatalf("title = %q", back.Title)
	}
}

func TestReadAndListFilterInjectedSystemAndSkillPreamble(t *testing.T) {
	data := []byte(strings.Join([]string{
		`{"type":"session","version":3,"id":"01900000-0000-7000-8000-0000000000bb","timestamp":"2026-12-01T10:00:00.000Z","cwd":"E:\\Study\\科研"}`,
		`{"type":"session_info","id":"s0","parentId":null,"timestamp":"2026-12-01T10:00:00.100Z","name":"Call the ` + "`Skill`" + ` tool with each of these ids before answering this request, in order: \"academic-paper\". Follow the loaded skill instructions."}`,
		`{"type":"message","id":"m1","parentId":"s0","timestamp":"2026-12-01T10:00:01.000Z","message":{"role":"assistant","content":[{"type":"text","text":"<skills_instructions>\n## Skills\n..."}]}}`,
		`{"type":"message","id":"m2","parentId":"m1","timestamp":"2026-12-01T10:00:01.100Z","message":{"role":"assistant","content":[{"type":"text","text":"<tools>\nRemoved deferred tool namespaces"}]}}`,
		`{"type":"message","id":"m3","parentId":"m2","timestamp":"2026-12-01T10:00:01.200Z","message":{"role":"assistant","content":[{"type":"text","text":"<codex_apps_client_time_context><timezone>Asia/Shanghai</timezone>"}]}}`,
		`{"type":"message","id":"m4","parentId":"m3","timestamp":"2026-12-01T10:00:02.000Z","message":{"role":"user","content":[{"type":"text","text":"<codex_apps_client_time_context><timezone>Asia/Shanghai</timezone>"},{"type":"text","text":"Call the ` + "`Skill`" + ` tool with each of these ids before answering this request, in order: \"academic-paper\". Follow the loaded skill instructions.\n\n先使用这个skill对现在的文章进行润色"}]}}`,
		`{"type":"message","id":"m5","parentId":"m4","timestamp":"2026-12-01T10:00:03.000Z","message":{"role":"assistant","content":[{"type":"thinking","thinking":"Inspecting thesis draft first."},{"type":"text","text":"# AGENTS.md\n\n这是我为你起草的项目规则。"}]}}`,
	}, "\n") + "\n")

	s, err := parse(data, "injected.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"message|user|先使用这个skill对现在的文章进行润色||||false",
		"thinking||Inspecting thesis draft first.||||false",
		"message|assistant|# AGENTS.md\n\n这是我为你起草的项目规则。||||false",
	}
	if got := summarize(s.Events); !reflect.DeepEqual(got, want) {
		t.Fatalf("events:\n got %q\nwant %q", got, want)
	}
	if s.DisplayTitle() != "先使用这个skill对现在的文章进行润色" {
		t.Fatalf("DisplayTitle = %q", s.DisplayTitle())
	}
	if s.Losses["ignored:injected_context"] != 5 {
		t.Fatalf("losses = %s", s.Losses)
	}

	h := t.TempDir()
	dir := filepath.Join(h, "sessions", EncodeDir(`E:\Study\科研`))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "2026-12-01T10-00-00-000Z_01900000-0000-7000-8000-0000000000bb.jsonl"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	list, err := New(h).List(adapter.ListFilter{})
	if err != nil || len(list) != 1 || list[0].Title != "先使用这个skill对现在的文章进行润色" {
		t.Fatalf("list = %+v, err = %v", list, err)
	}
}
