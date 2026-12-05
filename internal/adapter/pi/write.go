package pi

import (
	"fmt"
	"path/filepath"
	"time"

	"github.com/KozekiUii/agent-session-bridge/internal/adapter"
	"github.com/KozekiUii/agent-session-bridge/internal/errs"
	"github.com/KozekiUii/agent-session-bridge/internal/fsx"
	"github.com/KozekiUii/agent-session-bridge/internal/ids"
	"github.com/KozekiUii/agent-session-bridge/internal/ir"
	"github.com/KozekiUii/agent-session-bridge/internal/jsonl"
)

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
		return adapter.WriteResult{}, fmt.Errorf("%w: pi target needs a working directory; pass --cwd", errs.ErrUsage)
	}
	id := ids.UUIDv7(now)
	utc := now.UTC()
	name := fmt.Sprintf("%s-%03dZ_%s.jsonl", utc.Format("2006-01-02T15-04-05"), utc.Nanosecond()/1e6, id)
	path := filepath.Join(a.sessionsDir(), EncodeDir(cwd), name)
	data, err := render(s, id, cwd, now)
	if err != nil {
		return adapter.WriteResult{}, err
	}
	if _, err := parse(data, path); err != nil {
		return adapter.WriteResult{}, fmt.Errorf("pi: generated session failed validation: %w", err)
	}
	res := adapter.WriteResult{ID: id, Path: path, Files: []string{path},
		ResumeHint: fmt.Sprintf(`cd "%s"; pi --session "%s"`, cwd, path)}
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
		model = "unknown"
	}
	used := map[string]bool{}
	newID := func() string {
		for {
			if h := ids.Hex(4); !used[h] {
				used[h] = true
				return h
			}
		}
	}
	infoID := newID()
	recs := []any{
		map[string]any{"type": "session", "version": 3, "id": id, "timestamp": ir.FormatTime(now), "cwd": cwd},
		map[string]any{"type": "session_info", "id": infoID, "parentId": nil, "timestamp": ir.FormatTime(now),
			"name": ir.FirstLine(s.DisplayTitle(), 80)},
	}
	parent := infoID
	for i, e := range s.Events {
		ms := stamps[i].UnixMilli()
		var msg map[string]any
		switch e.Kind {
		case ir.KindMessage:
			if e.Role == ir.RoleUser {
				msg = map[string]any{"role": "user", "content": []any{map[string]any{"type": "text", "text": e.Text}}, "timestamp": ms}
			} else {
				msg = assistantMsg(model, []any{map[string]any{"type": "text", "text": e.Text}}, "stop", ms)
			}
		case ir.KindToolCall:
			msg = assistantMsg(model, []any{map[string]any{"type": "toolCall", "id": e.ToolCallID, "name": e.ToolName,
				"arguments": jsonl.ObjectArgs(e.ArgsJSON)}}, "toolUse", ms)
		case ir.KindToolResult:
			msg = map[string]any{"role": "toolResult", "toolCallId": e.ToolCallID, "toolName": e.ToolName,
				"content": []any{map[string]any{"type": "text", "text": e.Text}}, "isError": e.IsError, "timestamp": ms}
		case ir.KindThinking:
			continue
		default:
			return nil, fmt.Errorf("pi writer: unexpected event kind %q at %d (app.Prepare must convert it)", e.Kind, i)
		}
		eid := newID()
		recs = append(recs, map[string]any{"type": "message", "id": eid, "parentId": parent,
			"timestamp": ir.FormatTime(stamps[i]), "message": msg})
		parent = eid
	}
	return jsonl.Marshal(recs)
}

func assistantMsg(model string, content []any, stop string, ms int64) map[string]any {
	zero := map[string]any{"input": 0, "output": 0, "cacheRead": 0, "cacheWrite": 0, "total": 0}
	return map[string]any{"role": "assistant", "content": content, "api": "asb-migrated", "provider": "asb",
		"model": model, "stopReason": stop, "timestamp": ms,
		"usage": map[string]any{"input": 0, "output": 0, "cacheRead": 0, "cacheWrite": 0, "totalTokens": 0, "cost": zero}}
}
