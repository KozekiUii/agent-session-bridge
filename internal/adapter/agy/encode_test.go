package agy

import (
	"bytes"
	"errors"
	"testing"
	"time"

	"github.com/KozekiUii/agent-session-bridge/internal/errs"
	"github.com/KozekiUii/agent-session-bridge/internal/ir"
	"github.com/KozekiUii/agent-session-bridge/internal/pbwire"
)

func TestEncodeSessionRoundTrip(t *testing.T) {
	t0 := time.Date(2026, 12, 4, 5, 0, 0, 0, time.UTC)
	s := ir.NewSession(NameCLI, "src-1")
	s.Cwd = `D:\Workspace\AGY\会话迁移项目`
	s.Title = "Fix parser"
	s.Add(ir.Event{Kind: ir.KindMessage, Role: ir.RoleUser, Text: "Fix the parser bug", Time: t0})
	s.Add(ir.Event{Kind: ir.KindMessage, Role: ir.RoleAssistant, Text: "Running tests now.", Time: t0.Add(time.Second)})
	s.Add(ir.Event{Kind: ir.KindToolCall, ToolCallID: "call_1", ToolName: "run_command", ArgsJSON: `{"cmd":"go test ./...","cwd":"D:\\work"}`, Time: t0.Add(2 * time.Second)})
	s.Add(ir.Event{Kind: ir.KindToolCall, ToolCallID: "call_2", ToolName: "read_file", ArgsJSON: "", Time: t0.Add(3 * time.Second)})
	s.Add(ir.Event{Kind: ir.KindToolResult, ToolCallID: "call_1", ToolName: "run_command", Text: "PASS ok", IsError: false, Time: t0.Add(4 * time.Second)})
	s.Add(ir.Event{Kind: ir.KindToolResult, ToolCallID: "call_2", ToolName: "read_file", Text: "not found", IsError: true, Time: t0.Add(5 * time.Second)})
	s.Add(ir.Event{Kind: ir.KindMessage, Role: ir.RoleAssistant, Text: "All fixed.", Time: t0.Add(6 * time.Second)})
	s.Finish()

	convID := "11111111-1111-4111-8111-111111111111"
	trajID := "22222222-2222-4222-8222-222222222222"
	enc, err := EncodeSession(s, CLIVariant, convID, trajID, s.Cwd, "default-cli-project", t0)
	if err != nil {
		t.Fatalf("EncodeSession: %v", err)
	}
	// User(0), Assistant+2ToolCalls(1), ToolRes1(2), ToolRes2(3), Assistant(4) => 5 steps.
	if len(enc.Steps) != 5 {
		t.Fatalf("steps len = %d, want 5", len(enc.Steps))
	}
	if enc.LastUserStepIndex != 0 || enc.Title != "Fix parser" || enc.Preview != "Fix the parser bug" {
		t.Fatalf("meta = idx:%d title:%q preview:%q", enc.LastUserStepIndex, enc.Title, enc.Preview)
	}

	// Verify step 15 has message ID f20.f6 and step.Metadata == payload f5.
	s1Fields, err := pbwire.Decode(enc.Steps[1].Payload)
	if err != nil {
		t.Fatal(err)
	}
	f5, ok := pbwire.FirstBytes(s1Fields, 5)
	if !ok || !bytes.Equal(f5, enc.Steps[1].Metadata) {
		t.Fatal("step 15 metadata column must match payload f5 verbatim")
	}
	f20Raw, _ := pbwire.FirstBytes(s1Fields, 20)
	f20, _ := pbwire.Decode(f20Raw)
	if msgID, ok := pbwire.FirstString(f20, 6); !ok || msgID == "" {
		t.Fatalf("step 15 missing f20.f6 message ID")
	}

	// Verify step 132 embeds full ToolCall in metadata f4 and arg map in f140.f1.
	s2Fields, err := pbwire.Decode(enc.Steps[2].Payload)
	if err != nil {
		t.Fatal(err)
	}
	s2Meta, _ := pbwire.Decode(enc.Steps[2].Metadata)
	tcRaw, ok := pbwire.FirstBytes(s2Meta, 4)
	if !ok || len(tcRaw) == 0 {
		t.Fatal("step 132 metadata missing full embedded ToolCall f4")
	}
	tcID, tcName, tcArgs, err := decodeToolCall(tcRaw)
	if err != nil || tcID != "call_1" || tcName != "run_command" || tcArgs != `{"cmd":"go test ./...","cwd":"D:\\work"}` {
		t.Fatalf("embedded tool call = %q %q %q (%v)", tcID, tcName, tcArgs, err)
	}
	f140Raw, _ := pbwire.FirstBytes(s2Fields, 140)
	f140, _ := pbwire.Decode(f140Raw)
	if entries := pbwire.AllBytes(f140, 1); len(entries) != 2 {
		t.Fatalf("step 132 f140 arg entries = %d, want 2", len(entries))
	}

	// Round-trip through DecodeSteps!
	rows := make([]StepRow, len(enc.Steps))
	for i, st := range enc.Steps {
		rows[i] = StepRow{
			Idx:        st.Idx,
			StepType:   st.StepType,
			Status:     st.Status,
			StepFormat: 0,
			Payload:    st.Payload,
			Metadata:   st.Metadata,
		}
	}
	back, err := DecodeSteps(NameCLI, convID, TrajMeta{TrajectoryType: 4, Source: CLIVariant.Source, MainBlob: enc.MainBlob}, rows)
	if err != nil {
		t.Fatalf("DecodeSteps round-trip: %v", err)
	}
	if back.Cwd != s.Cwd {
		t.Fatalf("cwd = %q, want %q", back.Cwd, s.Cwd)
	}
	if len(back.Events) != len(s.Events) {
		t.Fatalf("events len = %d, want %d: %+v", len(back.Events), len(s.Events), back.Events)
	}
	for i := range s.Events {
		wantArgs := s.Events[i].ArgsJSON
		if s.Events[i].Kind == ir.KindToolCall && wantArgs == "" {
			wantArgs = "{}"
		}
		got := back.Events[i]
		if got.Kind != s.Events[i].Kind || got.Role != s.Events[i].Role || got.Text != s.Events[i].Text ||
			got.ToolCallID != s.Events[i].ToolCallID || got.ToolName != s.Events[i].ToolName ||
			got.ArgsJSON != wantArgs || got.IsError != s.Events[i].IsError {
			t.Fatalf("event %d mismatch:\n got %+v\nwant %+v", i, got, s.Events[i])
		}
	}

	// Verify RawSummary structure.
	sumFields, err := pbwire.Decode(enc.RawSummary)
	if err != nil {
		t.Fatalf("Decode RawSummary: %v", err)
	}
	if title, ok := pbwire.FirstString(sumFields, 1); !ok || title != "Fix parser" {
		t.Fatalf("summary title = %q", title)
	}
	if cnt, ok := pbwire.FirstVarint(sumFields, 2); !ok || cnt != 5 {
		t.Fatalf("summary step_count = %d", cnt)
	}
	if status, ok := pbwire.FirstVarint(sumFields, 5); !ok || status != 1 {
		t.Fatalf("summary status = %d", status)
	}
	if tt, ok := pbwire.FirstVarint(sumFields, 22); !ok || tt != 4 {
		t.Fatalf("summary traj_type = %d", tt)
	}
}

func TestAppendSummaryProtoEntryPreservesUnknownFields(t *testing.T) {
	// Simulate agyhub_summaries_proto.pb with an existing f1 map entry AND an unknown outer f2 field.
	var existing []byte
	ent1 := pbwire.AppendBytes(pbwire.AppendString(nil, 1, "existing-conv-1"), 2, pbwire.AppendString(nil, 1, "Old title"))
	existing = pbwire.AppendMessage(existing, 1, ent1)
	existing = pbwire.AppendBytes(existing, 2, []byte("opaque-desktop-outer-field-f2"))

	newSummary := pbwire.AppendString(nil, 1, "New migrated title")
	updated, err := AppendSummaryProtoEntry(existing, "new-conv-2", newSummary)
	if err != nil {
		t.Fatalf("AppendSummaryProtoEntry: %v", err)
	}
	if !bytes.HasPrefix(updated, existing) {
		t.Fatal("existing bytes (including unknown outer fields) were not preserved verbatim")
	}

	fields, err := pbwire.Decode(updated)
	if err != nil {
		t.Fatalf("Decode updated proto: %v", err)
	}
	entries := pbwire.AllBytes(fields, 1)
	if len(entries) != 2 {
		t.Fatalf("map entries = %d, want 2", len(entries))
	}
	ent2Fields, err := pbwire.Decode(entries[1])
	if err != nil {
		t.Fatal(err)
	}
	if k, _ := pbwire.FirstString(ent2Fields, 1); k != "new-conv-2" {
		t.Fatalf("new entry key = %q", k)
	}
	if v, _ := pbwire.FirstBytes(ent2Fields, 2); !bytes.Equal(v, newSummary) {
		t.Fatalf("new entry value mismatch")
	}
	if f2, ok := pbwire.FirstBytes(fields, 2); !ok || string(f2) != "opaque-desktop-outer-field-f2" {
		t.Fatalf("unknown f2 lost: %q %v", f2, ok)
	}

	// Duplicate ID must return ErrExists.
	if _, err := AppendSummaryProtoEntry(updated, "new-conv-2", newSummary); !errors.Is(err, errs.ErrExists) {
		t.Fatalf("duplicate err = %v, want ErrExists", err)
	}
	// Corrupt existing bytes must return ErrUnsupported.
	if _, err := AppendSummaryProtoEntry([]byte{0x00, 0x01}, "c3", newSummary); !errors.Is(err, errs.ErrUnsupported) {
		t.Fatalf("corrupt err = %v, want ErrUnsupported", err)
	}
	// Wrong wire type on field 1 must return ErrUnsupported.
	if _, err := AppendSummaryProtoEntry(pbwire.AppendVarint(nil, 1, 99), "c4", newSummary); !errors.Is(err, errs.ErrUnsupported) {
		t.Fatalf("wrong wire type on f1 err = %v, want ErrUnsupported", err)
	}
}
