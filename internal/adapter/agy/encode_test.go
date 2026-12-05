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
	s.Title = ""
	s.Add(ir.Event{Kind: ir.KindCompaction, Text: "Earlier summary of repo setup", Time: t0})
	s.Add(ir.Event{Kind: ir.KindMessage, Role: ir.RoleUser, Text: "Fix the parser bug", Time: t0.Add(time.Second)})
	s.Add(ir.Event{Kind: ir.KindThinking, Text: "Check test failures first.", Time: t0.Add(2 * time.Second)})
	s.Add(ir.Event{Kind: ir.KindMessage, Role: ir.RoleAssistant, Text: "Running tests now.", Time: t0.Add(2 * time.Second)})
	s.Add(ir.Event{Kind: ir.KindToolCall, ToolCallID: "call_1", ToolName: "run_command", ArgsJSON: `{"cmd":"go test ./...","cwd":"D:\\work"}`, Time: t0.Add(3 * time.Second)})
	s.Add(ir.Event{Kind: ir.KindToolCall, ToolCallID: "call_2", ToolName: "read_file", ArgsJSON: "", Time: t0.Add(4 * time.Second)})
	s.Add(ir.Event{Kind: ir.KindToolResult, ToolCallID: "call_1", ToolName: "run_command", Text: "PASS ok", IsError: false, Time: t0.Add(5 * time.Second)})
	s.Add(ir.Event{Kind: ir.KindToolResult, ToolCallID: "call_2", ToolName: "read_file", Text: "not found", IsError: true, Time: t0.Add(6 * time.Second)})
	s.Add(ir.Event{Kind: ir.KindThinking, Text: "Only one issue remained.", Time: t0.Add(7 * time.Second)})
	s.Add(ir.Event{Kind: ir.KindMessage, Role: ir.RoleAssistant, Text: "All fixed.", Time: t0.Add(7 * time.Second)})
	s.Finish()

	convID := "11111111-1111-4111-8111-111111111111"
	trajID := "22222222-2222-4222-8222-222222222222"
	enc, err := EncodeSession(s, CLIVariant, convID, trajID, s.Cwd, "default-cli-project", t0)
	if err != nil {
		t.Fatalf("EncodeSession: %v", err)
	}
	// Compaction(0), User(1), Thinking+Assistant+2ToolCalls(2), ToolRes1(3), ToolRes2(4), Thinking+Assistant(5) => 6 steps.
	if len(enc.Steps) != 6 {
		t.Fatalf("steps len = %d, want 6", len(enc.Steps))
	}
	if enc.Steps[0].StepType != stepTypeSystemMessage {
		t.Fatalf("step 0 type = %d, want %d (system message)", enc.Steps[0].StepType, stepTypeSystemMessage)
	}
	// Compaction summary must not hijack LastUserStepIndex, Title, or Preview.
	if enc.LastUserStepIndex != 1 || enc.Title != "Fix the parser bug" || enc.Preview != "Fix the parser bug" {
		t.Fatalf("meta = idx:%d title:%q preview:%q", enc.LastUserStepIndex, enc.Title, enc.Preview)
	}

	// Verify step 14 (UserInput) populates both f19.f2 and f19.f3 (items) + f19.f19 UUID.
	sUserFields, err := pbwire.Decode(enc.Steps[1].Payload)
	if err != nil {
		t.Fatal(err)
	}
	f19Raw, _ := pbwire.FirstBytes(sUserFields, 19)
	f19, _ := pbwire.Decode(f19Raw)
	if u2, _ := pbwire.FirstString(f19, 2); u2 != "Fix the parser bug" {
		t.Fatalf("step 14 f19.f2 = %q", u2)
	}
	f19ItemRaw, ok := pbwire.FirstBytes(f19, 3)
	if !ok {
		t.Fatal("step 14 missing f19.f3 items")
	}
	f19Item, _ := pbwire.Decode(f19ItemRaw)
	if itemText, _ := pbwire.FirstString(f19Item, 1); itemText != "Fix the parser bug" {
		t.Fatalf("step 14 f19.f3.f1 = %q", itemText)
	}
	if uid, _ := pbwire.FirstString(f19, 19); uid == "" {
		t.Fatal("step 14 missing f19.f19 message UUID")
	}

	// Verify step 15 has thinking f20.f3 + duration f20.f11, modified_response f20.f8,
	// message ID f20.f6/f20.f15, f20.f12=2, no f20.f14 signature, and step.Metadata == payload f5.
	s2Fields, err := pbwire.Decode(enc.Steps[2].Payload)
	if err != nil {
		t.Fatal(err)
	}
	f5, ok := pbwire.FirstBytes(s2Fields, 5)
	if !ok || !bytes.Equal(f5, enc.Steps[2].Metadata) {
		t.Fatal("step 15 metadata column must match payload f5 verbatim")
	}
	f20Raw, _ := pbwire.FirstBytes(s2Fields, 20)
	f20, _ := pbwire.Decode(f20Raw)
	msgID, ok := pbwire.FirstString(f20, 6)
	if !ok || msgID == "" {
		t.Fatalf("step 15 missing f20.f6 message ID")
	}
	if msgID15, _ := pbwire.FirstString(f20, 15); msgID15 != msgID {
		t.Fatalf("step 15 f20.f15 = %q, want %q", msgID15, msgID)
	}
	if thought, _ := pbwire.FirstString(f20, 3); thought != "Check test failures first." {
		t.Fatalf("step 15 f20.f3 thinking = %q", thought)
	}
	if modResp, _ := pbwire.FirstString(f20, 8); modResp != "Running tests now." {
		t.Fatalf("step 15 f20.f8 modified_response = %q", modResp)
	}
	if !hasNonEmptyBytes(f20, 11) {
		t.Fatal("step 15 missing f20.f11 thinking duration")
	}
	if v12, ok := pbwire.FirstVarint(f20, 12); !ok || v12 != 2 {
		t.Fatalf("step 15 f20.f12 = %d (%v), want 2", v12, ok)
	}
	if hasNonEmptyBytes(f20, 14) {
		t.Fatal("step 15 must never emit f20.f14 provider signature")
	}

	// Verify step 132 embeds full ToolCall in metadata f4 and arg map in f140.f1.
	s3Fields, err := pbwire.Decode(enc.Steps[3].Payload)
	if err != nil {
		t.Fatal(err)
	}
	s3Meta, _ := pbwire.Decode(enc.Steps[3].Metadata)
	tcRaw, ok := pbwire.FirstBytes(s3Meta, 4)
	if !ok || len(tcRaw) == 0 {
		t.Fatal("step 132 metadata missing full embedded ToolCall f4")
	}
	tcID, tcName, tcArgs, err := decodeToolCall(tcRaw)
	if err != nil || tcID != "call_1" || tcName != "run_command" || tcArgs != `{"cmd":"go test ./...","cwd":"D:\\work"}` {
		t.Fatalf("embedded tool call = %q %q %q (%v)", tcID, tcName, tcArgs, err)
	}
	f140Raw, _ := pbwire.FirstBytes(s3Fields, 140)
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
	if title, ok := pbwire.FirstString(sumFields, 1); !ok || title != "Fix the parser bug" {
		t.Fatalf("summary title = %q", title)
	}
	if cnt, ok := pbwire.FirstVarint(sumFields, 2); !ok || cnt != 6 {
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
