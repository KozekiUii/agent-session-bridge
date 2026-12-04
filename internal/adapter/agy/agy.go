package agy

import (
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/KozekiUii/agent-session-bridge/internal/adapter"
	"github.com/KozekiUii/agent-session-bridge/internal/errs"
	"github.com/KozekiUii/agent-session-bridge/internal/ir"
	"github.com/KozekiUii/agent-session-bridge/internal/proc"
)

const (
	NameDesktop = "agy-desktop"
	NameCLI     = "agy-cli"
)

// Variant differentiates Antigravity Desktop and Antigravity CLI stores.
type Variant struct {
	Name         string
	Source       int    // trajectory_meta.source when creating new sessions (M3)
	AppDataDir   string // conversation_summaries.app_data_dir
	SummaryProto string // summary proto cache filename
	VersionCmd   string // CLI executable for version probing, if any
	MatchExe     func(exe string) bool
}

var (
	DesktopVariant = Variant{
		Name:         NameDesktop,
		Source:       1,
		AppDataDir:   "antigravity",
		SummaryProto: "agyhub_summaries_proto.pb",
		MatchExe:     matchDesktopExe,
	}
	CLIVariant = Variant{
		Name:         NameCLI,
		Source:       17,
		AppDataDir:   "antigravity-cli",
		SummaryProto: "jetbox_summaries_proto.pb",
		VersionCmd:   "agy",
		MatchExe:     matchCLIExe,
	}
)

type Adapter struct {
	variant Variant
	home    string
}

func New(v Variant, home string) *Adapter { return &Adapter{variant: v, home: home} }
func NewDesktop(home string) *Adapter     { return New(DesktopVariant, home) }
func NewCLI(home string) *Adapter         { return New(CLIVariant, home) }

func (a *Adapter) Name() string             { return a.variant.Name }
func (a *Adapter) Home() string             { return a.home }
func (a *Adapter) Variant() Variant         { return a.variant }
func (a *Adapter) conversationsDir() string { return filepath.Join(a.home, "conversations") }

func (a *Adapter) files() []string {
	ents, err := os.ReadDir(a.conversationsDir())
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range ents {
		if !e.IsDir() && strings.HasSuffix(strings.ToLower(e.Name()), ".db") {
			out = append(out, filepath.Join(a.conversationsDir(), e.Name()))
		}
	}
	return out
}

func (a *Adapter) Detect() adapter.Installation {
	running := false
	if a.variant.MatchExe != nil {
		running, _ = proc.Running(a.variant.MatchExe)
	}
	ver := ""
	if a.variant.VersionCmd != "" {
		ver = proc.Version(a.variant.VersionCmd)
	}
	return adapter.Installation{
		Tool:       a.variant.Name,
		Home:       a.home,
		HomeExists: adapter.DirExists(a.home),
		Sessions:   len(a.files()),
		Version:    ver,
		Running:    running,
	}
}

func (a *Adapter) List(f adapter.ListFilter) ([]adapter.SessionInfo, error) {
	summaries := loadSummaries(a.home)
	var out []adapter.SessionInfo
	for _, p := range a.files() {
		st, err := os.Stat(p)
		if err != nil {
			continue
		}
		mod := st.ModTime()
		if wst, err := os.Stat(p + "-wal"); err == nil && wst.Size() > 0 && wst.ModTime().After(mod) {
			mod = wst.ModTime()
		}
		id := strings.TrimSuffix(filepath.Base(p), filepath.Ext(p))
		info := adapter.SessionInfo{
			Tool:      a.variant.Name,
			ID:        id,
			Path:      p,
			UpdatedAt: mod,
			Empty:     true,
		}
		needInspect := true
		if sum, ok := summaries[id]; ok {
			if sum.Title != "" {
				info.Title = ir.FirstLine(sum.Title, 60)
			}
			if sum.Cwd != "" {
				info.Cwd = sum.Cwd
			}
			if !sum.UpdatedAt.IsZero() && sum.UpdatedAt.After(info.UpdatedAt) {
				info.UpdatedAt = sum.UpdatedAt
			}
			if sum.StepCount > 0 && sum.LastUserIdx >= 0 {
				info.Empty = false
				if info.Title != "" && info.Cwd != "" {
					needInspect = false
				}
			}
		}
		if needInspect {
			inspectListDB(p, &info)
		}
		out = append(out, info)
	}
	return adapter.ApplyFilter(out, f), nil
}

func (a *Adapter) Preflight(adapter.WriteOptions) error {
	return fmt.Errorf("%w: native write for %s is not available yet (planned for M3 with --experimental); omit --mode or use --mode handoff",
		errs.ErrUnsupported, a.variant.Name)
}

func (a *Adapter) Write(_ *ir.Session, opt adapter.WriteOptions) (adapter.WriteResult, error) {
	return adapter.WriteResult{}, a.Preflight(opt)
}

func matchDesktopExe(exe string) bool {
	norm := strings.ToLower(strings.ReplaceAll(exe, `\`, "/"))
	base := path.Base(norm)
	if base == "antigravity.exe" {
		return true
	}
	return strings.HasPrefix(base, "language_server") && strings.Contains(norm, "/antigravity/")
}

func matchCLIExe(exe string) bool {
	norm := strings.ToLower(strings.ReplaceAll(exe, `\`, "/"))
	base := path.Base(norm)
	if base != "agy.exe" {
		return false
	}
	if strings.Contains(norm, "/") {
		return strings.Contains(norm, "/agy/")
	}
	return true
}
