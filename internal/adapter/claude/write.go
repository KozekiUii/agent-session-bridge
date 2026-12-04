package claude

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/KozekiUii/agent-session-bridge/internal/adapter"
	"github.com/KozekiUii/agent-session-bridge/internal/errs"
	"github.com/KozekiUii/agent-session-bridge/internal/fsx"
	"github.com/KozekiUii/agent-session-bridge/internal/ids"
	"github.com/KozekiUii/agent-session-bridge/internal/ir"
	"github.com/KozekiUii/agent-session-bridge/internal/jsonl"
)

func (a *Adapter) Write(s *ir.Session, opt adapter.WriteOptions) (adapter.WriteResult, error) {
	cwd := opt.Cwd
	if cwd == "" {
		cwd = s.Cwd
	}
	if cwd == "" {
		return adapter.WriteResult{}, fmt.Errorf("%w: claude target needs a working directory; pass --cwd", errs.ErrUsage)
	}
	id := ids.UUIDv4()
	path := filepath.Join(a.projectsDir(), EncodeDir(cwd), id+".jsonl")
	data, err := render(s, id, cwd, opt.Now)
	if err != nil {
		return adapter.WriteResult{}, err
	}
	if _, err := parse(data, path); err != nil {
		return adapter.WriteResult{}, fmt.Errorf("claude: generated transcript failed validation: %w", err)
	}
	res := adapter.WriteResult{ID: id, Path: path, Files: []string{path},
		ResumeHint: fmt.Sprintf(`cd "%s"; claude --resume %s`, cwd, id)}
	if opt.DryRun {
		return res, nil
	}
	if err := fsx.PublishNoClobber(path, data); err != nil {
		return adapter.WriteResult{}, err
	}
	return res, nil
}

func render(s *ir.Session, id, cwd string, now time.Time) ([]byte, error) {
	base := s.CreatedAt
	if base.IsZero() {
		base = now
	}
	stamps := ir.Stamps(s.Events, base)
	model := s.Model
	if model == "" {
		model = "asb-migrated"
	}
	recs := make([]any, 0, len(s.Events))
	var parent any // nil marshals to JSON null for the root record
	for i, e := range s.Events {
		u := ids.UUIDv4()
		rec := map[string]any{"parentUuid": parent, "isSidechain": false, "userType": "external",
			"entrypoint": "cli", "cwd": cwd, "sessionId": id, "version": writerVersion,
			"uuid": u, "timestamp": ir.FormatTime(stamps[i])}
		switch e.Kind {
		case ir.KindMessage:
			if e.Role == ir.RoleUser {
				rec["type"] = "user"
				rec["message"] = map[string]any{"role": "user", "content": e.Text}
			} else {
				rec["type"] = "assistant"
				rec["message"] = assistantMessage(model, map[string]any{"type": "text", "text": e.Text}, "end_turn")
			}
		case ir.KindToolCall:
			rec["type"] = "assistant"
			rec["message"] = assistantMessage(model, map[string]any{"type": "tool_use", "id": e.ToolCallID,
				"name": e.ToolName, "input": objectArgs(e.ArgsJSON)}, "tool_use")
		case ir.KindToolResult:
			rec["type"] = "user"
			rec["message"] = map[string]any{"role": "user", "content": []any{map[string]any{
				"type": "tool_result", "tool_use_id": e.ToolCallID, "content": e.Text, "is_error": e.IsError}}}
		default:
			return nil, fmt.Errorf("claude writer: unexpected event kind %q at %d (app.Prepare must convert it)", e.Kind, i)
		}
		recs = append(recs, rec)
		parent = u
	}
	return jsonl.Marshal(recs)
}

func assistantMessage(model string, block map[string]any, stop string) map[string]any {
	return map[string]any{"id": "msg_asb_" + ids.Hex(12), "type": "message", "role": "assistant",
		"model": model, "content": []any{block}, "stop_reason": stop, "stop_sequence": nil,
		"usage": map[string]any{"input_tokens": 0, "output_tokens": 0}}
}

// objectArgs returns args as a JSON object, wrapping non-object values as {"input": ...}.
func objectArgs(args string) json.RawMessage {
	t := strings.TrimSpace(args)
	if strings.HasPrefix(t, "{") && json.Valid([]byte(t)) {
		return json.RawMessage(t)
	}
	b, _ := json.Marshal(map[string]string{"input": args})
	return b
}
