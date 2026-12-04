// Package registry wires adapters together: home resolution, lookup and format sniffing.
package registry

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/KozekiUii/agent-session-bridge/internal/adapter"
	"github.com/KozekiUii/agent-session-bridge/internal/adapter/agy"
	"github.com/KozekiUii/agent-session-bridge/internal/adapter/claude"
	"github.com/KozekiUii/agent-session-bridge/internal/adapter/codex"
	"github.com/KozekiUii/agent-session-bridge/internal/adapter/pi"
	"github.com/KozekiUii/agent-session-bridge/internal/errs"
	"github.com/KozekiUii/agent-session-bridge/internal/fsx"
	"github.com/KozekiUii/agent-session-bridge/internal/sqlitex"
)

// Names lists endpoints in display order.
var Names = []string{claude.Name, codex.Name, pi.Name, agy.NameDesktop, agy.NameCLI}

type Registry struct{ adapters map[string]adapter.Adapter }

func New(homes map[string]string) *Registry {
	return &Registry{adapters: map[string]adapter.Adapter{
		claude.Name:     claude.New(homes[claude.Name]),
		codex.Name:      codex.New(homes[codex.Name]),
		pi.Name:         pi.New(homes[pi.Name]),
		agy.NameDesktop: agy.NewDesktop(homes[agy.NameDesktop]),
		agy.NameCLI:     agy.NewCLI(homes[agy.NameCLI]),
	}}
}

func (r *Registry) Get(name string) (adapter.Adapter, error) {
	a, ok := r.adapters[name]
	if !ok {
		return nil, fmt.Errorf("%w: unknown endpoint %q (want one of %s)", errs.ErrUsage, name, strings.Join(Names, ", "))
	}
	return a, nil
}

func (r *Registry) All() []adapter.Adapter {
	out := make([]adapter.Adapter, 0, len(Names))
	for _, n := range Names {
		out = append(out, r.adapters[n])
	}
	return out
}

// ResolveHomes applies spec §5 precedence: --home flag > ASB_<TOOL>_HOME > native env > default.
func ResolveHomes(flags map[string]string, getenv func(string) string, userHome string) (map[string]string, error) {
	for k := range flags {
		if !contains(Names, k) {
			return nil, fmt.Errorf("%w: --home %s=...: unknown endpoint (want one of %s)", errs.ErrUsage, k, strings.Join(Names, ", "))
		}
	}
	native := map[string]string{claude.Name: "CLAUDE_CONFIG_DIR", codex.Name: "CODEX_HOME"}
	defaults := map[string]string{
		claude.Name:     filepath.Join(userHome, ".claude"),
		codex.Name:      filepath.Join(userHome, ".codex"),
		pi.Name:         filepath.Join(userHome, ".pi", "agent"),
		agy.NameDesktop: filepath.Join(userHome, ".gemini", "antigravity"),
		agy.NameCLI:     filepath.Join(userHome, ".gemini", "antigravity-cli"),
	}
	out := map[string]string{}
	for _, n := range Names {
		asbVar := "ASB_" + strings.ToUpper(strings.ReplaceAll(n, "-", "_")) + "_HOME"
		switch {
		case flags[n] != "":
			out[n] = flags[n]
		case getenv(asbVar) != "":
			out[n] = getenv(asbVar)
		case native[n] != "" && getenv(native[n]) != "":
			out[n] = getenv(native[n])
		default:
			out[n] = defaults[n]
		}
	}
	return out, nil
}

type match struct {
	a adapter.Adapter
	s adapter.SessionInfo
}

// Find resolves a session reference: a file path, "<tool>:<id-or-prefix>", or a bare ID prefix.
func (r *Registry) Find(ref, from string) (adapter.Adapter, adapter.SessionInfo, error) {
	none := adapter.SessionInfo{}
	if from != "" {
		if _, err := r.Get(from); err != nil {
			return nil, none, err
		}
	}
	if st, err := os.Stat(ref); err == nil && !st.IsDir() {
		tool := from
		if tool == "" {
			if tool, err = Sniff(ref); err != nil {
				return nil, none, err
			}
			if tool == agy.NameDesktop || tool == agy.NameCLI {
				if isWithin(r.adapters[agy.NameCLI].Home(), ref) {
					tool = agy.NameCLI
				} else if isWithin(r.adapters[agy.NameDesktop].Home(), ref) {
					tool = agy.NameDesktop
				}
			}
		}
		a, _ := r.Get(tool)
		id := filepath.Base(ref)
		id = strings.TrimSuffix(id, ".jsonl.zst")
		id = strings.TrimSuffix(id, ".jsonl")
		id = strings.TrimSuffix(id, ".db")
		return a, adapter.SessionInfo{Tool: tool, ID: id, Path: ref, UpdatedAt: st.ModTime()}, nil
	}
	id := ref
	if i := strings.Index(ref, ":"); i > 0 && contains(Names, ref[:i]) {
		if from != "" && from != ref[:i] {
			return nil, none, fmt.Errorf("%w: --from %s conflicts with reference %q", errs.ErrUsage, from, ref)
		}
		from, id = ref[:i], ref[i+1:]
	}
	if strings.TrimSpace(id) == "" {
		return nil, none, fmt.Errorf("%w: empty session reference", errs.ErrUsage)
	}
	var exact, prefix []match
	for _, a := range r.All() {
		if from != "" && a.Name() != from {
			continue
		}
		list, err := a.List(adapter.ListFilter{IncludeEmpty: true})
		if err != nil {
			return nil, none, fmt.Errorf("list %s sessions: %w", a.Name(), err)
		}
		for _, s := range list {
			switch {
			case s.ID == id:
				exact = append(exact, match{a, s})
			case strings.HasPrefix(s.ID, id):
				prefix = append(prefix, match{a, s})
			}
		}
	}
	cands := exact
	if len(cands) == 0 {
		cands = prefix
	}
	switch len(cands) {
	case 0:
		return nil, none, fmt.Errorf("%w: no session matches %q", errs.ErrNotFound, ref)
	case 1:
		return cands[0].a, cands[0].s, nil
	default:
		var refs []string
		for i, c := range cands {
			if i == 5 {
				refs = append(refs, "…")
				break
			}
			refs = append(refs, c.s.Ref())
		}
		return nil, none, fmt.Errorf("%w: %q is ambiguous (%s); use a longer prefix or <tool>:<id>", errs.ErrUsage, ref, strings.Join(refs, ", "))
	}
}

// Latest returns the most recently updated session in cwd, optionally limited to one tool.
func (r *Registry) Latest(from, cwd string) (adapter.Adapter, adapter.SessionInfo, error) {
	var best *match
	for _, a := range r.All() {
		if from != "" && a.Name() != from {
			continue
		}
		list, err := a.List(adapter.ListFilter{Cwd: cwd, Limit: 1})
		if err != nil {
			return nil, adapter.SessionInfo{}, fmt.Errorf("list %s sessions: %w", a.Name(), err)
		}
		if len(list) == 1 && (best == nil || list[0].UpdatedAt.After(best.s.UpdatedAt)) {
			best = &match{a, list[0]}
		}
	}
	if best == nil {
		scope := "any tool"
		if from != "" {
			scope = from
		}
		return nil, adapter.SessionInfo{}, fmt.Errorf("%w: no %s session found for %s", errs.ErrNotFound, scope, cwd)
	}
	return best.a, best.s, nil
}

// Sniff identifies which tool wrote a session file from its magic bytes or first record.
func Sniff(path string) (string, error) {
	if sqlitex.IsSQLiteFile(path) {
		abs := path
		if a, err := filepath.Abs(path); err == nil {
			abs = a
		}
		norm := strings.ToLower(filepath.ToSlash(abs))
		if strings.Contains(norm, "/antigravity-cli/") {
			return agy.NameCLI, nil
		}
		return agy.NameDesktop, nil
	}
	var (
		first []byte
		err   error
	)
	if codex.IsZst(path) {
		first, err = codex.ReadFirstLine(path, 8<<20)
	} else {
		first, err = fsx.ReadFirstLine(path, 8<<20)
	}
	if err != nil {
		return "", err
	}
	var h struct {
		Type       string          `json:"type"`
		Version    *int            `json:"version"`
		SessionID  string          `json:"sessionId"`
		ParentUUID json.RawMessage `json:"parentUuid"`
		LeafUUID   string          `json:"leafUuid"`
	}
	if err := json.Unmarshal(first, &h); err != nil {
		return "", fmt.Errorf("%w: %s is not a JSONL session: %v", errs.ErrUnsupported, path, err)
	}
	switch {
	case h.Type == "session_meta":
		return codex.Name, nil
	case h.Type == "session" && h.Version != nil:
		return pi.Name, nil
	case h.SessionID != "" || h.ParentUUID != nil || h.LeafUUID != "":
		return claude.Name, nil
	}
	return "", fmt.Errorf("%w: cannot tell which tool wrote %s; pass --from", errs.ErrUnsupported, path)
}

func isWithin(dir, target string) bool {
	if dir == "" || target == "" {
		return false
	}
	absDir, err1 := filepath.Abs(dir)
	absTarget, err2 := filepath.Abs(target)
	if err1 != nil || err2 != nil {
		return false
	}
	if os.PathSeparator == '\\' {
		absDir = strings.ToLower(absDir)
		absTarget = strings.ToLower(absTarget)
	}
	rel, err := filepath.Rel(absDir, absTarget)
	if err != nil || rel == "." || rel == ".." {
		return false
	}
	return !strings.HasPrefix(rel, ".."+string(os.PathSeparator))
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}
