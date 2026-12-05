package agy

import (
	"bytes"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/KozekiUii/agent-session-bridge/internal/errs"
	"github.com/KozekiUii/agent-session-bridge/internal/ids"
	"github.com/KozekiUii/agent-session-bridge/internal/ir"
	"github.com/KozekiUii/agent-session-bridge/internal/pbwire"
)

const (
	stepStatusDone      = 3
	summaryStatusIdle   = 1
	trajectoryTypeCscd  = 4
	defaultCLIProjectID = "default-cli-project"
)

type EncodedStep struct {
	Idx      int
	StepType int
	Status   int
	Payload  []byte
	Metadata []byte
}

type EncodedTrajectory struct {
	ConvID            string
	TrajID            string
	WorkspaceURI      string
	ProjectID         string
	CreatedAt         time.Time
	UpdatedAt         time.Time
	LastUserInputAt   time.Time
	LastUserStepIndex int
	DecodedEvents     int
	Title             string
	Preview           string
	MainBlob          []byte
	RawSummary        []byte
	Steps             []EncodedStep
}

// EncodeSession encodes a prepared portable ir.Session into Antigravity's
// trajectory_metadata_blob, contiguous Step protobuf payloads, and summary protobuf.
func EncodeSession(s *ir.Session, v Variant, convID, trajID, cwd, projectID string, now time.Time) (*EncodedTrajectory, error) {
	if len(s.Events) == 0 {
		return nil, fmt.Errorf("%w: cannot encode empty session for %s", errs.ErrUnsupported, v.Name)
	}
	if strings.TrimSpace(cwd) == "" {
		return nil, fmt.Errorf("%w: %s target needs a working directory; pass --cwd", errs.ErrUsage, v.Name)
	}
	wsURI := PathToFileURI(cwd)
	rawWsURI := wsURI
	if v.Name == NameDesktop {
		wsURI = DesktopFileURI(cwd)
		rawWsURI = RawWorkspaceURI(cwd)
	}
	if wsURI == "" {
		return nil, fmt.Errorf("%w: %s target needs an absolute working directory path, got %q", errs.ErrUsage, v.Name, cwd)
	}
	if convID == "" || trajID == "" {
		return nil, fmt.Errorf("agy encoder: convID and trajID must be non-empty")
	}
	if now.IsZero() {
		now = time.Now()
	}
	base := s.CreatedAt
	if base.IsZero() {
		base = now
	}
	stamps := ir.Stamps(s.Events, base)
	createdAt := stamps[0].UTC()
	updatedAt := stamps[len(stamps)-1].UTC()

	wsMsg := pbwire.AppendString(nil, 1, rawWsURI)
	var mainBlob []byte
	mainBlob = pbwire.AppendMessage(mainBlob, 1, wsMsg)
	mainBlob = pbwire.AppendTimestamp(mainBlob, 2, createdAt)
	mainBlob = pbwire.AppendString(mainBlob, 3, trajID)
	mainBlob = pbwire.AppendString(mainBlob, 6, convID)
	mainBlob = pbwire.AppendString(mainBlob, 7, wsURI)
	if projectID != "" {
		mainBlob = pbwire.AppendString(mainBlob, 18, projectID)
	}

	var steps []EncodedStep
	toolCalls := map[string][]byte{}
	toolArgs := map[string]string{}
	lastUserIdx := -1
	decodedEvents := 0
	var lastUserAt time.Time
	var preview string

	for i := 0; i < len(s.Events); {
		e := s.Events[i]
		switch {
		case e.Kind == ir.KindCompaction:
			if strings.TrimSpace(e.Text) == "" {
				i++
				continue
			}
			idx := len(steps)
			ts := stamps[i]
			meta := encodeStepMetadata(trajID, convID, idx, ts, nil)
			var body114 []byte
			body114 = pbwire.AppendString(body114, 1, e.Text)
			body114 = pbwire.AppendString(body114, 3, asbCompactionSource)
			payload := encodeStepEnvelope(stepTypeSystemMessage, stepStatusDone, meta, 114, body114)
			steps = append(steps, EncodedStep{
				Idx:      idx,
				StepType: stepTypeSystemMessage,
				Status:   stepStatusDone,
				Payload:  payload,
				Metadata: meta,
			})
			decodedEvents++
			i++

		case e.Kind == ir.KindMessage && e.Role == ir.RoleUser:
			idx := len(steps)
			ts := stamps[i]
			meta := encodeStepMetadata(trajID, convID, idx, ts, nil)
			var body19 []byte
			body19 = pbwire.AppendString(body19, 2, e.Text)
			body19 = pbwire.AppendMessage(body19, 3, pbwire.AppendString(nil, 1, e.Text))
			body19 = pbwire.AppendString(body19, 19, ids.UUIDv4())
			payload := encodeStepEnvelope(stepTypeUserInput, stepStatusDone, meta, 19, body19)
			steps = append(steps, EncodedStep{
				Idx:      idx,
				StepType: stepTypeUserInput,
				Status:   stepStatusDone,
				Payload:  payload,
				Metadata: meta,
			})
			lastUserIdx = idx
			lastUserAt = ts
			if preview == "" {
				preview = ir.FirstLine(e.Text, 120)
			}
			if strings.TrimSpace(e.Text) != "" {
				decodedEvents++
			}
			i++

		case e.Kind == ir.KindThinking || (e.Kind == ir.KindMessage && e.Role == ir.RoleAssistant) || e.Kind == ir.KindToolCall:
			idx := len(steps)
			ts := stamps[i]
			var thoughts []string
			for i < len(s.Events) && s.Events[i].Kind == ir.KindThinking {
				if t := strings.TrimSpace(s.Events[i].Text); t != "" {
					thoughts = append(thoughts, t)
				}
				i++
			}
			thinkingText := strings.Join(thoughts, "\n\n")
			var respText string
			if i < len(s.Events) && s.Events[i].Kind == ir.KindMessage && s.Events[i].Role == ir.RoleAssistant {
				respText = s.Events[i].Text
				i++
			}
			var stepCalls []ir.Event
			for i < len(s.Events) && s.Events[i].Kind == ir.KindToolCall {
				stepCalls = append(stepCalls, s.Events[i])
				i++
			}
			if thinkingText == "" && strings.TrimSpace(respText) == "" && len(stepCalls) == 0 {
				continue
			}
			var f20 []byte
			if strings.TrimSpace(respText) != "" {
				f20 = pbwire.AppendString(f20, 1, respText)
				decodedEvents++
			}
			if thinkingText != "" {
				f20 = pbwire.AppendString(f20, 3, thinkingText)
				decodedEvents++
			}
			msgID := "asb_msg_" + ids.Hex(16)
			f20 = pbwire.AppendString(f20, 6, msgID)
			for _, tc := range stepCalls {
				args := strings.TrimSpace(tc.ArgsJSON)
				if args == "" {
					args = "{}"
				}
				tcBytes := encodeToolCall(tc.ToolCallID, tc.ToolName, args)
				toolCalls[tc.ToolCallID] = tcBytes
				toolArgs[tc.ToolCallID] = args
				f20 = pbwire.AppendMessage(f20, 7, tcBytes)
				if tc.ToolCallID != "" && tc.ToolName != "" {
					decodedEvents++
				}
			}
			if strings.TrimSpace(respText) != "" {
				f20 = pbwire.AppendString(f20, 8, respText)
			}
			if thinkingText != "" {
				f20 = pbwire.AppendMessage(f20, 11, pbwire.AppendVarint(nil, 1, 1))
			}
			f20 = pbwire.AppendVarint(f20, 12, 2)
			f20 = pbwire.AppendString(f20, 15, msgID)
			meta := encodeStepMetadata(trajID, convID, idx, ts, nil)
			payload := encodeStepEnvelope(stepTypePlannerResponse, stepStatusDone, meta, 20, f20)
			steps = append(steps, EncodedStep{
				Idx:      idx,
				StepType: stepTypePlannerResponse,
				Status:   stepStatusDone,
				Payload:  payload,
				Metadata: meta,
			})

		case e.Kind == ir.KindToolResult:
			idx := len(steps)
			ts := stamps[i]
			status := stepStatusDone
			if e.IsError {
				status = stepStatusError
			}
			linked := toolCalls[e.ToolCallID]
			args := toolArgs[e.ToolCallID]
			if len(linked) == 0 {
				name := e.ToolName
				if name == "" {
					name = "tool"
				}
				args = "{}"
				linked = encodeToolCall(e.ToolCallID, name, args)
			}
			meta := encodeStepMetadata(trajID, convID, idx, ts, linked)
			body140 := encodeGenericToolBody(args, e.Text)
			payload := encodeStepEnvelope(stepTypeGenericTool, status, meta, 140, body140)
			steps = append(steps, EncodedStep{
				Idx:      idx,
				StepType: stepTypeGenericTool,
				Status:   status,
				Payload:  payload,
				Metadata: meta,
			})
			if e.ToolCallID != "" {
				decodedEvents++
			}
			i++

		default:
			return nil, fmt.Errorf("agy encoder: unexpected event kind %q at %d (app.Prepare must convert it)", e.Kind, i)
		}
	}

	title := ir.FirstLine(s.DisplayTitle(), 80)
	if preview == "" {
		preview = title
	}
	if lastUserAt.IsZero() {
		lastUserAt = updatedAt
	}

	var rawSummary []byte
	rawSummary = pbwire.AppendString(rawSummary, 1, title)
	rawSummary = pbwire.AppendVarint(rawSummary, 2, uint64(len(steps)))
	rawSummary = pbwire.AppendTimestamp(rawSummary, 3, updatedAt)
	rawSummary = pbwire.AppendString(rawSummary, 4, trajID)
	rawSummary = pbwire.AppendVarint(rawSummary, 5, summaryStatusIdle)
	rawSummary = pbwire.AppendTimestamp(rawSummary, 7, createdAt)
	rawSummary = pbwire.AppendMessage(rawSummary, 9, wsMsg)
	rawSummary = pbwire.AppendTimestamp(rawSummary, 10, lastUserAt)
	if preview != "" {
		rawSummary = pbwire.AppendMessage(rawSummary, 15, pbwire.AppendString(nil, 1, preview))
	}
	if lastUserIdx >= 0 {
		rawSummary = pbwire.AppendVarint(rawSummary, 16, uint64(lastUserIdx))
	}
	rawSummary = pbwire.AppendMessage(rawSummary, 17, mainBlob)
	rawSummary = pbwire.AppendVarint(rawSummary, 22, trajectoryTypeCscd)

	return &EncodedTrajectory{
		ConvID:            convID,
		TrajID:            trajID,
		WorkspaceURI:      wsURI,
		ProjectID:         projectID,
		CreatedAt:         createdAt,
		UpdatedAt:         updatedAt,
		LastUserInputAt:   lastUserAt,
		LastUserStepIndex: lastUserIdx,
		DecodedEvents:     decodedEvents,
		Title:             title,
		Preview:           preview,
		MainBlob:          mainBlob,
		RawSummary:        rawSummary,
		Steps:             steps,
	}, nil
}

// AppendSummaryProtoEntry validates an existing *_summaries_proto.pb buffer,
// confirms convID is not already present in outer map field 1, and appends a new
// map entry without altering any existing entries or unknown outer fields.
func AppendSummaryProtoEntry(existing []byte, convID string, rawSummary []byte) ([]byte, error) {
	if convID == "" {
		return nil, fmt.Errorf("agy summary proto: empty conversation ID")
	}
	if len(existing) > 0 {
		fields, err := pbwire.Decode(existing)
		if err != nil {
			return nil, fmt.Errorf("decode summary proto cache: %w", err)
		}
		for _, f := range fields {
			if f.Num != 1 {
				continue
			}
			if f.Type != pbwire.WireBytes {
				return nil, fmt.Errorf("%w: summary proto cache field 1 has wire type %d (want bytes)", errs.ErrUnsupported, f.Type)
			}
			ef, err := pbwire.Decode(f.Bytes)
			if err != nil {
				return nil, fmt.Errorf("decode summary proto cache entry: %w", err)
			}
			if k, ok := pbwire.FirstString(ef, 1); ok && k == convID {
				return nil, fmt.Errorf("%w: conversation %s already exists in summary proto cache", errs.ErrExists, convID)
			}
		}
	}
	var entry []byte
	entry = pbwire.AppendString(entry, 1, convID)
	entry = pbwire.AppendBytes(entry, 2, rawSummary)

	out := make([]byte, 0, len(existing)+len(entry)+8)
	out = append(out, existing...)
	out = pbwire.AppendMessage(out, 1, entry)
	return out, nil
}

func encodeStepMetadata(trajID, convID string, idx int, ts time.Time, linkedCall []byte) []byte {
	var meta []byte
	meta = pbwire.AppendTimestamp(meta, 1, ts)
	if len(linkedCall) > 0 {
		meta = pbwire.AppendMessage(meta, 4, linkedCall)
	}
	var f20 []byte
	f20 = pbwire.AppendString(f20, 1, trajID)
	f20 = pbwire.AppendVarint(f20, 2, uint64(idx))
	f20 = pbwire.AppendString(f20, 4, convID)
	meta = pbwire.AppendMessage(meta, 20, f20)
	return meta
}

func encodeStepEnvelope(stepType, status int, meta []byte, bodyField uint32, body []byte) []byte {
	var p []byte
	p = pbwire.AppendVarint(p, 1, uint64(stepType))
	p = pbwire.AppendVarint(p, 4, uint64(status))
	p = pbwire.AppendMessage(p, 5, meta)
	if bodyField > 0 && len(body) > 0 {
		p = pbwire.AppendMessage(p, bodyField, body)
	}
	return p
}

func encodeToolCall(id, name, argsJSON string) []byte {
	var tc []byte
	tc = pbwire.AppendString(tc, 1, id)
	tc = pbwire.AppendString(tc, 2, name)
	tc = pbwire.AppendString(tc, 3, argsJSON)
	return tc
}

func encodeGenericToolBody(argsJSON, resultText string) []byte {
	var body []byte
	var obj map[string]json.RawMessage
	if json.Unmarshal([]byte(argsJSON), &obj) == nil && len(obj) > 0 {
		keys := make([]string, 0, len(obj))
		for k := range obj {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			var compacted bytes.Buffer
			val := string(obj[k])
			if json.Compact(&compacted, obj[k]) == nil {
				val = compacted.String()
			}
			var kv []byte
			kv = pbwire.AppendString(kv, 1, k)
			kv = pbwire.AppendString(kv, 2, val)
			body = pbwire.AppendMessage(body, 1, kv)
		}
	}
	res := pbwire.AppendString(nil, 1, resultText)
	body = pbwire.AppendMessage(body, 2, res)
	return body
}
