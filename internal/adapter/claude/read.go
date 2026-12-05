package claude

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/KozekiUii/agent-session-bridge/internal/errs"
	"github.com/KozekiUii/agent-session-bridge/internal/fsx"
	"github.com/KozekiUii/agent-session-bridge/internal/ir"
	"github.com/KozekiUii/agent-session-bridge/internal/jsonl"
)

type record struct {
	Type        string          `json:"type"`
	Subtype     string          `json:"subtype"`
	UUID        string          `json:"uuid"`
	ParentUUID  *string         `json:"parentUuid"`
	IsSidechain bool            `json:"isSidechain"`
	IsMeta      bool            `json:"isMeta"`
	IsCompact   bool            `json:"isCompactSummary"`
	IsAPIError  bool            `json:"isApiErrorMessage"`
	Cwd         string          `json:"cwd"`
	Timestamp   string          `json:"timestamp"`
	Summary     string          `json:"summary"`
	Message     json.RawMessage `json:"message"`
}

type message struct {
	Role    string          `json:"role"`
	Model   string          `json:"model"`
	Content json.RawMessage `json:"content"`
}

type block struct {
	Type      string          `json:"type"`
	Text      string          `json:"text"`
	Thinking  string          `json:"thinking"`
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Input     json.RawMessage `json:"input"`
	ToolUseID string          `json:"tool_use_id"`
	Content   json.RawMessage `json:"content"`
	IsError   bool            `json:"is_error"`
}

var commandNoise = []string{"<command-name>", "<command-message>", "<command-args>",
	"<local-command-stdout>", "<local-command-stderr>", "<local-command-caveat>",
	"<task-notification>", "<skills_instructions>", "<tools>", "<codex_apps_client_time_context>"}

func isCommandNoise(s string) bool {
	t := strings.TrimSpace(s)
	for _, p := range commandNoise {
		if strings.HasPrefix(t, p) {
			return true
		}
	}
	return false
}

func stripSkillPreamble(s string) (string, bool) {
	t := strings.TrimSpace(s)
	const (
		backtickPrefix = "Call the `Skill` tool with each of these ids before answering this request"
		quotePrefix    = "Call the 'Skill' tool with each of these ids before answering this request"
		endMarker      = "Follow the loaded skill instructions."
	)
	if !strings.HasPrefix(t, backtickPrefix) && !strings.HasPrefix(t, quotePrefix) {
		return s, false
	}
	if idx := strings.Index(t, endMarker); idx >= 0 {
		return strings.TrimSpace(t[idx+len(endMarker):]), true
	}
	if nl := strings.IndexByte(t, '\n'); nl >= 0 {
		return strings.TrimSpace(t[nl+1:]), true
	}
	return "", true
}

func (a *Adapter) Read(path string) (*ir.Session, error) {
	data, err := fsx.ReadStable(path)
	if err != nil {
		return nil, err
	}
	return parse(data, path)
}

func parse(data []byte, path string) (*ir.Session, error) {
	var recs []record
	byID := map[string]int{}
	title := ""
	for _, ln := range jsonl.Split(data) {
		var r record
		if err := json.Unmarshal(ln.Data, &r); err != nil {
			return nil, fmt.Errorf("%w: claude %s line %d: %v", errs.ErrUnsupported, path, ln.No, err)
		}
		if r.Type == "summary" && r.Summary != "" {
			title = r.Summary
		}
		recs = append(recs, r)
		if r.UUID != "" {
			byID[r.UUID] = len(recs) - 1
		}
	}
	s := ir.NewSession(Name, strings.TrimSuffix(filepath.Base(path), ".jsonl"))
	s.Title = title
	leaf := -1
	for i := len(recs) - 1; i >= 0; i-- {
		if recs[i].UUID != "" && !recs[i].IsSidechain {
			leaf = i
			break
		}
	}
	if leaf < 0 {
		return s, nil
	}
	var chain []int
	visited := map[string]bool{}
	for i := leaf; ; {
		r := recs[i]
		if visited[r.UUID] {
			return nil, fmt.Errorf("%w: claude %s: parentUuid cycle at %s", errs.ErrUnsupported, path, r.UUID)
		}
		visited[r.UUID] = true
		chain = append(chain, i)
		if r.ParentUUID == nil || *r.ParentUUID == "" {
			if r.Type == "system" && r.Subtype == "compact_boundary" {
				s.Losses.Add("compacted_history", 1)
			}
			break
		}
		j, ok := byID[*r.ParentUUID]
		if !ok {
			s.Losses.Add("missing_parent", 1)
			break
		}
		i = j
	}
	for k := len(chain) - 1; k >= 0; k-- {
		convert(recs[chain[k]], s)
	}
	s.Finish()
	return s, nil
}

func convert(r record, s *ir.Session) {
	if r.Cwd != "" {
		s.Cwd = r.Cwd
	}
	ts := ir.ParseTime(r.Timestamp)
	switch r.Type {
	case "user":
		convertUser(r, s, ts)
	case "assistant":
		convertAssistant(r, s, ts)
	default:
		s.Losses.Add("ignored:"+r.Type, 1)
	}
}

func convertUser(r record, s *ir.Session, ts time.Time) {
	if r.IsMeta {
		s.Losses.Add("ignored:meta", 1)
		return
	}
	var m message
	if err := json.Unmarshal(r.Message, &m); err != nil {
		s.Losses.Add("ignored:bad_message", 1)
		return
	}
	if r.IsCompact {
		if t := contentText(m.Content); strings.TrimSpace(t) != "" {
			s.Add(ir.Event{Kind: ir.KindCompaction, Text: t, Time: ts})
		}
		return
	}
	var str string
	if json.Unmarshal(m.Content, &str) == nil {
		switch {
		case isCommandNoise(str):
			s.Losses.Add("ignored:command", 1)
		default:
			cleaned, stripped := stripSkillPreamble(str)
			if stripped {
				s.Losses.Add("ignored:command", 1)
			}
			if strings.TrimSpace(cleaned) != "" {
				s.Add(ir.Event{Kind: ir.KindMessage, Role: ir.RoleUser, Text: cleaned, Time: ts})
			}
		}
		return
	}
	var blocks []block
	if err := json.Unmarshal(m.Content, &blocks); err != nil {
		s.Losses.Add("ignored:bad_content", 1)
		return
	}
	var texts []string
	for _, b := range blocks {
		switch b.Type {
		case "text":
			if isCommandNoise(b.Text) {
				s.Losses.Add("ignored:command", 1)
			} else {
				cleaned, stripped := stripSkillPreamble(b.Text)
				if stripped {
					s.Losses.Add("ignored:command", 1)
				}
				if strings.TrimSpace(cleaned) != "" {
					texts = append(texts, cleaned)
				}
			}
		case "tool_result":
			text, images := resultText(b.Content)
			s.Losses.Add("image", images)
			s.Add(ir.Event{Kind: ir.KindToolResult, ToolCallID: b.ToolUseID, Text: text, IsError: b.IsError, Time: ts})
		case "image", "document":
			s.Losses.Add(b.Type, 1)
		default:
			s.Losses.Add("ignored:block:"+b.Type, 1)
		}
	}
	if len(texts) > 0 {
		s.Add(ir.Event{Kind: ir.KindMessage, Role: ir.RoleUser, Text: strings.Join(texts, "\n\n"), Time: ts})
	}
}

func convertAssistant(r record, s *ir.Session, ts time.Time) {
	if r.IsAPIError {
		s.Losses.Add("ignored:api_error", 1)
		return
	}
	var m message
	if err := json.Unmarshal(r.Message, &m); err != nil {
		s.Losses.Add("ignored:bad_message", 1)
		return
	}
	if m.Model != "" && m.Model != "<synthetic>" {
		s.Model = m.Model
	}
	var blocks []block
	if err := json.Unmarshal(m.Content, &blocks); err != nil {
		var str string
		if json.Unmarshal(m.Content, &str) == nil && strings.TrimSpace(str) != "" {
			s.Add(ir.Event{Kind: ir.KindMessage, Role: ir.RoleAssistant, Text: str, Time: ts})
		} else {
			s.Losses.Add("ignored:bad_content", 1)
		}
		return
	}
	for _, b := range blocks {
		switch b.Type {
		case "text":
			if strings.TrimSpace(b.Text) != "" {
				s.Add(ir.Event{Kind: ir.KindMessage, Role: ir.RoleAssistant, Text: b.Text, Time: ts})
			}
		case "thinking":
			if thought := strings.TrimSpace(b.Thinking); thought != "" {
				s.Add(ir.Event{Kind: ir.KindThinking, Text: thought, Time: ts})
			} else {
				s.Losses.Add("thinking", 1)
			}
		case "redacted_thinking":
			s.Losses.Add("thinking", 1)
		case "tool_use":
			args := string(b.Input)
			if args == "" || args == "null" {
				args = "{}"
			}
			s.Add(ir.Event{Kind: ir.KindToolCall, ToolCallID: b.ID, ToolName: b.Name, ArgsJSON: args, Time: ts})
		default:
			s.Losses.Add("ignored:block:"+b.Type, 1)
		}
	}
}

func cleanUserSummaryText(raw json.RawMessage) string {
	var str string
	if json.Unmarshal(raw, &str) == nil {
		if isCommandNoise(str) {
			return ""
		}
		cleaned, _ := stripSkillPreamble(str)
		return strings.TrimSpace(cleaned)
	}
	var blocks []block
	if json.Unmarshal(raw, &blocks) != nil {
		return ""
	}
	var parts []string
	for _, b := range blocks {
		if b.Type != "text" || isCommandNoise(b.Text) {
			continue
		}
		cleaned, _ := stripSkillPreamble(b.Text)
		if strings.TrimSpace(cleaned) != "" {
			parts = append(parts, cleaned)
		}
	}
	return strings.TrimSpace(strings.Join(parts, "\n\n"))
}

func contentText(raw json.RawMessage) string {
	var str string
	if json.Unmarshal(raw, &str) == nil {
		return str
	}
	var blocks []block
	if json.Unmarshal(raw, &blocks) != nil {
		return ""
	}
	var parts []string
	for _, b := range blocks {
		if b.Type == "text" {
			parts = append(parts, b.Text)
		}
	}
	return strings.Join(parts, "\n\n")
}

// resultText flattens tool_result content and counts dropped images.
func resultText(raw json.RawMessage) (string, int) {
	if len(raw) == 0 {
		return "", 0
	}
	var str string
	if json.Unmarshal(raw, &str) == nil {
		return str, 0
	}
	var blocks []block
	if json.Unmarshal(raw, &blocks) != nil {
		return string(raw), 0
	}
	var parts []string
	images := 0
	for _, b := range blocks {
		switch b.Type {
		case "text":
			parts = append(parts, b.Text)
		case "image":
			images++
		}
	}
	return strings.Join(parts, "\n"), images
}
