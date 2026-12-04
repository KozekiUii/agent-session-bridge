package pairing

import (
	"errors"
	"strings"
	"testing"

	"github.com/KozekiUii/agent-session-bridge/internal/ir"
)

func user(t string) ir.Event { return ir.Event{Kind: ir.KindMessage, Role: ir.RoleUser, Text: t} }
func call(id string) ir.Event {
	return ir.Event{Kind: ir.KindToolCall, ToolCallID: id, ToolName: "Bash", ArgsJSON: `{}`}
}
func result(id string) ir.Event { return ir.Event{Kind: ir.KindToolResult, ToolCallID: id, Text: "ok"} }

func kinds(evs []ir.Event) string {
	var b []string
	for _, e := range evs {
		switch e.Kind {
		case ir.KindToolCall:
			b = append(b, "C:"+e.ToolCallID)
		case ir.KindToolResult:
			b = append(b, "R:"+e.ToolCallID)
		default:
			b = append(b, string(e.Role))
		}
	}
	return strings.Join(b, " ")
}

func TestRepair(t *testing.T) {
	cases := []struct {
		name   string
		in     []ir.Event
		want   string
		losses string
	}{
		{"well formed", []ir.Event{user("u"), call("a"), result("a")}, "user C:a R:a", "none"},
		{"orphan result", []ir.Event{user("u"), result("zz")}, "user assistant", "orphan_result=1"},
		{"missing result", []ir.Event{user("u"), call("a"), user("v")}, "user C:a R:a user", "missing_result=1"},
		{"result before call", []ir.Event{user("u"), result("a"), call("a")}, "user C:a R:a", "reordered=1"},
		{"duplicate id across turns",
			[]ir.Event{user("u"), call("a"), result("a"), user("v"), call("a"), result("a")},
			"user C:a R:a user C:a_dup1 R:a_dup1", "duplicate_id=1"},
	}
	for _, c := range cases {
		l := ir.Losses{}
		got := Repair(c.in, l)
		if kinds(got) != c.want {
			t.Errorf("%s: got %q want %q", c.name, kinds(got), c.want)
		}
		if l.String() != c.losses {
			t.Errorf("%s: losses %q want %q", c.name, l.String(), c.losses)
		}
	}
}

func TestMissingResultIsErrorAndNamed(t *testing.T) {
	got := Repair([]ir.Event{user("u"), call("a")}, ir.Losses{})
	r := got[2]
	if r.Kind != ir.KindToolResult || !r.IsError || r.ToolName != "Bash" || r.Text != MissingResultText {
		t.Fatalf("synthetic result = %+v", r)
	}
}

func TestCheck(t *testing.T) {
	repaired := Repair([]ir.Event{user("u"), result("x"), call("a"), user("v"), call("a")}, ir.Losses{})
	if err := Check(repaired); err != nil {
		t.Fatalf("repaired events must pass Check: %v", err)
	}
	if err := Check([]ir.Event{user("u"), call("a"), user("v")}); !errors.Is(err, ir.ErrInvalid) {
		t.Fatalf("err = %v", err)
	}
}

func TestRepairAvoidsExistingDupName(t *testing.T) {
	in := []ir.Event{
		user("u"),
		call("a_dup1"), result("a_dup1"),
		call("a"), result("a"),
		call("a"), result("a"),
	}
	l := ir.Losses{}
	got := Repair(in, l)
	if err := Check(got); err != nil {
		t.Fatalf("Check failed: %v (got=%q)", err, kinds(got))
	}
	want := "user C:a_dup1 R:a_dup1 C:a R:a C:a_dup2 R:a_dup2"
	if kinds(got) != want {
		t.Fatalf("got %q want %q", kinds(got), want)
	}
	if l["duplicate_id"] != 1 {
		t.Fatalf("losses = %s", l)
	}
}
