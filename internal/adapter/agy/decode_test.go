package agy

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/KozekiUii/agent-session-bridge/internal/errs"
	"github.com/KozekiUii/agent-session-bridge/internal/ir"
	"github.com/KozekiUii/agent-session-bridge/internal/pbwire"
)

func TestFileURIToPath(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{`file:///d%3A/Workspace/AGY/%E4%BC%9A%E8%AF%9D`, `d:\Workspace\AGY\会话`},
		{`file:///C:/Users/Komoribi/proj`, `C:\Users\Komoribi\proj`},
		{`file:///C:/`, `C:\`},
		{`file:///home/u/proj`, `/home/u/proj`},
		{`file://fileserver/share/repo`, `\\fileserver\share\repo`},
		{`https://example.com/repo`, ``},
		{`vscode-remote://wsl+ubuntu/home/u`, ``},
		{`not-a-uri`, ``},
		{`file:///%ZZ`, ``},
		{``, ``},
	}
	for _, c := range cases {
		if got := FileURIToPath(c.in); got != c.want {
			t.Errorf("FileURIToPath(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestParseWorkspaceURIs(t *testing.T) {
	raw := `["vscode-remote://ssh/foo","file:///d%3A/Workspace/AGY/%E4%BC%9A%E8%AF%9D"]`
	if got := ParseWorkspaceURIs(raw); got != `d:\Workspace\AGY\会话` {
		t.Fatalf("got %q", got)
	}
	if got := ParseWorkspaceURIs("not json"); got != "" {
		t.Fatalf("invalid json got %q", got)
	}
}

func TestPathToFileURIRoundTrip(t *testing.T) {
	cases := []struct {
		in      string
		wantURI string
		wantOut string
	}{
		{`D:\work\calc`, `file:///D:/work/calc`, `D:\work\calc`},
		{`d:\Workspace\AGY\会话迁移项目`, `file:///d:/Workspace/AGY/%E4%BC%9A%E8%AF%9D%E8%BF%81%E7%A7%BB%E9%A1%B9%E7%9B%AE`, `d:\Workspace\AGY\会话迁移项目`},
		{`C:\my project\foo #1`, `file:///C:/my%20project/foo%20%231`, `C:\my project\foo #1`},
		{`C:\`, `file:///C:/`, `C:\`},
		{`C:\\`, `file:///C:/`, `C:\`},
		{`\\?\D:\work\calc`, `file:///D:/work/calc`, `D:\work\calc`},
		{`\\?\UNC\fileserver\share\repo`, `file://fileserver/share/repo`, `\\fileserver\share\repo`},
		{`\\fileserver\share\repo`, `file://fileserver/share/repo`, `\\fileserver\share\repo`},
		{`/home/u/proj`, `file:///home/u/proj`, `/home/u/proj`},
		{`///`, `file:///`, `/`},
	}
	for _, c := range cases {
		uri := PathToFileURI(c.in)
		if uri != c.wantURI {
			t.Errorf("PathToFileURI(%q) = %q, want %q", c.in, uri, c.wantURI)
		}
		if back := FileURIToPath(uri); back != c.wantOut {
			t.Errorf("round-trip FileURIToPath(%q) = %q, want %q", uri, back, c.wantOut)
		}
	}
	for _, bad := range []string{"", "relative/path", `C:work\calc`, `\\`} {
		if got := PathToFileURI(bad); got != "" {
			t.Errorf("PathToFileURI(%q) = %q, want empty", bad, got)
		}
	}
}

func TestDesktopFileURIAndRawWorkspaceURI(t *testing.T) {
	cases := []struct {
		in      string
		wantURI string
		wantRaw string
	}{
		{`E:\Study\科研`, `file:///e%3A/Study/%E7%A7%91%E7%A0%94`, `file:///e:/Study/%E7%A7%91%E7%A0%94`},
		{`D:\Workspace\AGY`, `file:///d%3A/Workspace/AGY`, `file:///d:/Workspace/AGY`},
		{`C:\`, `file:///c%3A/`, `file:///c:/`},
		{`/home/u/proj`, `file:///home/u/proj`, `file:///home/u/proj`},
	}
	for _, c := range cases {
		gotURI := DesktopFileURI(c.in)
		if gotURI != c.wantURI {
			t.Errorf("DesktopFileURI(%q) = %q, want %q", c.in, gotURI, c.wantURI)
		}
		gotRaw := RawWorkspaceURI(c.in)
		if gotRaw != c.wantRaw {
			t.Errorf("RawWorkspaceURI(%q) = %q, want %q", c.in, gotRaw, c.wantRaw)
		}
		if back := FileURIToPath(gotURI); !strings.EqualFold(back, c.in) {
			t.Errorf("round-trip FileURIToPath(%q) = %q, want %q", gotURI, back, c.in)
		}
	}
}

func buildStepPayload(stepType, status int, ts time.Time, linkedCall []byte, bodyField uint32, body []byte) []byte {
	var meta []byte
	meta = pbwire.AppendTimestamp(meta, 1, ts)
	if len(linkedCall) > 0 {
		meta = pbwire.AppendMessage(meta, 4, linkedCall)
	}
	var p []byte
	p = pbwire.AppendVarint(p, 1, uint64(stepType))
	p = pbwire.AppendVarint(p, 4, uint64(status))
	p = pbwire.AppendMessage(p, 5, meta)
	if bodyField > 0 && len(body) > 0 {
		p = pbwire.AppendMessage(p, bodyField, body)
	}
	return p
}

func buildToolCall(id, name, args string) []byte {
	var tc []byte
	tc = pbwire.AppendString(tc, 1, id)
	tc = pbwire.AppendString(tc, 2, name)
	if args != "" {
		tc = pbwire.AppendString(tc, 3, args)
	}
	return tc
}

func TestDecodeStepsFullTrajectory(t *testing.T) {
	t0 := time.Date(2026, 12, 4, 3, 0, 0, 0, time.UTC)
	t1 := t0.Add(2 * time.Second)
	t2 := t0.Add(4 * time.Second)
	t3 := t0.Add(6 * time.Second)
	t4 := t0.Add(8 * time.Second)

	var mainBlob []byte
	mainBlob = pbwire.AppendTimestamp(mainBlob, 2, t0)
	mainBlob = pbwire.AppendString(mainBlob, 7, `file:///d%3A/Workspace/AGY/%E4%BC%9A%E8%AF%9D`)

	// Step 0: UserInput (14) using f19.f2
	var s14 []byte
	s14 = pbwire.AppendString(s14, 2, "Fix the parser bug")

	// Step 1: PlannerResponse (15) with private thinking + assistant text + 2 tool calls
	const secretThought = "TOP_SECRET_CHAIN_OF_THOUGHT_DO_NOT_LEAK"
	tc1 := buildToolCall("call_1", "run_command", `{"cmd":"go test"}`)
	tc2 := buildToolCall("call_2", "read_file", "") // empty args -> "{}"
	var s15 []byte
	s15 = pbwire.AppendString(s15, 1, "Running tests now.")
	s15 = pbwire.AppendString(s15, 3, secretThought)
	s15 = pbwire.AppendMessage(s15, 7, tc1)
	s15 = pbwire.AppendMessage(s15, 7, tc2)

	// Step 2: GenericTool (132) ok result for call_1
	var res1Inner []byte
	res1Inner = pbwire.AppendString(res1Inner, 1, "PASS ok")
	var s132ok []byte
	s132ok = pbwire.AppendMessage(s132ok, 2, res1Inner)

	// Step 3: GenericTool (132) error result (status=7) for call_2 (linked via row.Metadata fallback)
	var res2Inner []byte
	res2Inner = pbwire.AppendString(res2Inner, 1, "permission denied")
	var s132err []byte
	s132err = pbwire.AppendMessage(s132err, 2, res2Inner)
	var row3Meta []byte
	row3Meta = pbwire.AppendTimestamp(row3Meta, 1, t3)
	row3Meta = pbwire.AppendMessage(row3Meta, 4, tc2)

	// Step 4: opaque step type 101
	var s101 []byte
	s101 = pbwire.AppendString(s101, 1, "internal checkpoint")

	// Step 5: unlinked step 132 (missing metadata f4)
	var s132unlinked []byte
	s132unlinked = pbwire.AppendMessage(s132unlinked, 2, res1Inner)

	rows := []StepRow{
		{Idx: 0, StepType: 14, Status: 3, StepFormat: 0, Payload: buildStepPayload(14, 3, t0, nil, 19, s14)},
		{Idx: 1, StepType: 15, Status: 3, StepFormat: 0, Payload: buildStepPayload(15, 3, t1, nil, 20, s15)},
		{Idx: 2, StepType: 132, Status: 3, StepFormat: 0, Payload: buildStepPayload(132, 3, t2, tc1, 140, s132ok)},
		{Idx: 3, StepType: 132, Status: 7, StepFormat: 0, Payload: buildStepPayload(132, 7, t3, nil, 140, s132err), Metadata: row3Meta},
		{Idx: 4, StepType: 101, Status: 3, StepFormat: 0, Payload: buildStepPayload(101, 3, t4, nil, 100, s101)},
		{Idx: 5, StepType: 132, Status: 3, StepFormat: 0, Payload: buildStepPayload(132, 3, t4, nil, 140, s132unlinked)},
	}

	s, err := DecodeSteps("agy-desktop", "conv-1", TrajMeta{TrajectoryType: 4, Source: 1, MainBlob: mainBlob}, rows)
	if err != nil {
		t.Fatalf("DecodeSteps failed: %v", err)
	}
	if s.Cwd != `d:\Workspace\AGY\会话` {
		t.Fatalf("cwd = %q", s.Cwd)
	}
	if !s.CreatedAt.Equal(t0) {
		t.Fatalf("created = %v, want %v", s.CreatedAt, t0)
	}
	if len(s.Events) != 7 {
		t.Fatalf("events count = %d, want 7: %+v", len(s.Events), s.Events)
	}
	if s.Events[0].Kind != ir.KindMessage || s.Events[0].Role != ir.RoleUser || s.Events[0].Text != "Fix the parser bug" {
		t.Fatalf("e0 = %+v", s.Events[0])
	}
	if s.Events[1].Kind != ir.KindThinking || s.Events[1].Text != secretThought {
		t.Fatalf("e1 = %+v", s.Events[1])
	}
	if s.Events[2].Kind != ir.KindMessage || s.Events[2].Role != ir.RoleAssistant || s.Events[2].Text != "Running tests now." {
		t.Fatalf("e2 = %+v", s.Events[2])
	}
	if s.Events[3].Kind != ir.KindToolCall || s.Events[3].ToolCallID != "call_1" || s.Events[3].ToolName != "run_command" || s.Events[3].ArgsJSON != `{"cmd":"go test"}` {
		t.Fatalf("e3 = %+v", s.Events[3])
	}
	if s.Events[4].Kind != ir.KindToolCall || s.Events[4].ToolCallID != "call_2" || s.Events[4].ArgsJSON != `{}` {
		t.Fatalf("e4 = %+v", s.Events[4])
	}
	if s.Events[5].Kind != ir.KindToolResult || s.Events[5].ToolCallID != "call_1" || s.Events[5].Text != "PASS ok" || s.Events[5].IsError {
		t.Fatalf("e5 = %+v", s.Events[5])
	}
	if s.Events[6].Kind != ir.KindToolResult || s.Events[6].ToolCallID != "call_2" || s.Events[6].Text != "permission denied" || !s.Events[6].IsError {
		t.Fatalf("e6 = %+v", s.Events[6])
	}
	if s.Losses["opaque:agy-step-101"] != 1 || s.Losses["opaque:agy-step-132-unlinked"] != 1 {
		t.Fatalf("losses = %s", s.Losses)
	}
}

func TestDecodeStepsFallbacks(t *testing.T) {
	t0 := time.Date(2026, 12, 4, 3, 0, 0, 0, time.UTC)
	// MainBlob using f1.f1 fallback
	var f1 []byte
	f1 = pbwire.AppendString(f1, 1, `file:///C:/work/demo`)
	var mainBlob []byte
	mainBlob = pbwire.AppendMessage(mainBlob, 1, f1)

	// Step 14 using f19.f3.f1 fallback
	var item []byte
	item = pbwire.AppendString(item, 1, "Fallback user text")
	var s14 []byte
	s14 = pbwire.AppendMessage(s14, 3, item)

	// Step 15 using f20.f8 fallback + f20.f14 thinking signature
	var s15 []byte
	s15 = pbwire.AppendString(s15, 8, "Fallback assistant text")
	s15 = pbwire.AppendBytes(s15, 14, []byte("opaque-sig"))

	rows := []StepRow{
		{Idx: 0, StepType: 14, Status: 3, Payload: buildStepPayload(14, 3, t0, nil, 19, s14)},
		{Idx: 1, StepType: 15, Status: 3, Payload: buildStepPayload(15, 3, t0, nil, 20, s15)},
	}
	s, err := DecodeSteps("agy-cli", "conv-2", TrajMeta{TrajectoryType: 4, Source: 17, MainBlob: mainBlob}, rows)
	if err != nil {
		t.Fatalf("DecodeSteps: %v", err)
	}
	if s.Cwd != `C:\work\demo` {
		t.Fatalf("cwd = %q", s.Cwd)
	}
	if len(s.Events) != 2 || s.Events[0].Text != "Fallback user text" || s.Events[1].Text != "Fallback assistant text" {
		t.Fatalf("events = %+v", s.Events)
	}
	if s.Losses["thinking"] != 1 {
		t.Fatalf("losses = %s", s.Losses)
	}
}

func TestDecodeStepsRejectsInconsistentRows(t *testing.T) {
	t0 := time.Date(2026, 12, 4, 3, 0, 0, 0, time.UTC)
	valid := buildStepPayload(14, 3, t0, nil, 19, pbwire.AppendString(nil, 2, "hi"))

	cases := []struct {
		name string
		rows []StepRow
	}{
		{"idx gap", []StepRow{{Idx: 1, StepType: 14, Status: 3, Payload: valid}}},
		{"step_format nonzero", []StepRow{{Idx: 0, StepType: 14, Status: 3, StepFormat: 1, Payload: valid}}},
		{"step_type mismatch", []StepRow{{Idx: 0, StepType: 15, Status: 3, Payload: valid}}},
		{"status mismatch", []StepRow{{Idx: 0, StepType: 14, Status: 7, Payload: valid}}},
		{"non-varint f1 with zero step_type", []StepRow{{Idx: 0, StepType: 0, Status: 0, Payload: pbwire.AppendString(nil, 1, "bad")}}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if _, err := DecodeSteps("agy-desktop", "bad", TrajMeta{}, c.rows); !errors.Is(err, errs.ErrUnsupported) {
				t.Fatalf("err = %v, want ErrUnsupported", err)
			}
		})
	}
}

func TestDecodeStepsInitializesUpdatedAtFromMainBlob(t *testing.T) {
	t0 := time.Date(2026, 12, 4, 3, 0, 0, 0, time.UTC)
	mainBlob := pbwire.AppendTimestamp(nil, 2, t0)
	rows := []StepRow{
		{Idx: 0, StepType: 14, Status: 3, Payload: buildStepPayload(14, 3, time.Time{}, nil, 19, pbwire.AppendString(nil, 2, "hi"))},
	}
	s, err := DecodeSteps("agy-desktop", "c", TrajMeta{MainBlob: mainBlob}, rows)
	if err != nil {
		t.Fatal(err)
	}
	if !s.CreatedAt.Equal(t0) || !s.UpdatedAt.Equal(t0) {
		t.Fatalf("CreatedAt=%v UpdatedAt=%v, want %v", s.CreatedAt, s.UpdatedAt, t0)
	}
}
