package render

import (
	"strings"
	"testing"

	"github.com/KozekiUii/agent-session-bridge/internal/ir"
)

func TestTextifyToolsAndMerge(t *testing.T) {
	l := ir.Losses{}
	in := []ir.Event{
		{Kind: ir.KindMessage, Role: ir.RoleAssistant, Text: "Running tests."},
		{Kind: ir.KindToolCall, ToolCallID: "c1", ToolName: "Bash", ArgsJSON: `{"command":"go test"}`},
		{Kind: ir.KindToolResult, ToolCallID: "c1", ToolName: "Bash", Text: "FAIL", IsError: true},
	}
	out := MergeAdjacent(TextifyTools(in, l))
	if len(out) != 1 || out[0].Role != ir.RoleAssistant {
		t.Fatalf("want one merged assistant message, got %+v", out)
	}
	for _, want := range []string{"Running tests.", "[tool call: Bash]", "[tool error: Bash]", "FAIL"} {
		if !strings.Contains(out[0].Text, want) {
			t.Errorf("merged text missing %q:\n%s", want, out[0].Text)
		}
	}
	if l["tool_as_text"] != 1 {
		t.Fatalf("losses = %v", l)
	}
}

func TestCompactionsToText(t *testing.T) {
	l := ir.Losses{}
	out := CompactionsToText([]ir.Event{{Kind: ir.KindCompaction, Text: "earlier work"}}, l)
	if out[0].Kind != ir.KindMessage || out[0].Role != ir.RoleUser || !strings.HasPrefix(out[0].Text, SummaryPrefix) {
		t.Fatalf("got %+v", out[0])
	}
	if l["compaction_as_text"] != 1 {
		t.Fatalf("losses = %v", l)
	}
}
