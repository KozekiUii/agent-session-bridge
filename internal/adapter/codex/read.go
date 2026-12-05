package codex

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/KozekiUii/agent-session-bridge/internal/errs"
	"github.com/KozekiUii/agent-session-bridge/internal/fsx"
	"github.com/KozekiUii/agent-session-bridge/internal/ir"
	"github.com/KozekiUii/agent-session-bridge/internal/jsonl"
	"github.com/KozekiUii/agent-session-bridge/internal/render"
	"github.com/klauspost/compress/zstd"
)

var (
	maxZstBytes int64 = 128 << 20
	utf8BOM           = []byte("\xef\xbb\xbf")
)

// IsZst reports whether path points to a Zstandard-compressed rollout file.
func IsZst(path string) bool {
	low := strings.ToLower(path)
	return strings.HasSuffix(low, ".jsonl.zst") || strings.HasSuffix(low, ".zst")
}

// ReadFirstLine returns the first line of a plain .jsonl or compressed .jsonl.zst
// rollout without decompressing the entire file.
func ReadFirstLine(path string, max int) ([]byte, error) {
	if !IsZst(path) {
		return fsx.ReadFirstLine(path, max)
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", path, err)
	}
	defer f.Close()
	dec, err := zstd.NewReader(f, zstd.WithDecoderConcurrency(1), zstd.WithDecoderMaxMemory(128<<20))
	if err != nil {
		return nil, fmt.Errorf("%w: zstd init %s: %v", errs.ErrUnsupported, path, err)
	}
	defer dec.Close()
	r := bufio.NewReaderSize(dec, 64<<10)
	var out []byte
	for {
		chunk, err := r.ReadSlice('\n')
		out = append(out, chunk...)
		if len(out) > max {
			return nil, fmt.Errorf("%w: first line of %s exceeds %d bytes", errs.ErrUnsupported, path, max)
		}
		if err == nil || errors.Is(err, io.EOF) {
			break
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		return nil, fmt.Errorf("%w: decompress %s: %v", errs.ErrUnsupported, path, err)
	}
	return bytes.TrimRight(bytes.TrimPrefix(out, utf8BOM), "\r\n"), nil
}

func decompressZst(raw []byte, path string) ([]byte, error) {
	dec, err := zstd.NewReader(bytes.NewReader(raw), zstd.WithDecoderConcurrency(1), zstd.WithDecoderMaxMemory(128<<20))
	if err != nil {
		return nil, fmt.Errorf("%w: zstd init %s: %v", errs.ErrUnsupported, path, err)
	}
	defer dec.Close()
	limit := maxZstBytes
	out, err := io.ReadAll(io.LimitReader(dec, limit+1))
	if err != nil {
		return nil, fmt.Errorf("%w: decompress %s: %v", errs.ErrUnsupported, path, err)
	}
	if int64(len(out)) > limit {
		return nil, fmt.Errorf("%w: decompressed %s exceeds %d bytes", errs.ErrUnsupported, path, limit)
	}
	return out, nil
}

// injectedPrefixes mark harness-injected "user" messages that are not real user turns.
var injectedPrefixes = []string{"<environment_context>", "<user_instructions>", "# AGENTS.md",
	"<external_codex_apps_open_page>", "<permissions instructions>",
	"<turn_aborted>", "<recommended_plugins>", "<subagent_notification>",
	"<task-notification>", "<command-name>", "<command-message>", "<local-command-stdout>",
	"<skills_instructions>", "<tools>", "<codex_apps_client_time_context>"}

type line struct {
	Timestamp string          `json:"timestamp"`
	Ordinal   *int64          `json:"ordinal"`
	Type      string          `json:"type"`
	Payload   json.RawMessage `json:"payload"`
}

type sessionMeta struct {
	ID               string          `json:"id"`
	Timestamp        string          `json:"timestamp"`
	Cwd              string          `json:"cwd"`
	CLIVersion       string          `json:"cli_version"`
	HistoryBase      json.RawMessage `json:"history_base"`
	ParentThreadID   string          `json:"parent_thread_id"`
	AttachedParentID string          `json:"attached_thread_parent_id"`
}

// parent returns the parent thread of a subagent rollout (field name verified in Task 17).
func (m sessionMeta) parent() string {
	if m.ParentThreadID != "" {
		return m.ParentThreadID
	}
	return m.AttachedParentID
}

type textPart struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type item struct {
	Type        string     `json:"type"`
	Text        string     `json:"text"`
	Content     []textPart `json:"content"`
	SummaryText []string   `json:"summary_text"`
	RawContent  []string   `json:"raw_content"`
	Command     []string   `json:"command"`
	ParsedCmd   []struct {
		Cmd string `json:"cmd"`
	} `json:"parsed_cmd"`
	AggregatedOutput string `json:"aggregated_output"`
	ExitCode         *int   `json:"exit_code"`
	Status           string `json:"status"`
	Stdout           string `json:"stdout"`
	Changes          map[string]struct {
		Type string `json:"type"`
	} `json:"changes"`
	Server       string          `json:"server"`
	Tool         string          `json:"tool"`
	Arguments    json.RawMessage `json:"arguments"`
	Result       json.RawMessage `json:"result"`
	ContentItems []textPart      `json:"content_items"`
	Success      *bool           `json:"success"`
	Kind         string          `json:"kind"`
	Query        string          `json:"query"`
	Results      json.RawMessage `json:"results"`
}

type respItem struct {
	Type      string          `json:"type"`
	Role      string          `json:"role"`
	Content   []textPart      `json:"content"`
	Summary   []textPart      `json:"summary"`
	Name      string          `json:"name"`
	Arguments string          `json:"arguments"`
	Input     string          `json:"input"`
	CallID    string          `json:"call_id"`
	Output    json.RawMessage `json:"output"`
}

func (a *Adapter) Read(path string) (*ir.Session, error) {
	data, err := fsx.ReadStable(path)
	if err != nil {
		return nil, err
	}
	if IsZst(path) {
		data, err = decompressZst(data, path)
		if err != nil {
			return nil, err
		}
	}
	return parse(data, path)
}

func parse(data []byte, path string) (*ir.Session, error) {
	var lines []line
	for _, ln := range jsonl.Split(data) {
		var l line
		if err := json.Unmarshal(ln.Data, &l); err != nil {
			return nil, fmt.Errorf("%w: codex %s line %d: %v", errs.ErrUnsupported, path, ln.No, err)
		}
		lines = append(lines, l)
	}
	if len(lines) == 0 || lines[0].Type != "session_meta" {
		return nil, fmt.Errorf("%w: codex %s: first record is not session_meta", errs.ErrUnsupported, path)
	}
	var meta sessionMeta
	if err := json.Unmarshal(lines[0].Payload, &meta); err != nil {
		return nil, fmt.Errorf("%w: codex %s: bad session_meta: %v", errs.ErrUnsupported, path, err)
	}
	if hb := strings.TrimSpace(string(meta.HistoryBase)); hb != "" && hb != "null" && hb != "{}" {
		return nil, fmt.Errorf("%w: codex %s depends on an external history_base", errs.ErrUnsupported, path)
	}
	if p := meta.parent(); p != "" {
		return nil, fmt.Errorf("%w: codex %s is a subagent thread (parent %s)", errs.ErrUnsupported, path, p)
	}
	s := ir.NewSession(Name, meta.ID)
	s.Cwd = meta.Cwd
	if hasItems(lines) {
		if err := checkOrdinals(lines, path); err != nil {
			return nil, err
		}
		readPaginated(lines, s)
	} else {
		readLegacy(lines, s)
	}
	s.Finish()
	return s, nil
}

func payloadType(raw json.RawMessage) string {
	var p struct {
		Type string `json:"type"`
	}
	_ = json.Unmarshal(raw, &p)
	return p.Type
}

func hasItems(lines []line) bool {
	for _, l := range lines {
		if l.Type == "event_msg" && payloadType(l.Payload) == "item_completed" {
			return true
		}
	}
	return false
}

// checkOrdinals requires records that carry an ordinal to be consecutive.
func checkOrdinals(lines []line, path string) error {
	var prev *int64
	for i, l := range lines {
		if l.Ordinal == nil {
			continue
		}
		if prev != nil && *l.Ordinal != *prev+1 {
			return fmt.Errorf("%w: codex %s: ordinal jumps from %d to %d at record %d (incomplete paginated rollout)",
				errs.ErrUnsupported, path, *prev, *l.Ordinal, i)
		}
		prev = l.Ordinal
	}
	return nil
}

func joinText(parts []textPart) string {
	var out []string
	for _, p := range parts {
		if strings.TrimSpace(p.Text) != "" {
			out = append(out, p.Text)
		}
	}
	return strings.Join(out, "\n")
}

func joinStrings(primary, fallback []string) string {
	collect := func(src []string) string {
		var out []string
		for _, s := range src {
			if t := strings.TrimSpace(s); t != "" {
				out = append(out, t)
			}
		}
		return strings.Join(out, "\n\n")
	}
	if s := collect(primary); s != "" {
		return s
	}
	return collect(fallback)
}

func isInjected(text string) bool {
	t := strings.TrimSpace(text)
	for _, p := range injectedPrefixes {
		if strings.HasPrefix(t, p) {
			return true
		}
	}
	return false
}

func addUser(s *ir.Session, text string, ts time.Time) {
	switch {
	case isInjected(text):
		s.Losses.Add("ignored:injected_context", 1)
	case strings.TrimSpace(text) != "":
		s.Add(ir.Event{Kind: ir.KindMessage, Role: ir.RoleUser, Text: text, Time: ts})
	}
}

func addAssistant(s *ir.Session, text string, ts time.Time) {
	if strings.TrimSpace(text) != "" {
		s.Add(ir.Event{Kind: ir.KindMessage, Role: ir.RoleAssistant, Text: text, Time: ts})
	}
}

func addToolText(s *ir.Session, name, args, result string, isErr bool, ts time.Time) {
	s.Add(ir.Event{Kind: ir.KindMessage, Role: ir.RoleAssistant, Time: ts,
		Text: render.CallText(name, args) + "\n" + render.ResultText(name, result, isErr)})
	s.Losses.Add("tool_as_text", 1)
}

func readPaginated(lines []line, s *ir.Session) {
	for _, l := range lines {
		if l.Type != "event_msg" {
			continue
		}
		var env struct {
			Type string          `json:"type"`
			Item json.RawMessage `json:"item"`
		}
		if json.Unmarshal(l.Payload, &env) != nil || env.Type != "item_completed" {
			continue
		}
		var it item
		if err := json.Unmarshal(env.Item, &it); err != nil {
			s.Losses.Add("ignored:bad_item", 1)
			continue
		}
		ts := ir.ParseTime(l.Timestamp)
		switch it.Type {
		case "UserMessage":
			addUser(s, joinText(it.Content), ts)
		case "AgentMessage":
			addAssistant(s, joinText(it.Content), ts)
		case "Reasoning":
			if thought := joinStrings(it.SummaryText, it.RawContent); thought != "" {
				s.Add(ir.Event{Kind: ir.KindThinking, Text: thought, Time: ts})
			} else {
				s.Losses.Add("thinking", 1)
			}
		case "CommandExecution":
			cmd := strings.Join(it.Command, " ")
			if len(it.ParsedCmd) > 0 {
				parts := make([]string, len(it.ParsedCmd))
				for i, c := range it.ParsedCmd {
					parts[i] = c.Cmd
				}
				cmd = strings.Join(parts, "; ")
			}
			failed := it.Status == "failed" || (it.ExitCode != nil && *it.ExitCode != 0)
			addToolText(s, "shell", cmd, it.AggregatedOutput, failed, ts)
		case "McpToolCall":
			addToolText(s, it.Server+"."+it.Tool, string(it.Arguments), mcpResult(it.Result), it.Status == "failed", ts)
		case "Extension":
			addToolText(s, it.Kind, it.Query, string(it.Results), false, ts)
		case "FileChange":
			addToolText(s, "file_change", formatChanges(it.Changes), it.Stdout, it.Status == "failed", ts)
		case "WebSearch":
			addToolText(s, "web_search", it.Query, "", false, ts)
		case "Plan":
			addAssistant(s, it.Text, ts)
		case "DynamicToolCall":
			failed := it.Status == "failed" || (it.Success != nil && !*it.Success)
			addToolText(s, it.Tool, string(it.Arguments), joinText(it.ContentItems), failed, ts)
		case "ImageView":
			s.Losses.Add("image", 1)
		case "ContextCompaction":
			s.Losses.Add("compaction_omitted", 1)
		default:
			s.Losses.Add("ignored:item:"+it.Type, 1)
		}
	}
}

func formatChanges(changes map[string]struct {
	Type string `json:"type"`
}) string {
	paths := make([]string, 0, len(changes))
	for p := range changes {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	parts := make([]string, len(paths))
	for i, p := range paths {
		if t := changes[p].Type; t != "" {
			parts[i] = t + " " + p
		} else {
			parts[i] = p
		}
	}
	return strings.Join(parts, ", ")
}

func mcpResult(raw json.RawMessage) string {
	var r struct {
		Content []textPart `json:"content"`
	}
	if json.Unmarshal(raw, &r) == nil && len(r.Content) > 0 {
		return joinText(r.Content)
	}
	return string(raw)
}

func readLegacy(lines []line, s *ir.Session) {
	names := map[string]string{}
	for _, l := range lines {
		if l.Type != "response_item" {
			continue
		}
		var it respItem
		if err := json.Unmarshal(l.Payload, &it); err != nil {
			s.Losses.Add("ignored:bad_item", 1)
			continue
		}
		ts := ir.ParseTime(l.Timestamp)
		switch it.Type {
		case "message":
			switch it.Role {
			case "user":
				addUser(s, joinText(it.Content), ts)
			case "assistant":
				addAssistant(s, joinText(it.Content), ts)
			default:
				s.Losses.Add("ignored:system", 1)
			}
		case "reasoning":
			if thought := strings.TrimSpace(joinText(it.Summary)); thought != "" {
				s.Add(ir.Event{Kind: ir.KindThinking, Text: thought, Time: ts})
			} else {
				s.Losses.Add("thinking", 1)
			}
		case "function_call":
			args := it.Arguments
			if strings.TrimSpace(args) == "" {
				args = "{}"
			}
			names[it.CallID] = it.Name
			s.Add(ir.Event{Kind: ir.KindToolCall, ToolCallID: it.CallID, ToolName: it.Name, ArgsJSON: args, Time: ts})
		case "custom_tool_call":
			b, _ := json.Marshal(map[string]string{"input": it.Input})
			names[it.CallID] = it.Name
			s.Add(ir.Event{Kind: ir.KindToolCall, ToolCallID: it.CallID, ToolName: it.Name, ArgsJSON: string(b), Time: ts})
		case "function_call_output", "custom_tool_call_output":
			text, isErr := outputText(it.Output)
			s.Add(ir.Event{Kind: ir.KindToolResult, ToolCallID: it.CallID, ToolName: names[it.CallID], Text: text, IsError: isErr, Time: ts})
		default:
			s.Losses.Add("ignored:item:"+it.Type, 1)
		}
	}
}

// outputText handles plain strings, older JSON-wrapped strings and object outputs.
func outputText(raw json.RawMessage) (string, bool) {
	var str string
	if json.Unmarshal(raw, &str) == nil {
		var wrapped struct {
			Output   string `json:"output"`
			Metadata struct {
				ExitCode *int `json:"exit_code"`
			} `json:"metadata"`
		}
		if strings.HasPrefix(strings.TrimSpace(str), "{") && json.Unmarshal([]byte(str), &wrapped) == nil && wrapped.Output != "" {
			return wrapped.Output, wrapped.Metadata.ExitCode != nil && *wrapped.Metadata.ExitCode != 0
		}
		return str, false
	}
	var obj struct {
		Content string `json:"content"`
		Output  string `json:"output"`
		Success *bool  `json:"success"`
	}
	if json.Unmarshal(raw, &obj) == nil {
		t := obj.Content
		if t == "" {
			t = obj.Output
		}
		return t, obj.Success != nil && !*obj.Success
	}
	return string(raw), false
}
