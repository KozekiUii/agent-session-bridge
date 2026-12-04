// Package pairing makes tool calls and results well-formed before a native
// write, because Anthropic/OpenAI style replays reject unmatched tool calls.
package pairing

import (
	"fmt"
	"sort"

	"github.com/KozekiUii/agent-session-bridge/internal/ir"
)

const MissingResultText = "(no tool result was recorded; added by asb during migration)"

// Repair returns a copy of events where every call has exactly one following
// result inside the same user turn. Changes are counted in losses.
func Repair(events []ir.Event, losses ir.Losses) []ir.Event {
	seen := map[string]int{}
	var out, seg []ir.Event
	flush := func() {
		out = append(out, repairSegment(seg, losses, seen)...)
		seg = nil
	}
	for _, e := range events {
		if (e.Kind == ir.KindMessage && e.Role == ir.RoleUser) || e.Kind == ir.KindCompaction {
			flush()
			out = append(out, e)
			continue
		}
		seg = append(seg, e)
	}
	flush()
	return out
}

func repairSegment(seg []ir.Event, losses ir.Losses, seen map[string]int) []ir.Event {
	if len(seg) == 0 {
		return nil
	}
	evs := append([]ir.Event(nil), seg...)
	origOf := map[string]string{} // final call ID -> original call ID
	for i := range evs {
		if evs[i].Kind != ir.KindToolCall {
			continue
		}
		orig := evs[i].ToolCallID
		if n := seen[orig]; n > 0 {
			cand := fmt.Sprintf("%s_dup%d", orig, n)
			for seen[cand] > 0 {
				n++
				cand = fmt.Sprintf("%s_dup%d", orig, n)
			}
			evs[i].ToolCallID = cand
			seen[cand]++
			losses.Add("duplicate_id", 1)
		}
		seen[orig]++
		origOf[evs[i].ToolCallID] = orig
	}
	matches := func(final, ref string) bool { return final == ref || origOf[final] == ref }

	var out []ir.Event
	var open []string // final IDs awaiting a result, in call order
	names := map[string]string{}
	deferred := map[string]ir.Event{} // results seen before their call, keyed by referenced ID
	for i, e := range evs {
		switch e.Kind {
		case ir.KindToolCall:
			out = append(out, e)
			names[e.ToolCallID] = e.ToolName
			if r, ok := takeDeferred(deferred, e.ToolCallID, origOf[e.ToolCallID]); ok {
				r.ToolCallID = e.ToolCallID
				if r.ToolName == "" {
					r.ToolName = e.ToolName
				}
				out = append(out, r)
				losses.Add("reordered", 1)
			} else {
				open = append(open, e.ToolCallID)
			}
		case ir.KindToolResult:
			k := -1
			for j, fid := range open {
				if matches(fid, e.ToolCallID) {
					k = j
					break
				}
			}
			_, already := deferred[e.ToolCallID]
			switch {
			case k >= 0:
				fid := open[k]
				open = append(open[:k], open[k+1:]...)
				e.ToolCallID = fid
				if e.ToolName == "" {
					e.ToolName = names[fid]
				}
				out = append(out, e)
			case !already && callLater(evs[i+1:], e.ToolCallID, matches):
				deferred[e.ToolCallID] = e
			default:
				out = append(out, orphan(e))
				losses.Add("orphan_result", 1)
			}
		default:
			out = append(out, e)
		}
	}
	keys := make([]string, 0, len(deferred))
	for k := range deferred {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		out = append(out, orphan(deferred[k]))
		losses.Add("orphan_result", 1)
	}
	for _, fid := range open {
		idx := indexOfCall(out, fid)
		synth := ir.Event{Kind: ir.KindToolResult, ToolCallID: fid, ToolName: names[fid],
			Text: MissingResultText, IsError: true, Time: out[idx].Time}
		out = append(out[:idx+1], append([]ir.Event{synth}, out[idx+1:]...)...)
		losses.Add("missing_result", 1)
	}
	return out
}

// Check verifies the final pairing invariant (spec §9): unique call IDs and
// exactly one result per call before the next user turn.
func Check(events []ir.Event) error {
	seen := map[string]bool{}
	open := map[string]bool{}
	for i, e := range events {
		switch {
		case e.Kind == ir.KindToolCall:
			if seen[e.ToolCallID] {
				return fmt.Errorf("%w: event %d: duplicate tool call id %s", ir.ErrInvalid, i, e.ToolCallID)
			}
			seen[e.ToolCallID], open[e.ToolCallID] = true, true
		case e.Kind == ir.KindToolResult:
			if !open[e.ToolCallID] {
				return fmt.Errorf("%w: event %d: result %s has no open call", ir.ErrInvalid, i, e.ToolCallID)
			}
			delete(open, e.ToolCallID)
		case (e.Kind == ir.KindMessage && e.Role == ir.RoleUser) || e.Kind == ir.KindCompaction:
			if len(open) > 0 {
				return fmt.Errorf("%w: event %d: user turn starts with %d unanswered tool calls", ir.ErrInvalid, i, len(open))
			}
		}
	}
	if len(open) > 0 {
		return fmt.Errorf("%w: session ends with %d unanswered tool calls", ir.ErrInvalid, len(open))
	}
	return nil
}

func takeDeferred(d map[string]ir.Event, final, orig string) (ir.Event, bool) {
	for _, k := range []string{final, orig} {
		if r, ok := d[k]; ok {
			delete(d, k)
			return r, true
		}
	}
	return ir.Event{}, false
}

func callLater(rest []ir.Event, ref string, matches func(final, ref string) bool) bool {
	for _, e := range rest {
		if e.Kind == ir.KindToolCall && matches(e.ToolCallID, ref) {
			return true
		}
	}
	return false
}

func indexOfCall(evs []ir.Event, id string) int {
	for i, e := range evs {
		if e.Kind == ir.KindToolCall && e.ToolCallID == id {
			return i
		}
	}
	panic("pairing: open call " + id + " not found in output")
}

func orphan(e ir.Event) ir.Event {
	name := e.ToolName
	if name == "" {
		name = "unknown"
	}
	return ir.Event{Kind: ir.KindMessage, Role: ir.RoleAssistant, Time: e.Time,
		Text: fmt.Sprintf("[tool result without matching call: %s]\n%s", name, ir.Truncate(e.Text, 2000))}
}
