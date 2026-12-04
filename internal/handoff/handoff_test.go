package handoff

import (
	"strings"
	"testing"

	"github.com/KozekiUii/agent-session-bridge/internal/ir"
)

func session(turns int) *ir.Session {
	s := ir.NewSession("claude", "abc")
	s.Cwd = `D:\work\calc`
	s.Add(ir.Event{Kind: ir.KindMessage, Role: ir.RoleUser, Text: "FIRST QUESTION"})
	for i := 0; i < turns; i++ {
		s.Add(ir.Event{Kind: ir.KindToolCall, ToolCallID: "c", ToolName: "Bash", ArgsJSON: `{"command":"ls"}`})
		s.Add(ir.Event{Kind: ir.KindToolResult, ToolCallID: "c", Text: strings.Repeat("x", 300)})
		s.Add(ir.Event{Kind: ir.KindMessage, Role: ir.RoleAssistant, Text: strings.Repeat("answer ", 50)})
	}
	s.Add(ir.Event{Kind: ir.KindMessage, Role: ir.RoleAssistant, Text: "LAST ANSWER"})
	return s
}

func TestRenderSmall(t *testing.T) {
	md := Render(session(1), 0)
	for _, want := range []string{"# Session handoff", "claude session `abc`", `D:\work\calc`,
		"### User\n\nFIRST QUESTION", "- tool call `Bash`({\"command\":\"ls\"})", "LAST ANSWER", "wait for the user's next instruction"} {
		if !strings.Contains(md, want) {
			t.Errorf("missing %q in:\n%s", want, md)
		}
	}
}

func TestRenderRespectsBudget(t *testing.T) {
	md := Render(session(200), 5000)
	if !strings.Contains(md, "earlier entries omitted") || !strings.Contains(md, "FIRST QUESTION") || !strings.Contains(md, "LAST ANSWER") {
		t.Fatalf("budget handling wrong:\n%s", md[:400])
	}
	if n := len([]rune(md)); n > 6000 {
		t.Fatalf("rendered %d runes, budget 5000", n)
	}
}

func TestRenderTinyBudgetNeverPrintsNegative(t *testing.T) {
	md := Render(session(5), 10)
	if strings.Contains(md, "to fit the -") {
		t.Fatalf("rendered negative budget marker:\n%s", md)
	}
	if !strings.Contains(md, "earlier entries omitted") {
		t.Fatalf("expected omission marker:\n%s", md)
	}
}
