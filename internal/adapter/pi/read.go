package pi

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/KozekiUii/agent-session-bridge/internal/errs"
	"github.com/KozekiUii/agent-session-bridge/internal/fsx"
	"github.com/KozekiUii/agent-session-bridge/internal/ir"
	"github.com/KozekiUii/agent-session-bridge/internal/jsonl"
)

type entry struct {
	Type      string          `json:"type"`
	Version   int             `json:"version"`
	ID        string          `json:"id"`
	ParentID  *string         `json:"parentId"`
	Timestamp string          `json:"timestamp"`
	Cwd       string          `json:"cwd"`
	Name      string          `json:"name"`
	ModelID   string          `json:"modelId"`
	Summary   string          `json:"summary"`
	Message   json.RawMessage `json:"message"`
}

type message struct {
	Role       string          `json:"role"`
	Content    json.RawMessage `json:"content"`
	Model      string          `json:"model"`
	StopReason string          `json:"stopReason"`
	ToolCallID string          `json:"toolCallId"`
	ToolName   string          `json:"toolName"`
	IsError    bool            `json:"isError"`
}

type block struct {
	Type      string          `json:"type"`
	Text      string          `json:"text"`
	Thinking  string          `json:"thinking"`
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments"`
}

var userInjectedPrefixes = []string{
	"<skills_instructions>", "<tools>", "<codex_apps_client_time_context>",
	"<environment_context>", "<user_instructions>", "# AGENTS.md instructions for ",
	"<external_codex_apps_open_page>", "<permissions instructions>",
	"<turn_aborted>", "<recommended_plugins>", "<subagent_notification>",
	"<task-notification>", "<command-name>", "<command-message>",
	"<command-args>", "<local-command-stdout>", "<local-command-stderr>",
	"<local-command-caveat>",
}

var assistantInjectedPrefixes = []string{
	"<skills_instructions>", "<tools>", "<codex_apps_client_time_context>",
}

func hasAnyPrefix(s string, prefixes []string) bool {
	t := strings.TrimSpace(s)
	for _, p := range prefixes {
		if strings.HasPrefix(t, p) {
			return true
		}
	}
	return false
}

func isUserInjected(s string) bool {
	return hasAnyPrefix(s, userInjectedPrefixes)
}

func isAssistantInjected(s string) bool {
	return hasAnyPrefix(s, assistantInjectedPrefixes)
}

// cleanUserContent filters harness-injected blocks and skill preambles per
// content block before joining surviving text, so an injected block adjacent
// to a real user prompt never drops the real prompt.
func cleanUserContent(raw json.RawMessage) (text string, images int, injected int) {
	var str string
	if json.Unmarshal(raw, &str) == nil {
		if isUserInjected(str) {
			return "", 0, 1
		}
		cleaned, stripped := stripSkillPreamble(str)
		if stripped {
			injected++
		}
		return cleaned, 0, injected
	}
	var blocks []block
	if json.Unmarshal(raw, &blocks) != nil {
		return "", 0, 0
	}
	var parts []string
	for _, b := range blocks {
		switch b.Type {
		case "text":
			if isUserInjected(b.Text) {
				injected++
				continue
			}
			cleaned, stripped := stripSkillPreamble(b.Text)
			if stripped {
				injected++
			}
			if strings.TrimSpace(cleaned) != "" {
				parts = append(parts, cleaned)
			}
		case "image":
			images++
		}
	}
	return strings.Join(parts, "\n\n"), images, injected
}

// stripSkillPreamble removes harness-injected skill-loading instructions from
// the start of a user prompt or session title while keeping the real request.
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
	lines := jsonl.Split(data)
	if len(lines) == 0 {
		return nil, fmt.Errorf("%w: pi %s is empty", errs.ErrUnsupported, path)
	}
	var head entry
	if err := json.Unmarshal(lines[0].Data, &head); err != nil || head.Type != "session" {
		return nil, fmt.Errorf("%w: pi %s: first record is not a session header", errs.ErrUnsupported, path)
	}
	if head.Version != 3 {
		return nil, fmt.Errorf("%w: pi %s: session format version %d (only 3 is supported)", errs.ErrUnsupported, path, head.Version)
	}
	s := ir.NewSession(Name, head.ID)
	s.Cwd = head.Cwd
	var entries []entry
	byID := map[string]int{}
	for _, ln := range lines[1:] {
		var e entry
		if err := json.Unmarshal(ln.Data, &e); err != nil {
			return nil, fmt.Errorf("%w: pi %s line %d: %v", errs.ErrUnsupported, path, ln.No, err)
		}
		entries = append(entries, e)
		if e.ID != "" {
			byID[e.ID] = len(entries) - 1
		}
	}
	leaf := -1
	for i := len(entries) - 1; i >= 0; i-- {
		if entries[i].ID != "" {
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
		e := entries[i]
		if visited[e.ID] {
			return nil, fmt.Errorf("%w: pi %s: parentId cycle at %s", errs.ErrUnsupported, path, e.ID)
		}
		visited[e.ID] = true
		chain = append(chain, i)
		if e.ParentID == nil || *e.ParentID == "" {
			break
		}
		j, ok := byID[*e.ParentID]
		if !ok {
			s.Losses.Add("missing_parent", 1)
			break
		}
		i = j
	}
	for k := len(chain) - 1; k >= 0; k-- {
		convert(entries[chain[k]], s)
	}
	s.Finish()
	return s, nil
}

func convert(e entry, s *ir.Session) {
	ts := ir.ParseTime(e.Timestamp)
	switch e.Type {
	case "message":
		convertMessage(e, s, ts)
	case "session_info":
		if e.Name != "" {
			cleaned, _ := stripSkillPreamble(e.Name)
			if strings.TrimSpace(cleaned) != "" && !isUserInjected(cleaned) {
				s.Title = cleaned
			}
		}
		s.Losses.Add("ignored:session_info", 1)
	case "model_change":
		if e.ModelID != "" {
			s.Model = e.ModelID
		}
		s.Losses.Add("ignored:model_change", 1)
	case "compaction":
		if strings.TrimSpace(e.Summary) != "" {
			s.Add(ir.Event{Kind: ir.KindCompaction, Text: e.Summary, Time: ts})
		} else {
			s.Losses.Add("ignored:compaction", 1)
		}
	default:
		s.Losses.Add("ignored:"+e.Type, 1)
	}
}

func convertMessage(e entry, s *ir.Session, ts time.Time) {
	var m message
	if err := json.Unmarshal(e.Message, &m); err != nil {
		s.Losses.Add("ignored:bad_message", 1)
		return
	}
	switch m.Role {
	case "user":
		text, images, injected := cleanUserContent(m.Content)
		s.Losses.Add("image", images)
		s.Losses.Add("ignored:injected_context", injected)
		if strings.TrimSpace(text) != "" {
			s.Add(ir.Event{Kind: ir.KindMessage, Role: ir.RoleUser, Text: text, Time: ts})
		}
	case "assistant":
		if m.Model != "" && m.Model != "unknown" {
			s.Model = m.Model
		}
		var blocks []block
		if json.Unmarshal(m.Content, &blocks) != nil {
			if text, _ := blocksText(m.Content); strings.TrimSpace(text) != "" {
				if isAssistantInjected(text) {
					s.Losses.Add("ignored:injected_context", 1)
				} else {
					s.Add(ir.Event{Kind: ir.KindMessage, Role: ir.RoleAssistant, Text: text, Time: ts})
				}
			}
			return
		}
		if len(blocks) == 0 && m.StopReason == "error" {
			s.Losses.Add("ignored:error_message", 1)
			return
		}
		for _, b := range blocks {
			switch b.Type {
			case "text":
				if isAssistantInjected(b.Text) {
					s.Losses.Add("ignored:injected_context", 1)
				} else if strings.TrimSpace(b.Text) != "" {
					s.Add(ir.Event{Kind: ir.KindMessage, Role: ir.RoleAssistant, Text: b.Text, Time: ts})
				}
			case "thinking":
				thought := strings.TrimSpace(b.Thinking)
				if thought == "" {
					thought = strings.TrimSpace(b.Text)
				}
				if thought != "" {
					s.Add(ir.Event{Kind: ir.KindThinking, Text: thought, Time: ts})
				} else {
					s.Losses.Add("thinking", 1)
				}
			case "toolCall":
				args := string(b.Arguments)
				if args == "" || args == "null" {
					args = "{}"
				}
				s.Add(ir.Event{Kind: ir.KindToolCall, ToolCallID: b.ID, ToolName: b.Name, ArgsJSON: args, Time: ts})
			default:
				s.Losses.Add("ignored:block:"+b.Type, 1)
			}
		}
	case "toolResult":
		text, images := blocksText(m.Content)
		s.Losses.Add("image", images)
		s.Add(ir.Event{Kind: ir.KindToolResult, ToolCallID: m.ToolCallID, ToolName: m.ToolName, Text: text, IsError: m.IsError, Time: ts})
	case "system":
		s.Losses.Add("ignored:system", 1)
	default:
		s.Losses.Add("ignored:role:"+m.Role, 1)
	}
}

// blocksText flattens string or block-array content and counts images.
func blocksText(raw json.RawMessage) (string, int) {
	var str string
	if json.Unmarshal(raw, &str) == nil {
		return str, 0
	}
	var blocks []block
	if json.Unmarshal(raw, &blocks) != nil {
		return "", 0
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
