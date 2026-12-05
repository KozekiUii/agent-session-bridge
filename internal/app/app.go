// Package app orchestrates migrations: read → prepare → choose mode → write → manifest.
package app

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/KozekiUii/agent-session-bridge/internal/adapter"
	"github.com/KozekiUii/agent-session-bridge/internal/errs"
	"github.com/KozekiUii/agent-session-bridge/internal/fsx"
	"github.com/KozekiUii/agent-session-bridge/internal/handoff"
	"github.com/KozekiUii/agent-session-bridge/internal/ids"
	"github.com/KozekiUii/agent-session-bridge/internal/ir"
	"github.com/KozekiUii/agent-session-bridge/internal/pairing"
	"github.com/KozekiUii/agent-session-bridge/internal/registry"
	"github.com/KozekiUii/agent-session-bridge/internal/render"
)

const (
	ModeNative  = "native"
	ModeHandoff = "handoff"
)

type Options struct {
	To           string
	Mode         string // "" = default for the target (spec §4)
	Cwd          string
	DryRun       bool
	Experimental bool // allow native writes to unverified target versions (spec §5.4)
	Budget       int
	Now          time.Time
}

type Result struct {
	MigrationID    string              `json:"migration_id"`
	Source         adapter.SessionInfo `json:"source"`
	SourceSHA256   string              `json:"source_sha256,omitempty"`
	TargetSHA256   string              `json:"target_sha256,omitempty"`
	Target         string              `json:"target"`
	Mode           string              `json:"mode"`
	FallbackReason string              `json:"fallback_reason,omitempty"`
	ID             string              `json:"id,omitempty"`
	Path           string              `json:"path"`
	ResumeHint     string              `json:"resume_hint"`
	Events         int                 `json:"events"`
	Losses         ir.Losses           `json:"losses"`
	Manifest       string              `json:"manifest,omitempty"`
	DryRun         bool                `json:"dry_run,omitempty"`
}

func DefaultMode(target string) string {
	if strings.HasPrefix(target, "agy-") {
		return ModeHandoff
	}
	return ModeNative
}

func isAgyTarget(target string) bool {
	return strings.HasPrefix(target, "agy-")
}

// Prepare converts a source session into events every target writer accepts.
// Antigravity targets preserve thinking, compaction summaries, and structured
// tool calls/results for native collapsible rendering. Non-Antigravity targets
// drop unsigned thinking, keep native tool calls only for same-format writes,
// and render cross-format tools as text.
func Prepare(s *ir.Session, target string) (*ir.Session, error) {
	out := *s
	out.Losses = ir.Losses{}
	out.Losses.Merge(s.Losses)
	ev := s.Events
	if !isAgyTarget(target) {
		ev = render.DropThinking(ev, out.Losses)
	}
	if !isAgyTarget(target) && target != ModeHandoff {
		ev = render.CompactionsToText(ev, out.Losses)
	}
	ev = pairing.Repair(ev, out.Losses)
	if s.SourceTool != target && !isAgyTarget(target) && target != ModeHandoff {
		ev = render.TextifyTools(ev, out.Losses)
	}
	out.Events = render.MergeAdjacent(ev)
	if len(out.Events) == 0 {
		return nil, fmt.Errorf("%w: session %s:%s has no portable messages", errs.ErrUnsupported, s.SourceTool, s.SourceID)
	}
	if err := out.Validate(); err != nil {
		return nil, err
	}
	if err := pairing.Check(out.Events); err != nil {
		return nil, err
	}
	return &out, nil
}

func Migrate(reg *registry.Registry, src adapter.Adapter, info adapter.SessionInfo, opt Options) (Result, error) {
	if opt.Now.IsZero() {
		opt.Now = time.Now()
	}
	dst, err := reg.Get(opt.To)
	if err != nil {
		return Result{}, err
	}
	res := Result{MigrationID: ids.UUIDv7(opt.Now), Source: info, Target: dst.Name(), DryRun: opt.DryRun}
	s, err := src.Read(info.Path)
	if err != nil {
		return res, fmt.Errorf("read %s: %w", info.Ref(), err)
	}
	if s.SourceID != "" {
		res.Source.ID = s.SourceID // file-path references carry a file name, not the session ID
	}
	res.SourceSHA256 = fileSHA256(info.Path, true)
	mode := opt.Mode
	if mode != "" && mode != ModeNative && mode != ModeHandoff {
		return res, fmt.Errorf("%w: --mode %q (want native or handoff)", errs.ErrUsage, mode)
	}
	explicit := mode != ""
	if !explicit {
		mode = DefaultMode(dst.Name())
	}
	wopt := adapter.WriteOptions{Cwd: opt.Cwd, DryRun: opt.DryRun, Experimental: opt.Experimental, Now: opt.Now}
	if mode == ModeNative {
		if perr := dst.Preflight(wopt); perr != nil {
			if explicit {
				return res, perr
			}
			mode, res.FallbackReason = ModeHandoff, perr.Error()
		}
	}
	res.Mode = mode
	prepTarget := dst.Name()
	if mode == ModeHandoff {
		prepTarget = ModeHandoff // handoff renders tool calls and compactions itself, dropping thinking
	}
	p, err := Prepare(s, prepTarget)
	if err != nil {
		return res, err
	}
	res.Losses, res.Events = p.Losses, len(p.Events)
	if mode == ModeNative {
		wr, err := dst.Write(p, wopt)
		if err != nil {
			return res, fmt.Errorf("write %s session: %w", dst.Name(), err)
		}
		res.ID, res.Path, res.ResumeHint = wr.ID, wr.Path, wr.ResumeHint
	} else {
		path, err := writeHandoff(p, res.MigrationID, opt)
		if err != nil {
			return res, err
		}
		res.Path = path
		res.ResumeHint = handoffHint(dst.Name(), firstNonEmpty(opt.Cwd, p.Cwd), path)
	}
	if !opt.DryRun && res.Path != "" {
		res.TargetSHA256 = fileSHA256(res.Path, false)
	}
	if !opt.DryRun {
		if res.Manifest, err = writeManifest(res); err != nil {
			return res, fmt.Errorf("migration written to %s but manifest failed: %w", res.Path, err)
		}
	}
	return res, nil
}

func writeHandoff(p *ir.Session, mid string, opt Options) (string, error) {
	if opt.DryRun {
		base, err := fsx.AppDir()
		if err != nil {
			return "", err
		}
		return filepath.Join(base, "handoffs", mid+".md"), nil
	}
	dir, err := fsx.PrivateDir("handoffs")
	if err != nil {
		return "", err
	}
	path := filepath.Join(dir, mid+".md")
	return path, fsx.PublishNoClobber(path, []byte(handoff.Render(p, opt.Budget)))
}

func handoffHint(target, cwd, path string) string {
	prompt := fmt.Sprintf("Read the session handoff at %s, then wait for my next instruction.", path)
	switch target {
	case "claude", "codex", "pi":
		cmd := fmt.Sprintf(`%s "%s"`, target, prompt)
		if cwd != "" {
			cmd = fmt.Sprintf(`cd "%s"; %s`, cwd, cmd)
		}
		return cmd
	default:
		return "Start a new conversation and send: " + prompt
	}
}

// writeManifest records a content-free summary of the migration (spec §8).
func writeManifest(res Result) (string, error) {
	dir, err := fsx.PrivateDir("manifests")
	if err != nil {
		return "", err
	}
	res.Source.Title = "" // titles quote user text; manifests stay content-free
	b, err := json.MarshalIndent(struct {
		Schema int `json:"schema"`
		Result
	}{1, res}, "", "  ")
	if err != nil {
		return "", err
	}
	path := filepath.Join(dir, res.MigrationID+".json")
	return path, fsx.PublishNoClobber(path, append(b, '\n'))
}

type Stats struct {
	Source    adapter.SessionInfo `json:"source"`
	Title     string              `json:"title"`
	Cwd       string              `json:"cwd"`
	Model     string              `json:"model"`
	CreatedAt time.Time           `json:"created_at"`
	UpdatedAt time.Time           `json:"updated_at"`
	Counts    map[string]int      `json:"counts"`
	Losses    ir.Losses           `json:"losses"`
}

// Inspect returns structural statistics without message bodies.
func Inspect(src adapter.Adapter, info adapter.SessionInfo) (Stats, error) {
	s, err := src.Read(info.Path)
	if err != nil {
		return Stats{}, fmt.Errorf("read %s: %w", info.Ref(), err)
	}
	if s.SourceID != "" {
		info.ID = s.SourceID
	}
	st := Stats{Source: info, Title: s.DisplayTitle(), Cwd: s.Cwd, Model: s.Model,
		CreatedAt: s.CreatedAt, UpdatedAt: s.UpdatedAt, Counts: map[string]int{}, Losses: s.Losses}
	for _, e := range s.Events {
		key := string(e.Kind)
		if e.Kind == ir.KindMessage {
			key += ":" + string(e.Role)
		}
		st.Counts[key]++
	}
	return st, nil
}

// Export renders a session as handoff Markdown ("md") or raw IR JSON ("ir").
func Export(src adapter.Adapter, info adapter.SessionInfo, format string, budget int) ([]byte, error) {
	if format != "md" && format != "ir" {
		return nil, fmt.Errorf("%w: --format %q (want md or ir)", errs.ErrUsage, format)
	}
	s, err := src.Read(info.Path)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", info.Ref(), err)
	}
	if format == "ir" {
		b, err := json.MarshalIndent(s, "", "  ")
		return append(b, '\n'), err
	}
	p, err := Prepare(s, ModeHandoff)
	if err != nil {
		return nil, err
	}
	return []byte(handoff.Render(p, budget)), nil
}

func fileSHA256(path string, stable bool) string {
	var (
		raw []byte
		err error
	)
	if stable {
		raw, err = fsx.ReadStable(path)
	} else {
		raw, err = os.ReadFile(path)
	}
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}
