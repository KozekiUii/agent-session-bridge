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
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments"`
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
			s.Title = e.Name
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
		text, images := blocksText(m.Content)
		s.Losses.Add("image", images)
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
				s.Add(ir.Event{Kind: ir.KindMessage, Role: ir.RoleAssistant, Text: text, Time: ts})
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
				if strings.TrimSpace(b.Text) != "" {
					s.Add(ir.Event{Kind: ir.KindMessage, Role: ir.RoleAssistant, Text: b.Text, Time: ts})
				}
			case "thinking":
				s.Losses.Add("thinking", 1)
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
