// Package render converts structured events into plain conversation text.
package render

import (
	"fmt"
	"strings"

	"github.com/KozekiUii/agent-session-bridge/internal/ir"
)

const (
	MaxToolText   = 2000
	SummaryPrefix = "[Summary of earlier conversation]\n"
)

func CallText(name, args string) string {
	return fmt.Sprintf("[tool call: %s] %s", name, ir.Truncate(strings.TrimSpace(args), MaxToolText))
}

func ResultText(name, text string, isErr bool) string {
	label := "tool result"
	if isErr {
		label = "tool error"
	}
	return fmt.Sprintf("[%s: %s]\n%s", label, name, ir.Truncate(strings.TrimSpace(text), MaxToolText))
}

// TextifyTools turns tool calls/results into assistant text (cross-format policy, spec §9).
func TextifyTools(events []ir.Event, losses ir.Losses) []ir.Event {
	out := make([]ir.Event, 0, len(events))
	for _, e := range events {
		switch e.Kind {
		case ir.KindToolCall:
			out = append(out, ir.Event{Kind: ir.KindMessage, Role: ir.RoleAssistant, Text: CallText(e.ToolName, e.ArgsJSON), Time: e.Time})
			losses.Add("tool_as_text", 1)
		case ir.KindToolResult:
			out = append(out, ir.Event{Kind: ir.KindMessage, Role: ir.RoleAssistant, Text: ResultText(e.ToolName, e.Text, e.IsError), Time: e.Time})
		default:
			out = append(out, e)
		}
	}
	return out
}

// DropThinking removes KindThinking events and counts each dropped block in
// losses. Used for targets that reject unsigned cross-provider thinking blocks.
func DropThinking(events []ir.Event, losses ir.Losses) []ir.Event {
	out := make([]ir.Event, 0, len(events))
	for _, e := range events {
		if e.Kind == ir.KindThinking {
			losses.Add("thinking", 1)
			continue
		}
		out = append(out, e)
	}
	return out
}

// CompactionsToText renders compaction summaries as user messages.
func CompactionsToText(events []ir.Event, losses ir.Losses) []ir.Event {
	out := make([]ir.Event, 0, len(events))
	for _, e := range events {
		if e.Kind == ir.KindCompaction {
			out = append(out, ir.Event{Kind: ir.KindMessage, Role: ir.RoleUser, Text: SummaryPrefix + e.Text, Time: e.Time})
			losses.Add("compaction_as_text", 1)
			continue
		}
		out = append(out, e)
	}
	return out
}

// MergeAdjacent joins consecutive messages with the same role and consecutive
// thinking blocks.
func MergeAdjacent(events []ir.Event) []ir.Event {
	var out []ir.Event
	for _, e := range events {
		if n := len(out); n > 0 {
			if e.Kind == ir.KindMessage && out[n-1].Kind == ir.KindMessage && out[n-1].Role == e.Role {
				out[n-1].Text += "\n\n" + e.Text
				continue
			}
			if e.Kind == ir.KindThinking && out[n-1].Kind == ir.KindThinking {
				out[n-1].Text += "\n\n" + e.Text
				continue
			}
		}
		out = append(out, e)
	}
	return out
}
