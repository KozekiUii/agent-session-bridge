package agy

import (
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/KozekiUii/agent-session-bridge/internal/adapter"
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

var (
	processRunning = proc.Running
	versionProbe   = proc.Version
)

// SetRunningCheck overrides the process detection function used by Antigravity
// adapters (intended for deterministic cross-package tests) and returns a
// restore callback.
func SetRunningCheck(fn func(func(string) bool) (bool, error)) func() {
	prev := processRunning
	processRunning = fn
	return func() { processRunning = prev }
}

// SetVersionCheck overrides CLI version probing (intended for deterministic
// cross-package tests) and returns a restore callback.
func SetVersionCheck(fn func(string, ...string) string) func() {
	prev := versionProbe
	versionProbe = fn
	return func() { versionProbe = prev }
}

type Adapter struct {
	variant           Variant
	home              string
	runningFn         func() (bool, error)
	versionFn         func() string
	beforeProtoSwapFn func(protoPath string)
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

func (a *Adapter) isRunning() (bool, error) {
	if a.runningFn != nil {
		return a.runningFn()
	}
	if a.variant.MatchExe == nil {
		return false, nil
	}
	return processRunning(a.variant.MatchExe)
}

func (a *Adapter) detectVersion() string {
	if a.versionFn != nil {
		return a.versionFn()
	}
	if a.variant.VersionCmd == "" {
		return ""
	}
	return versionProbe(a.variant.VersionCmd)
}

func (a *Adapter) Detect() adapter.Installation {
	running, _ := a.isRunning()
	return adapter.Installation{
		Tool:       a.variant.Name,
		Home:       a.home,
		HomeExists: adapter.DirExists(a.home),
		Sessions:   len(a.files()),
		Version:    a.detectVersion(),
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
