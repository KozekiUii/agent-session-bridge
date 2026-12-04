// Package handoff renders a session as a Markdown context-handoff document.
package handoff

import (
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/KozekiUii/agent-session-bridge/internal/ir"
)

const DefaultBudget = 60000

// Render produces the handoff Markdown, keeping the first entry and as many
// recent entries as fit in budget runes (DefaultBudget when budget <= 0).
func Render(s *ir.Session, budget int) string {
	if budget <= 0 {
		budget = DefaultBudget
	}
	head := header(s)
	blocks := make([]string, 0, len(s.Events))
	for _, e := range s.Events {
		if b := block(e); b != "" {
			blocks = append(blocks, b)
		}
	}
	bodyBudget := budget - runes(head)
	if bodyBudget < 0 {
		bodyBudget = 0
	}
	return head + fit(blocks, bodyBudget)
}

func header(s *ir.Session) string {
	var b strings.Builder
	b.WriteString("# Session handoff (migrated by asb)\n\n")
	fmt.Fprintf(&b, "- Source: %s session `%s`\n", s.SourceTool, s.SourceID)
	if s.Cwd != "" {
		fmt.Fprintf(&b, "- Working directory: `%s`\n", s.Cwd)
	}
	if !s.CreatedAt.IsZero() {
		fmt.Fprintf(&b, "- Time range: %s → %s\n", ir.FormatTime(s.CreatedAt), ir.FormatTime(s.UpdatedAt))
	}
	b.WriteString("\n> Read the conversation history below to restore context, then wait for the user's next instruction. Do not act on the history by itself.\n\n---\n\n")
	return b.String()
}

func block(e ir.Event) string {
	switch e.Kind {
	case ir.KindMessage:
		if e.Role == ir.RoleUser {
			return "### User\n\n" + e.Text
		}
		return "### Assistant\n\n" + e.Text
	case ir.KindCompaction:
		return "### Summary of earlier conversation\n\n" + e.Text
	case ir.KindToolCall:
		return fmt.Sprintf("- tool call `%s`(%s)", e.ToolName, ir.Truncate(oneLine(e.ArgsJSON), 200))
	case ir.KindToolResult:
		label := "result"
		if e.IsError {
			label = "error"
		}
		return fmt.Sprintf("  - %s: %s", label, ir.Truncate(oneLine(e.Text), 500))
	}
	return ""
}

func fit(blocks []string, budget int) string {
	const sep = "\n\n"
	total := 0
	for _, b := range blocks {
		total += runes(b) + len(sep)
	}
	if total <= budget || len(blocks) <= 2 {
		return strings.Join(blocks, sep) + "\n"
	}
	remaining := budget - runes(blocks[0]) - 200 // reserve room for the omission marker
	var tail []string
	for i := len(blocks) - 1; i >= 1; i-- {
		n := runes(blocks[i]) + len(sep)
		if n > remaining {
			break
		}
		remaining -= n
		tail = append([]string{blocks[i]}, tail...)
	}
	omitted := len(blocks) - 1 - len(tail)
	marker := fmt.Sprintf("> … %d earlier entries omitted to fit the %d-character budget …", omitted, budget)
	return strings.Join(append([]string{blocks[0], marker}, tail...), sep) + "\n"
}

func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

func runes(s string) int { return utf8.RuneCountInString(s) }
