package codex

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/KozekiUii/agent-session-bridge/internal/adapter"
	"github.com/KozekiUii/agent-session-bridge/internal/errs"
	"github.com/KozekiUii/agent-session-bridge/internal/fsx"
	"github.com/KozekiUii/agent-session-bridge/internal/ids"
	"github.com/KozekiUii/agent-session-bridge/internal/ir"
	"github.com/KozekiUii/agent-session-bridge/internal/jsonl"
)

const indexTimeLayout = "2006-01-02T15:04:05.0000000Z"

func (a *Adapter) Write(s *ir.Session, opt adapter.WriteOptions) (adapter.WriteResult, error) {
	now := opt.Now
	if now.IsZero() {
		now = time.Now()
	}
	cwd := opt.Cwd
	if cwd == "" {
		cwd = s.Cwd
	}
	if cwd == "" {
		return adapter.WriteResult{}, fmt.Errorf("%w: codex target needs a working directory; pass --cwd", errs.ErrUsage)
	}
	id := ids.UUIDv7(now)
	local := now.Local()
	path := filepath.Join(a.home, "sessions", local.Format("2006"), local.Format("01"), local.Format("02"),
		"rollout-"+local.Format("2006-01-02T15-04-05")+"-"+id+".jsonl")
	data, err := renderRollout(s, id, cwd, now)
	if err != nil {
		return adapter.WriteResult{}, err
	}
	if _, err := parse(data, path); err != nil {
		return adapter.WriteResult{}, fmt.Errorf("codex: generated rollout failed validation: %w", err)
	}
	res := adapter.WriteResult{ID: id, Path: path, Files: []string{path, a.indexPath()},
		ResumeHint: fmt.Sprintf(`cd "%s"; codex resume %s`, cwd, id)}
	if opt.DryRun {
		return res, nil
	}
	if err := fsx.PublishNoClobber(path, data); err != nil {
		return adapter.WriteResult{}, err
	}
	line, _ := json.Marshal(map[string]string{"id": id, "thread_name": ir.FirstLine(s.DisplayTitle(), 80),
		"updated_at": now.UTC().Format(indexTimeLayout)})
	if err := fsx.AppendLine(a.indexPath(), line); err != nil {
		os.Remove(path)
		return adapter.WriteResult{}, fmt.Errorf("codex: register %s in %s failed, rollout removed: %w", id, a.indexPath(), err)
	}
	return res, nil
}

// renderRollout is not named render: read.go imports the render package.
func renderRollout(s *ir.Session, id, cwd string, now time.Time) ([]byte, error) {
	base := s.CreatedAt
	if base.IsZero() {
		base = now
	}
	stamps := ir.Stamps(s.Events, base)
	rec := func(t time.Time, typ string, payload any) map[string]any {
		return map[string]any{"timestamp": ir.FormatTime(t), "type": typ, "payload": payload}
	}
	text := func(kind, s string) []any { return []any{map[string]any{"type": kind, "text": s}} }
	recs := []any{rec(now, "session_meta", map[string]any{"id": id, "timestamp": ir.FormatTime(now), "cwd": cwd,
		"originator": "asb", "cli_version": writerCLIVersion, "source": "cli", "model_provider": "openai"})}
	for i, e := range s.Events {
		t := stamps[i]
		switch e.Kind {
		case ir.KindMessage:
			if e.Role == ir.RoleUser {
				recs = append(recs,
					rec(t, "response_item", map[string]any{"type": "message", "role": "user", "content": text("input_text", e.Text)}),
					rec(t, "event_msg", map[string]any{"type": "user_message", "message": e.Text, "images": []any{}}))
			} else {
				recs = append(recs,
					rec(t, "response_item", map[string]any{"type": "message", "role": "assistant", "content": text("output_text", e.Text)}),
					rec(t, "event_msg", map[string]any{"type": "agent_message", "message": e.Text}))
			}
		case ir.KindToolCall:
			recs = append(recs, rec(t, "response_item", map[string]any{"type": "function_call", "name": e.ToolName,
				"arguments": e.ArgsJSON, "call_id": e.ToolCallID}))
		case ir.KindToolResult:
			recs = append(recs, rec(t, "response_item", map[string]any{"type": "function_call_output",
				"call_id": e.ToolCallID, "output": e.Text}))
		case ir.KindThinking:
			continue
		default:
			return nil, fmt.Errorf("codex writer: unexpected event kind %q at %d (app.Prepare must convert it)", e.Kind, i)
		}
	}
	return jsonl.Marshal(recs)
}
