package codex

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/KozekiUii/agent-session-bridge/internal/adapter"
	"github.com/KozekiUii/agent-session-bridge/internal/errs"
	"github.com/KozekiUii/agent-session-bridge/internal/ir"
	"github.com/KozekiUii/agent-session-bridge/internal/render"
	"github.com/klauspost/compress/zstd"
)

func summarize(evs []ir.Event) []string {
	out := make([]string, len(evs))
	for i, e := range evs {
		out[i] = fmt.Sprintf("%s|%s|%s|%s|%s|%s|%v", e.Kind, e.Role, e.Text, e.ToolCallID, e.ToolName, e.ArgsJSON, e.IsError)
	}
	return out
}

func fixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestReadPaginated(t *testing.T) {
	s, err := parse(fixture(t, "paginated.jsonl"), "paginated.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	shell := render.CallText("shell", "go test ./...") + "\n" + render.ResultText("shell", "FAIL: TestAdd", true)
	mcp := render.CallText("docs.lookup", `{"q":"Add"}`) + "\n" + render.ResultText("docs.lookup", "Add(a,b) returns a+b", false)
	want := []string{
		"message|user|Fix the failing test in calc.go||||false",
		"message|assistant|Let me run the tests.||||false",
		"message|assistant|" + shell + "||||false",
		"message|assistant|" + mcp + "||||false",
		"message|assistant|Fixed.||||false",
	}
	if got := summarize(s.Events); !reflect.DeepEqual(got, want) {
		t.Fatalf("events:\n got %q\nwant %q", got, want)
	}
	if s.Losses.String() != "thinking=1, tool_as_text=2" {
		t.Fatalf("losses = %s", s.Losses)
	}
	if s.SourceID != "01900000-0000-7000-8000-000000000001" || s.Cwd != `D:\work\calc` {
		t.Fatalf("meta = %s %s", s.SourceID, s.Cwd)
	}
}

func TestReadPaginatedRejectsOrdinalGap(t *testing.T) {
	data := bytes.Replace(fixture(t, "paginated.jsonl"), []byte(`"ordinal":5`), []byte(`"ordinal":50`), 1)
	if _, err := parse(data, "gap.jsonl"); !errors.Is(err, errs.ErrUnsupported) {
		t.Fatalf("err = %v, want ErrUnsupported", err)
	}
}

func TestRejectsHistoryBaseAndSubagent(t *testing.T) {
	base := fixture(t, "legacy.jsonl")
	for _, inject := range []string{`"history_base":{"rollout":"x"},`, `"parent_thread_id":"p1",`} {
		data := bytes.Replace(base, []byte(`"cwd":`), []byte(inject+`"cwd":`), 1)
		if _, err := parse(data, "x.jsonl"); !errors.Is(err, errs.ErrUnsupported) {
			t.Errorf("%s: err = %v, want ErrUnsupported", inject, err)
		}
	}
}

func TestReadLegacy(t *testing.T) {
	s, err := parse(fixture(t, "legacy.jsonl"), "legacy.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"message|user|Fix the failing test in calc.go||||false",
		"message|assistant|Let me run the tests.||||false",
		`tool_call|||call_1|shell|{"command":["go","test"]}|false`,
		"tool_result||FAIL: TestAdd|call_1|shell||false",
		`tool_call|||call_2|apply_patch|{"input":"*** Begin Patch"}|false`,
		"tool_result||Done|call_2|apply_patch||false",
		"message|assistant|Fixed.||||false",
	}
	if got := summarize(s.Events); !reflect.DeepEqual(got, want) {
		t.Fatalf("events:\n got %q\nwant %q", got, want)
	}
	if s.Losses.String() != "ignored:injected_context=1, ignored:system=1, thinking=1" {
		t.Fatalf("losses = %s", s.Losses)
	}
}

func home(t *testing.T) string {
	t.Helper()
	h := t.TempDir()
	dir := filepath.Join(h, "sessions", "2026", "12", "01")
	os.MkdirAll(dir, 0o700)
	os.WriteFile(filepath.Join(dir, "rollout-2026-12-01T10-00-00-01900000-0000-7000-8000-000000000001.jsonl"), fixture(t, "paginated.jsonl"), 0o600)
	os.WriteFile(filepath.Join(h, "session_index.jsonl"),
		[]byte(`{"id":"01900000-0000-7000-8000-000000000001","thread_name":"Calc fix","updated_at":"2026-12-01T10:00:06.0000000Z"}`+"\n"), 0o600)
	return h
}

func TestListUsesIndexTitle(t *testing.T) {
	list, err := New(home(t)).List(adapter.ListFilter{Cwd: `D:\work\calc`})
	if err != nil || len(list) != 1 || list[0].Title != "Calc fix" {
		t.Fatalf("list = %+v, %v", list, err)
	}
}

var indexTime = regexp.MustCompile(`"updated_at":"\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d\.\d{7}Z"`)

func TestWriteRoundTripAndIndex(t *testing.T) {
	src, err := parse(fixture(t, "legacy.jsonl"), "legacy.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	h := home(t)
	a := New(h)
	now := time.Date(2026, 12, 4, 9, 0, 0, 0, time.Local)
	res, err := a.Write(src, adapter.WriteOptions{Now: now})
	if err != nil {
		t.Fatal(err)
	}
	wantDir := filepath.Join(h, "sessions", "2026", "12", "04")
	if filepath.Dir(res.Path) != wantDir || !strings.HasSuffix(res.Path, res.ID+".jsonl") {
		t.Fatalf("path = %s", res.Path)
	}
	back, err := a.Read(res.Path)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(summarize(back.Events), summarize(src.Events)) {
		t.Fatalf("round trip mismatch:\n got %q\nwant %q", summarize(back.Events), summarize(src.Events))
	}
	idx, _ := os.ReadFile(filepath.Join(h, "session_index.jsonl"))
	lines := strings.Split(strings.TrimSpace(string(idx)), "\n")
	last := lines[len(lines)-1]
	if len(lines) != 2 || !strings.Contains(last, res.ID) || !indexTime.MatchString(last) {
		t.Fatalf("index = %q", idx)
	}
}

func TestWriteRollsBackWhenIndexFails(t *testing.T) {
	src, _ := parse(fixture(t, "legacy.jsonl"), "legacy.jsonl")
	h := t.TempDir()
	os.MkdirAll(filepath.Join(h, "session_index.jsonl"), 0o700) // a directory: append must fail
	_, err := New(h).Write(src, adapter.WriteOptions{Now: time.Now()})
	if err == nil {
		t.Fatal("expected index failure")
	}
	var found []string
	filepath.WalkDir(filepath.Join(h, "sessions"), func(p string, d os.DirEntry, _ error) error {
		if d != nil && !d.IsDir() {
			found = append(found, p)
		}
		return nil
	})
	if len(found) != 0 {
		t.Fatalf("rollout not rolled back: %v", found)
	}
}

func TestReadPaginatedAdditionalItemsAndInjectedPrefixes(t *testing.T) {
	data := []byte(`{"timestamp":"2026-12-01T10:00:00.000Z","ordinal":0,"type":"session_meta","payload":{"id":"01900000-0000-7000-8000-000000000009","timestamp":"2026-12-01T10:00:00.000Z","cwd":"D:\\work\\calc"}}
{"timestamp":"2026-12-01T10:00:01.000Z","ordinal":1,"type":"event_msg","payload":{"type":"item_completed","item":{"type":"UserMessage","content":[{"type":"text","text":"<turn_aborted>cancelled</turn_aborted>"}]}}}
{"timestamp":"2026-12-01T10:00:02.000Z","ordinal":2,"type":"event_msg","payload":{"type":"item_completed","item":{"type":"UserMessage","content":[{"type":"text","text":"<task-notification>done</task-notification>"}]}}}
{"timestamp":"2026-12-01T10:00:03.000Z","ordinal":3,"type":"event_msg","payload":{"type":"item_completed","item":{"type":"UserMessage","content":[{"type":"text","text":"<send_user_message_question_reply>Option A</send_user_message_question_reply>"}]}}}
{"timestamp":"2026-12-01T10:00:04.000Z","ordinal":4,"type":"event_msg","payload":{"type":"item_completed","item":{"type":"Plan","text":"# Implementation plan"}}}
{"timestamp":"2026-12-01T10:00:05.000Z","ordinal":5,"type":"event_msg","payload":{"type":"item_completed","item":{"type":"FileChange","changes":{"b.go":{"type":"update"},"a.go":{"type":"add"}},"status":"completed","stdout":"Updated 2 files"}}}
{"timestamp":"2026-12-01T10:00:06.000Z","ordinal":6,"type":"event_msg","payload":{"type":"item_completed","item":{"type":"WebSearch","query":"golang zstd"}}}
{"timestamp":"2026-12-01T10:00:07.000Z","ordinal":7,"type":"event_msg","payload":{"type":"item_completed","item":{"type":"DynamicToolCall","tool":"read_terminal","arguments":{},"status":"failed","success":false,"content_items":[{"type":"inputText","text":"no terminal"}]}}}
{"timestamp":"2026-12-01T10:00:08.000Z","ordinal":8,"type":"event_msg","payload":{"type":"item_completed","item":{"type":"ImageView","path":"file:///D:/a.png"}}}
{"timestamp":"2026-12-01T10:00:09.000Z","ordinal":9,"type":"event_msg","payload":{"type":"item_completed","item":{"type":"ContextCompaction"}}}
`)
	s, err := parse(data, "extra.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"message|user|<send_user_message_question_reply>Option A</send_user_message_question_reply>||||false",
		"message|assistant|# Implementation plan||||false",
		"message|assistant|" + render.CallText("file_change", "add a.go, update b.go") + "\n" + render.ResultText("file_change", "Updated 2 files", false) + "||||false",
		"message|assistant|" + render.CallText("web_search", "golang zstd") + "\n" + render.ResultText("web_search", "", false) + "||||false",
		"message|assistant|" + render.CallText("read_terminal", "{}") + "\n" + render.ResultText("read_terminal", "no terminal", true) + "||||false",
	}
	if got := summarize(s.Events); !reflect.DeepEqual(got, want) {
		t.Fatalf("events:\n got %q\nwant %q", got, want)
	}
	wantLoss := "compaction_omitted=1, ignored:injected_context=2, image=1, tool_as_text=3"
	if s.Losses.String() != wantLoss {
		t.Fatalf("losses = %q, want %q", s.Losses.String(), wantLoss)
	}
}

func compressZst(t *testing.T, data []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	w, err := zstd.NewWriter(&buf)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestZstListAndRead(t *testing.T) {
	raw := fixture(t, "paginated.jsonl")
	wantSess, err := parse(raw, "paginated.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	h := t.TempDir()
	dir := filepath.Join(h, "sessions", "2026", "12", "01")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, "rollout-2026-12-01T10-00-00-01900000-0000-7000-8000-000000000001.jsonl.zst")
	if err := os.WriteFile(p, compressZst(t, raw), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(h, "session_index.jsonl"),
		[]byte(`{"id":"01900000-0000-7000-8000-000000000001","thread_name":"Zst fix","updated_at":"2026-12-01T10:00:06.0000000Z"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	a := New(h)
	if got := a.Detect().Sessions; got != 1 {
		t.Fatalf("Detect().Sessions = %d, want 1", got)
	}
	list, err := a.List(adapter.ListFilter{Cwd: `D:\work\calc`})
	if err != nil || len(list) != 1 || list[0].Title != "Zst fix" || list[0].ID != "01900000-0000-7000-8000-000000000001" {
		t.Fatalf("list = %+v, err = %v", list, err)
	}
	gotSess, err := a.Read(p)
	if err != nil {
		t.Fatalf("Read(.jsonl.zst): %v", err)
	}
	if !reflect.DeepEqual(summarize(gotSess.Events), summarize(wantSess.Events)) {
		t.Fatalf("events mismatch:\n got %q\nwant %q", summarize(gotSess.Events), summarize(wantSess.Events))
	}
}

func TestZstRejectsCorruptAndOversized(t *testing.T) {
	dir := t.TempDir()
	corrupt := filepath.Join(dir, "rollout-corrupt.jsonl.zst")
	if err := os.WriteFile(corrupt, []byte("not valid zstd data"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := New(dir).Read(corrupt); !errors.Is(err, errs.ErrUnsupported) {
		t.Fatalf("corrupt err = %v, want ErrUnsupported", err)
	}

	big := filepath.Join(dir, "rollout-big.jsonl.zst")
	if err := os.WriteFile(big, compressZst(t, bytes.Repeat([]byte("a"), 4096)), 0o600); err != nil {
		t.Fatal(err)
	}
	prev := maxZstBytes
	maxZstBytes = 512
	defer func() { maxZstBytes = prev }()
	if _, err := New(dir).Read(big); !errors.Is(err, errs.ErrUnsupported) {
		t.Fatalf("oversized err = %v, want ErrUnsupported", err)
	}
}

func TestReadReasoningWithText(t *testing.T) {
	pag := []byte(strings.Join([]string{
		`{"timestamp":"2026-12-01T10:00:00.000Z","ordinal":0,"type":"session_meta","payload":{"id":"01900000-0000-7000-8000-000000000010","timestamp":"2026-12-01T10:00:00.000Z","cwd":"D:\\work\\calc"}}`,
		`{"timestamp":"2026-12-01T10:00:01.000Z","ordinal":1,"type":"event_msg","payload":{"type":"item_completed","item":{"type":"UserMessage","content":[{"type":"text","text":"Hi"}]}}}`,
		`{"timestamp":"2026-12-01T10:00:02.000Z","ordinal":2,"type":"event_msg","payload":{"type":"item_completed","item":{"type":"Reasoning","summary_text":["Step 1: analyze","Step 2: respond"]}}}`,
		`{"timestamp":"2026-12-01T10:00:03.000Z","ordinal":3,"type":"event_msg","payload":{"type":"item_completed","item":{"type":"AgentMessage","content":[{"type":"text","text":"Hello"}]}}}`,
	}, "\n") + "\n")
	s, err := parse(pag, "pag-reason.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	if len(s.Events) != 3 || s.Events[1].Kind != ir.KindThinking || s.Events[1].Text != "Step 1: analyze\n\nStep 2: respond" {
		t.Fatalf("paginated events = %+v", s.Events)
	}

	leg := []byte(strings.Join([]string{
		`{"timestamp":"2026-12-01T10:00:00.000Z","type":"session_meta","payload":{"id":"01900000-0000-7000-8000-000000000011","timestamp":"2026-12-01T10:00:00.000Z","cwd":"D:\\work\\calc"}}`,
		`{"timestamp":"2026-12-01T10:00:01.000Z","type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"Hi"}]}}`,
		`{"timestamp":"2026-12-01T10:00:02.000Z","type":"response_item","payload":{"type":"reasoning","summary":[{"type":"summary_text","text":"Legacy thought"}]}}`,
		`{"timestamp":"2026-12-01T10:00:03.000Z","type":"response_item","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"Hello"}]}}`,
	}, "\n") + "\n")
	s2, err := parse(leg, "leg-reason.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	if len(s2.Events) != 3 || s2.Events[1].Kind != ir.KindThinking || s2.Events[1].Text != "Legacy thought" {
		t.Fatalf("legacy events = %+v", s2.Events)
	}
}
