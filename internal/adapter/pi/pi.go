// Package pi reads and writes Pi coding agent sessions (format v3,
// <home>/sessions/--<encoded cwd>--/<timestamp>_<id>.jsonl, home = ~/.pi/agent).
package pi

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/KozekiUii/agent-session-bridge/internal/adapter"
	"github.com/KozekiUii/agent-session-bridge/internal/errs"
	"github.com/KozekiUii/agent-session-bridge/internal/fsx"
	"github.com/KozekiUii/agent-session-bridge/internal/ir"
	"github.com/KozekiUii/agent-session-bridge/internal/jsonl"
	"github.com/KozekiUii/agent-session-bridge/internal/proc"
)

const Name = "pi"

type Adapter struct{ home string }

func New(home string) *Adapter { return &Adapter{home: home} }

func (a *Adapter) Name() string        { return Name }
func (a *Adapter) Home() string        { return a.home }
func (a *Adapter) sessionsDir() string { return filepath.Join(a.home, "sessions") }

// EncodeDir mirrors Pi's bucket naming: path separators and ':' become '-', wrapped in "--".
func EncodeDir(cwd string) string {
	return "--" + strings.NewReplacer(`\`, "-", "/", "-", ":", "-").Replace(cwd) + "--"
}

func (a *Adapter) files() []string {
	var out []string
	dirs, err := os.ReadDir(a.sessionsDir())
	if err != nil {
		return nil
	}
	for _, d := range dirs {
		if !d.IsDir() || strings.HasPrefix(d.Name(), "__") {
			continue
		}
		dir := filepath.Join(a.sessionsDir(), d.Name())
		ents, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, e := range ents {
			if !e.IsDir() && strings.HasSuffix(e.Name(), ".jsonl") {
				out = append(out, filepath.Join(dir, e.Name()))
			}
		}
	}
	return out
}

func (a *Adapter) Detect() adapter.Installation {
	return adapter.Installation{Tool: Name, Home: a.home, HomeExists: adapter.DirExists(a.home),
		Sessions: len(a.files()), Version: proc.Version("pi")}
}

func (a *Adapter) List(f adapter.ListFilter) ([]adapter.SessionInfo, error) {
	var out []adapter.SessionInfo
	for _, p := range a.files() {
		st, err := os.Stat(p)
		if err != nil {
			continue
		}
		head, err := fsx.ReadHead(p, 512<<10)
		if err != nil {
			continue
		}
		lines := jsonl.Split(head)
		var h entry
		if len(lines) == 0 || json.Unmarshal(lines[0].Data, &h) != nil || h.Type != "session" {
			continue
		}
		info := adapter.SessionInfo{Tool: Name, ID: h.ID, Path: p, Cwd: h.Cwd, UpdatedAt: st.ModTime(), Empty: true}
		firstUser := ""
		for _, ln := range lines[1:] {
			var e entry
			if json.Unmarshal(ln.Data, &e) != nil {
				continue
			}
			if e.Type == "session_info" && e.Name != "" {
				cleaned, _ := stripSkillPreamble(e.Name)
				if strings.TrimSpace(cleaned) != "" && !isUserInjected(cleaned) {
					info.Title = cleaned
				}
			}
			if e.Type != "message" {
				continue
			}
			var m message
			if json.Unmarshal(e.Message, &m) != nil {
				continue
			}
			if m.Role == "user" || m.Role == "assistant" {
				info.Empty = false
			}
			if m.Role == "user" && firstUser == "" {
				if cleaned, _, _ := cleanUserContent(m.Content); strings.TrimSpace(cleaned) != "" {
					firstUser = cleaned
				}
			}
		}
		if info.Title == "" {
			info.Title = ir.FirstLine(firstUser, 60)
		}
		out = append(out, info)
	}
	return adapter.ApplyFilter(out, f), nil
}

func (a *Adapter) Preflight(adapter.WriteOptions) error {
	if !adapter.DirExists(a.home) {
		return fmt.Errorf("%w: Pi home %s does not exist (is Pi installed? use --home pi=<dir>)", errs.ErrNotFound, a.home)
	}
	return nil
}
