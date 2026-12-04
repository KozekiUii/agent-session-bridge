package ir

import (
	"errors"
	"testing"
	"time"
)

func TestValidateRejectsBadEvents(t *testing.T) {
	cases := map[string]Event{
		"empty user text":   {Kind: KindMessage, Role: RoleUser},
		"bad role":          {Kind: KindMessage, Role: "system", Text: "x"},
		"call without id":   {Kind: KindToolCall, ToolName: "Bash"},
		"result without id": {Kind: KindToolResult, Text: "ok"},
		"unknown kind":      {Kind: "weird", Text: "x"},
	}
	for name, ev := range cases {
		s := NewSession("t", "id")
		s.Add(ev)
		if err := s.Validate(); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: err = %v, want ErrInvalid", name, err)
		}
	}
}

func TestValidateAcceptsGoodSession(t *testing.T) {
	s := NewSession("t", "id")
	s.Add(Event{Kind: KindMessage, Role: RoleUser, Text: "hi"})
	s.Add(Event{Kind: KindToolCall, ToolCallID: "c1", ToolName: "Bash", ArgsJSON: `{}`})
	s.Add(Event{Kind: KindToolResult, ToolCallID: "c1", Text: "ok"})
	if err := s.Validate(); err != nil {
		t.Fatal(err)
	}
}

func TestStampsAreStrictlyIncreasing(t *testing.T) {
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	evs := []Event{{Time: base.Add(time.Second)}, {}, {Time: base}, {}}
	got := Stamps(evs, base)
	for i := 1; i < len(got); i++ {
		if !got[i].After(got[i-1]) {
			t.Fatalf("stamp %d (%v) not after %d (%v)", i, got[i], i-1, got[i-1])
		}
	}
	if !got[0].Equal(base.Add(time.Second)) {
		t.Fatalf("existing timestamp not preserved: %v", got[0])
	}
}

func TestTextHelpers(t *testing.T) {
	if got := FirstLine("  hello\nworld", 80); got != "hello" {
		t.Fatalf("FirstLine = %q", got)
	}
	if got := Truncate("你好世界", 2); got != "你好…(truncated)" {
		t.Fatalf("Truncate = %q", got)
	}
	l := Losses{}
	l.Add("thinking", 2)
	l.Add("image", 0)
	if l.String() != "thinking=2" {
		t.Fatalf("Losses.String = %q", l.String())
	}
}
