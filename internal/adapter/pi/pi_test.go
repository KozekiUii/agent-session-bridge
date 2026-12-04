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
	if s.Losses.String() != "ignored:model_change=1, ignored:session_info=1, ignored:system=1, thinking=1" {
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
	if !reflect.DeepEqual(summarize(back.Events), summarize(src.Events)) {
		t.Fatalf("round trip mismatch:\n got %q\nwant %q", summarize(back.Events), summarize(src.Events))
	}
	if back.Title != "Calc fix" {
		t.Fatalf("title = %q", back.Title)
	}
}
