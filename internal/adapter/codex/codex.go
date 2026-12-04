// Package codex reads and writes Codex rollouts (<home>/sessions/YYYY/MM/DD/rollout-*.jsonl).
package codex

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/KozekiUii/agent-session-bridge/internal/adapter"
	"github.com/KozekiUii/agent-session-bridge/internal/errs"
	"github.com/KozekiUii/agent-session-bridge/internal/fsx"
	"github.com/KozekiUii/agent-session-bridge/internal/jsonl"
	"github.com/KozekiUii/agent-session-bridge/internal/proc"
)

const (
	Name             = "codex"
	writerCLIVersion = "0.173.0" // codex-cli version observed when the writer was validated
)

type Adapter struct{ home string }

func New(home string) *Adapter { return &Adapter{home: home} }

func (a *Adapter) Name() string      { return Name }
func (a *Adapter) Home() string      { return a.home }
func (a *Adapter) indexPath() string { return filepath.Join(a.home, "session_index.jsonl") }

func (a *Adapter) files() []string {
	var out []string
	for _, root := range []string{filepath.Join(a.home, "sessions"), filepath.Join(a.home, "archived_sessions")} {
		filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return nil // missing roots are fine
			}
			if !d.IsDir() && strings.HasPrefix(d.Name(), "rollout-") && strings.HasSuffix(d.Name(), ".jsonl") {
				out = append(out, p)
			}
			return nil
		})
	}
	return out
}

// titles maps thread ID -> thread_name from session_index.jsonl (last entry wins).
func (a *Adapter) titles() map[string]string {
	out := map[string]string{}
	data, err := os.ReadFile(a.indexPath())
	if err != nil {
		return out
	}
	for _, ln := range jsonl.Split(data) {
		var e struct {
			ID         string `json:"id"`
			ThreadName string `json:"thread_name"`
		}
		if json.Unmarshal(ln.Data, &e) == nil && e.ID != "" {
			out[e.ID] = e.ThreadName
		}
	}
	return out
}

func (a *Adapter) Detect() adapter.Installation {
	running, _ := proc.Running(proc.ExeNamed("codex.exe"))
	return adapter.Installation{Tool: Name, Home: a.home, HomeExists: adapter.DirExists(a.home),
		Sessions: len(a.files()), Version: proc.Version("codex"), Running: running}
}

func (a *Adapter) List(f adapter.ListFilter) ([]adapter.SessionInfo, error) {
	titles := a.titles()
	var out []adapter.SessionInfo
	for _, p := range a.files() {
		st, err := os.Stat(p)
		if err != nil {
			continue
		}
		first, err := fsx.ReadFirstLine(p, 8<<20)
		if err != nil {
			continue
		}
		var l line
		var meta sessionMeta
		if json.Unmarshal(first, &l) != nil || l.Type != "session_meta" || json.Unmarshal(l.Payload, &meta) != nil {
			continue
		}
		if meta.parent() != "" {
			continue // subagent rollouts are not migratable in v1
		}
		out = append(out, adapter.SessionInfo{Tool: Name, ID: meta.ID, Path: p, Cwd: meta.Cwd,
			Title: titles[meta.ID], UpdatedAt: st.ModTime()})
	}
	return adapter.ApplyFilter(out, f), nil
}

func (a *Adapter) Preflight(adapter.WriteOptions) error {
	if !adapter.DirExists(a.home) {
		return fmt.Errorf("%w: Codex home %s does not exist (is Codex installed? use --home codex=<dir>)", errs.ErrNotFound, a.home)
	}
	return nil
}
