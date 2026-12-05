// Package ir defines the portable session model shared by all adapters.
package ir

import (
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
)

type Kind string

const (
	KindMessage    Kind = "message"
	KindThinking   Kind = "thinking"
	KindToolCall   Kind = "tool_call"
	KindToolResult Kind = "tool_result"
	KindCompaction Kind = "compaction"
)

type Role string

const (
	RoleUser      Role = "user"
	RoleAssistant Role = "assistant"
)

// Event is one portable conversation item. System prompts and unknown records
// never become events; they are only counted in Losses. Readable thinking text
// may be stored as KindThinking (never with opaque provider signatures) so
// targets with native collapsible thought sections can preserve it.
type Event struct {
	Kind       Kind      `json:"kind"`
	Role       Role      `json:"role,omitempty"`
	Text       string    `json:"text,omitempty"`
	ToolCallID string    `json:"tool_call_id,omitempty"`
	ToolName   string    `json:"tool_name,omitempty"`
	ArgsJSON   string    `json:"args_json,omitempty"`
	IsError    bool      `json:"is_error,omitempty"`
	Time       time.Time `json:"time"`
}

// Losses counts content that was dropped or transformed, keyed by reason.
type Losses map[string]int

func (l Losses) Add(key string, n int) {
	if n != 0 {
		l[key] += n
	}
}

func (l Losses) Merge(o Losses) {
	for k, v := range o {
		l[k] += v
	}
}

func (l Losses) String() string {
	if len(l) == 0 {
		return "none"
	}
	keys := make([]string, 0, len(l))
	for k := range l {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, len(keys))
	for i, k := range keys {
		parts[i] = fmt.Sprintf("%s=%d", k, l[k])
	}
	return strings.Join(parts, ", ")
}

type Session struct {
	SourceTool string    `json:"source_tool"`
	SourceID   string    `json:"source_id"`
	Cwd        string    `json:"cwd,omitempty"`
	Title      string    `json:"title,omitempty"`
	Model      string    `json:"model,omitempty"`
	CreatedAt  time.Time `json:"created_at"`
	UpdatedAt  time.Time `json:"updated_at"`
	Events     []Event   `json:"events"`
	Losses     Losses    `json:"losses"`
}

func NewSession(tool, id string) *Session {
	return &Session{SourceTool: tool, SourceID: id, Losses: Losses{}}
}

func (s *Session) Add(e Event) { s.Events = append(s.Events, e) }

// Finish derives CreatedAt/UpdatedAt from event times when they are unset.
func (s *Session) Finish() {
	for _, e := range s.Events {
		if e.Time.IsZero() {
			continue
		}
		if s.CreatedAt.IsZero() || e.Time.Before(s.CreatedAt) {
			s.CreatedAt = e.Time
		}
		if e.Time.After(s.UpdatedAt) {
			s.UpdatedAt = e.Time
		}
	}
}

func (s *Session) DisplayTitle() string {
	if t := strings.TrimSpace(s.Title); t != "" {
		return FirstLine(t, 80)
	}
	for _, e := range s.Events {
		if e.Kind == KindMessage && e.Role == RoleUser {
			return FirstLine(e.Text, 80)
		}
	}
	return "(untitled)"
}

var ErrInvalid = errors.New("invalid portable session")

func (s *Session) Validate() error {
	for i, e := range s.Events {
		bad := func(msg string) error { return fmt.Errorf("%w: event %d (%s): %s", ErrInvalid, i, e.Kind, msg) }
		switch e.Kind {
		case KindMessage:
			if e.Role != RoleUser && e.Role != RoleAssistant {
				return bad(fmt.Sprintf("role %q", e.Role))
			}
			if strings.TrimSpace(e.Text) == "" {
				return bad("empty text")
			}
		case KindThinking:
			if strings.TrimSpace(e.Text) == "" {
				return bad("empty thinking")
			}
		case KindCompaction:
			if strings.TrimSpace(e.Text) == "" {
				return bad("empty summary")
			}
		case KindToolCall:
			if e.ToolCallID == "" || e.ToolName == "" {
				return bad("missing tool call id or name")
			}
		case KindToolResult:
			if e.ToolCallID == "" {
				return bad("missing tool call id")
			}
		default:
			return bad("unknown kind")
		}
	}
	return nil
}

// Stamps returns strictly increasing UTC timestamps for events, keeping
// original times where possible and synthesising missing ones from base.
func Stamps(events []Event, base time.Time) []time.Time {
	out := make([]time.Time, len(events))
	prev := base.Add(-time.Millisecond)
	for i, e := range events {
		t := e.Time
		if t.IsZero() || !t.After(prev) {
			t = prev.Add(time.Millisecond)
		}
		out[i] = t.UTC()
		prev = t
	}
	return out
}

func FormatTime(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05.000Z") }

func ParseTime(s string) time.Time {
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return time.Time{}
	}
	return t
}

// Truncate cuts s to at most n runes, marking the cut.
func Truncate(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…(truncated)"
}

// FirstLine returns the first non-empty line of s, cut to n runes.
func FirstLine(s string, n int) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexAny(s, "\r\n"); i >= 0 {
		s = s[:i]
	}
	r := []rune(s)
	if len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}
