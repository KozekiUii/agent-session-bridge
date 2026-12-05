// Package agy reads Antigravity Desktop and CLI conversation databases.
package agy

import (
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/KozekiUii/agent-session-bridge/internal/errs"
	"github.com/KozekiUii/agent-session-bridge/internal/ir"
	"github.com/KozekiUii/agent-session-bridge/internal/pbwire"
)

const (
	stepTypeUserInput       = 14
	stepTypePlannerResponse = 15
	stepTypeSystemMessage   = 101
	stepTypeGenericTool     = 132
	stepStatusError         = 7
	asbCompactionSource     = "asb_compaction"
)

type StepRow struct {
	Idx        int
	StepType   int
	Status     int
	StepFormat int
	Payload    []byte
	Metadata   []byte
}

type TrajMeta struct {
	TrajectoryType int
	Source         int
	MainBlob       []byte
}

// DecodeTrajectoryBlob parses trajectory_metadata_blob (id='main'), extracting
// the workspace path (f7, fallback f1.f1) and creation timestamp (f2).
func DecodeTrajectoryBlob(blob []byte) (cwd string, created time.Time, err error) {
	if len(blob) == 0 {
		return "", time.Time{}, nil
	}
	fields, err := pbwire.Decode(blob)
	if err != nil {
		return "", time.Time{}, fmt.Errorf("decode trajectory metadata blob: %w", err)
	}
	for _, b := range pbwire.AllBytes(fields, 7) {
		if p := FileURIToPath(string(b)); p != "" {
			cwd = p
			break
		}
	}
	if cwd == "" {
		for _, b := range pbwire.AllBytes(fields, 1) {
			sub, serr := pbwire.Decode(b)
			if serr != nil {
				continue
			}
			if u, ok := pbwire.FirstString(sub, 1); ok {
				if p := FileURIToPath(u); p != "" {
					cwd = p
					break
				}
			}
		}
	}
	if tsRaw, ok := pbwire.FirstBytes(fields, 2); ok {
		created, err = pbwire.DecodeTimestamp(tsRaw)
		if err != nil {
			return "", time.Time{}, fmt.Errorf("decode trajectory created timestamp: %w", err)
		}
	}
	return cwd, created, nil
}

// DecodeSteps converts ordered SQLite step rows into a portable ir.Session.
func DecodeSteps(tool, id string, meta TrajMeta, rows []StepRow) (*ir.Session, error) {
	s := ir.NewSession(tool, id)
	if len(meta.MainBlob) > 0 {
		cwd, created, err := DecodeTrajectoryBlob(meta.MainBlob)
		if err != nil {
			return nil, err
		}
		s.Cwd = cwd
		if !created.IsZero() {
			s.CreatedAt = created
			s.UpdatedAt = created
		}
	}
	for i, row := range rows {
		if row.Idx != i {
			return nil, fmt.Errorf("%w: agy step index gap at position %d (got idx %d)", errs.ErrUnsupported, i, row.Idx)
		}
		if row.StepFormat != 0 {
			return nil, fmt.Errorf("%w: agy step %d has unsupported step_format %d", errs.ErrUnsupported, row.Idx, row.StepFormat)
		}
		fields, err := pbwire.Decode(row.Payload)
		if err != nil {
			return nil, fmt.Errorf("decode agy step %d payload: %w", row.Idx, err)
		}
		if !matchHeaderVarint(fields, 1, row.StepType) {
			return nil, fmt.Errorf("%w: agy step %d type mismatch (row=%d)", errs.ErrUnsupported, row.Idx, row.StepType)
		}
		if !matchHeaderVarint(fields, 4, row.Status) {
			return nil, fmt.Errorf("%w: agy step %d status mismatch (row=%d)", errs.ErrUnsupported, row.Idx, row.Status)
		}

		stepTime, linkedCall, err := decodeStepMetadata(fields, row.Metadata)
		if err != nil {
			return nil, fmt.Errorf("decode agy step %d metadata: %w", row.Idx, err)
		}

		switch row.StepType {
		case stepTypeUserInput:
			if err := decodeUserInput(s, fields, stepTime); err != nil {
				return nil, fmt.Errorf("decode agy step %d user input: %w", row.Idx, err)
			}
		case stepTypePlannerResponse:
			if err := decodePlannerResponse(s, fields, stepTime); err != nil {
				return nil, fmt.Errorf("decode agy step %d planner response: %w", row.Idx, err)
			}
		case stepTypeSystemMessage:
			if err := decodeSystemMessage(s, fields, stepTime); err != nil {
				return nil, fmt.Errorf("decode agy step %d system message: %w", row.Idx, err)
			}
		case stepTypeGenericTool:
			if err := decodeGenericTool(s, fields, linkedCall, row.Status == stepStatusError, stepTime); err != nil {
				return nil, fmt.Errorf("decode agy step %d tool result: %w", row.Idx, err)
			}
		default:
			s.Losses.Add(fmt.Sprintf("opaque:agy-step-%d", row.StepType), 1)
		}
	}
	s.Finish()
	return s, nil
}

func decodeStepMetadata(payloadFields []pbwire.Field, rowMeta []byte) (time.Time, []byte, error) {
	var ts time.Time
	var linkedCall []byte
	parseMeta := func(raw []byte) error {
		if len(raw) == 0 {
			return nil
		}
		mf, err := pbwire.Decode(raw)
		if err != nil {
			return err
		}
		if ts.IsZero() {
			if tb, ok := pbwire.FirstBytes(mf, 1); ok {
				t, err := pbwire.DecodeTimestamp(tb)
				if err != nil {
					return err
				}
				ts = t
			}
		}
		if len(linkedCall) == 0 {
			if tc, ok := pbwire.FirstBytes(mf, 4); ok && len(tc) > 0 {
				linkedCall = tc
			}
		}
		return nil
	}
	if f5, ok := pbwire.FirstBytes(payloadFields, 5); ok {
		if err := parseMeta(f5); err != nil {
			return time.Time{}, nil, err
		}
	}
	if ts.IsZero() || len(linkedCall) == 0 {
		if err := parseMeta(rowMeta); err != nil {
			return time.Time{}, nil, err
		}
	}
	return ts, linkedCall, nil
}

func decodeUserInput(s *ir.Session, fields []pbwire.Field, ts time.Time) error {
	raw, ok := pbwire.FirstBytes(fields, 19)
	if !ok || len(raw) == 0 {
		return nil
	}
	f19, err := pbwire.Decode(raw)
	if err != nil {
		return err
	}
	txt, _ := pbwire.FirstString(f19, 2)
	if strings.TrimSpace(txt) == "" {
		var parts []string
		for _, itemRaw := range pbwire.AllBytes(f19, 3) {
			item, err := pbwire.Decode(itemRaw)
			if err != nil {
				return err
			}
			if seg, ok := pbwire.FirstString(item, 1); ok && strings.TrimSpace(seg) != "" {
				parts = append(parts, seg)
			}
		}
		txt = strings.Join(parts, "\n")
	}
	if strings.TrimSpace(txt) != "" {
		s.Add(ir.Event{Kind: ir.KindMessage, Role: ir.RoleUser, Text: txt, Time: ts})
	}
	return nil
}

func decodeSystemMessage(s *ir.Session, fields []pbwire.Field, ts time.Time) error {
	raw, ok := pbwire.FirstBytes(fields, 114)
	if !ok || len(raw) == 0 {
		s.Losses.Add("opaque:agy-step-101", 1)
		return nil
	}
	f114, err := pbwire.Decode(raw)
	if err != nil {
		return err
	}
	src, _ := pbwire.FirstString(f114, 3)
	txt, _ := pbwire.FirstString(f114, 1)
	if src == asbCompactionSource && strings.TrimSpace(txt) != "" {
		s.Add(ir.Event{Kind: ir.KindCompaction, Text: txt, Time: ts})
		return nil
	}
	s.Losses.Add("opaque:agy-step-101", 1)
	return nil
}

func decodePlannerResponse(s *ir.Session, fields []pbwire.Field, ts time.Time) error {
	raw, ok := pbwire.FirstBytes(fields, 20)
	if !ok || len(raw) == 0 {
		return nil
	}
	f20, err := pbwire.Decode(raw)
	if err != nil {
		return err
	}
	// Preserve readable thinking text (f20.f3) for targets with native foldable
	// thought sections, while never copying opaque provider signatures (f20.f14).
	if thought, ok := pbwire.FirstString(f20, 3); ok && strings.TrimSpace(thought) != "" && utf8.ValidString(thought) {
		s.Add(ir.Event{Kind: ir.KindThinking, Text: thought, Time: ts})
	} else if hasNonEmptyBytes(f20, 3) || hasNonEmptyBytes(f20, 14) {
		s.Losses.Add("thinking", 1)
	}
	txt, _ := pbwire.FirstString(f20, 1)
	if strings.TrimSpace(txt) == "" {
		txt, _ = pbwire.FirstString(f20, 8)
	}
	if strings.TrimSpace(txt) != "" {
		s.Add(ir.Event{Kind: ir.KindMessage, Role: ir.RoleAssistant, Text: txt, Time: ts})
	}
	for _, tcRaw := range pbwire.AllBytes(f20, 7) {
		callID, name, argsJSON, err := decodeToolCall(tcRaw)
		if err != nil {
			return err
		}
		if callID == "" || name == "" {
			continue
		}
		if strings.TrimSpace(argsJSON) == "" {
			argsJSON = "{}"
		}
		s.Add(ir.Event{Kind: ir.KindToolCall, ToolCallID: callID, ToolName: name, ArgsJSON: argsJSON, Time: ts})
	}
	return nil
}

func decodeGenericTool(s *ir.Session, fields []pbwire.Field, linkedCall []byte, isErr bool, ts time.Time) error {
	if len(linkedCall) == 0 {
		s.Losses.Add("opaque:agy-step-132-unlinked", 1)
		return nil
	}
	callID, toolName, _, err := decodeToolCall(linkedCall)
	if err != nil {
		return err
	}
	if callID == "" {
		s.Losses.Add("opaque:agy-step-132-unlinked", 1)
		return nil
	}
	var resText string
	if raw140, ok := pbwire.FirstBytes(fields, 140); ok && len(raw140) > 0 {
		f140, err := pbwire.Decode(raw140)
		if err != nil {
			return err
		}
		if raw2, ok := pbwire.FirstBytes(f140, 2); ok && len(raw2) > 0 {
			f2, err := pbwire.Decode(raw2)
			if err != nil {
				return err
			}
			resText, _ = pbwire.FirstString(f2, 1)
		}
	}
	s.Add(ir.Event{
		Kind:       ir.KindToolResult,
		ToolCallID: callID,
		ToolName:   toolName,
		Text:       resText,
		IsError:    isErr,
		Time:       ts,
	})
	return nil
}

func decodeToolCall(raw []byte) (id, name, argsJSON string, err error) {
	fields, err := pbwire.Decode(raw)
	if err != nil {
		return "", "", "", err
	}
	id, _ = pbwire.FirstString(fields, 1)
	name, _ = pbwire.FirstString(fields, 2)
	argsJSON, _ = pbwire.FirstString(fields, 3)
	return id, name, argsJSON, nil
}

func matchHeaderVarint(fields []pbwire.Field, num uint32, want int) bool {
	if want < 0 {
		return false
	}
	found := false
	for _, f := range fields {
		if f.Num != num {
			continue
		}
		if f.Type != pbwire.WireVarint {
			return false
		}
		if f.Varint != uint64(want) {
			return false
		}
		found = true
	}
	return found || want == 0
}

func hasNonEmptyBytes(fields []pbwire.Field, num uint32) bool {
	for _, b := range pbwire.AllBytes(fields, num) {
		if len(b) > 0 {
			return true
		}
	}
	return false
}
