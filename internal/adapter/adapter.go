// Package adapter defines the contract every agent format implements.
package adapter

import (
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"

	"github.com/KozekiUii/agent-session-bridge/internal/ir"
)

type SessionInfo struct {
	Tool      string    `json:"tool"`
	ID        string    `json:"id"`
	Path      string    `json:"path"`
	Cwd       string    `json:"cwd,omitempty"`
	Title     string    `json:"title,omitempty"`
	UpdatedAt time.Time `json:"updated_at"`
	Empty     bool      `json:"empty,omitempty"`
}

func (s SessionInfo) Ref() string { return s.Tool + ":" + s.ID }

// ListFilter: Cwd == "" means all directories.
type ListFilter struct {
	Cwd          string
	IncludeEmpty bool
	Limit        int
}

type WriteOptions struct {
	Cwd          string // target working directory; "" means the source session's cwd
	DryRun       bool
	Experimental bool // allow native writes to unverified target versions
	Now          time.Time
}

type WriteResult struct {
	ID         string   `json:"id"`
	Path       string   `json:"path"`
	ResumeHint string   `json:"resume_hint"`
	Files      []string `json:"files,omitempty"`
}

type Installation struct {
	Tool       string `json:"tool"`
	Home       string `json:"home"`
	HomeExists bool   `json:"home_exists"`
	Sessions   int    `json:"sessions"`
	Version    string `json:"version,omitempty"`
	Running    bool   `json:"running"`
	Note       string `json:"note,omitempty"`
}

type Adapter interface {
	Name() string
	Home() string
	Detect() Installation
	List(f ListFilter) ([]SessionInfo, error)
	Read(path string) (*ir.Session, error)
	// Preflight checks whether a native write can succeed without writing anything.
	Preflight(opt WriteOptions) error
	Write(s *ir.Session, opt WriteOptions) (WriteResult, error)
}

func SameDir(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	ca, cb := filepath.Clean(a), filepath.Clean(b)
	if runtime.GOOS == "windows" {
		return strings.EqualFold(ca, cb)
	}
	return ca == cb
}

func DirExists(dir string) bool {
	st, err := os.Stat(dir)
	return err == nil && st.IsDir()
}

// ApplyFilter filters, sorts newest-first and limits a session list.
func ApplyFilter(list []SessionInfo, f ListFilter) []SessionInfo {
	out := make([]SessionInfo, 0, len(list))
	for _, s := range list {
		if s.Empty && !f.IncludeEmpty {
			continue
		}
		if f.Cwd != "" && !SameDir(s.Cwd, f.Cwd) {
			continue
		}
		out = append(out, s)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].UpdatedAt.After(out[j].UpdatedAt) })
	if f.Limit > 0 && len(out) > f.Limit {
		out = out[:f.Limit]
	}
	return out
}
