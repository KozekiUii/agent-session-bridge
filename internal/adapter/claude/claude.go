// Package claude reads and writes Claude Code transcripts
// (<home>/projects/<encoded cwd>/<uuid>.jsonl).
package claude

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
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

const (
	Name             = "claude"
	writerVersion    = "2.1.335" // Claude Code version observed when the writer was validated
	listHeadBytes    = 512 << 10
	listMaxLineBytes = 16 << 20
)

type Adapter struct{ home string }

func New(home string) *Adapter { return &Adapter{home: home} }

func (a *Adapter) Name() string        { return Name }
func (a *Adapter) Home() string        { return a.home }
func (a *Adapter) projectsDir() string { return filepath.Join(a.home, "projects") }

// EncodeDir mirrors Claude Code's project directory naming: every rune that
// is not an ASCII letter or digit becomes '-'. Lossy; never decode it.
func EncodeDir(cwd string) string {
	var b strings.Builder
	for _, r := range cwd {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		} else {
			b.WriteByte('-')
		}
	}
	return b.String()
}

// files lists top-level session transcripts (subagent files are skipped).
func (a *Adapter) files() []string {
	var out []string
	dirs, err := os.ReadDir(a.projectsDir())
	if err != nil {
		return nil
	}
	for _, d := range dirs {
		if !d.IsDir() {
			continue
		}
		dir := filepath.Join(a.projectsDir(), d.Name())
		ents, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, e := range ents {
			n := e.Name()
			if !e.IsDir() && strings.HasSuffix(n, ".jsonl") && !strings.HasPrefix(n, "agent-") {
				out = append(out, filepath.Join(dir, n))
			}
		}
	}
	return out
}

func (a *Adapter) Detect() adapter.Installation {
	return adapter.Installation{Tool: Name, Home: a.home, HomeExists: adapter.DirExists(a.home),
		Sessions: len(a.files()), Version: proc.Version("claude")}
}

func (a *Adapter) List(f adapter.ListFilter) ([]adapter.SessionInfo, error) {
	var out []adapter.SessionInfo
	for _, p := range a.files() {
		st, err := os.Stat(p)
		if err != nil {
			continue
		}
		head, err := fsx.ReadHead(p, listHeadBytes)
		if err != nil {
			continue
		}
		info := adapter.SessionInfo{Tool: Name, ID: strings.TrimSuffix(filepath.Base(p), ".jsonl"),
			Path: p, UpdatedAt: st.ModTime(), Empty: true}
		for _, ln := range jsonl.Split(head) {
			scanSummaryLine(ln.Data, &info)
		}
		if info.Empty && st.Size() > listHeadBytes {
			offset := int64(0)
			if len(head) > 0 && head[len(head)-1] == '\n' {
				offset = int64(len(head))
			}
			scanRemaining(p, offset, &info)
		}
		out = append(out, info)
	}
	return adapter.ApplyFilter(out, f), nil
}

func scanSummaryLine(data []byte, info *adapter.SessionInfo) {
	var r record
	if json.Unmarshal(data, &r) != nil || r.IsSidechain {
		return
	}
	if info.Cwd == "" && r.Cwd != "" {
		info.Cwd = r.Cwd
	}
	switch r.Type {
	case "assistant":
		info.Empty = false
	case "user":
		if r.IsMeta || r.IsCompact || info.Title != "" {
			return
		}
		var m message
		if json.Unmarshal(r.Message, &m) != nil {
			return
		}
		if cleaned := cleanUserSummaryText(m.Content); cleaned != "" {
			info.Title = ir.FirstLine(cleaned, 60)
			info.Empty = false
		}
	}
}

func scanRemaining(path string, offset int64, info *adapter.SessionInfo) {
	f, err := os.Open(path)
	if err != nil {
		return
	}
	defer f.Close()
	if offset > 0 {
		if _, err := f.Seek(offset, io.SeekStart); err != nil {
			return
		}
	}
	r := bufio.NewReaderSize(f, 64<<10)
	for {
		line, err := readBoundedLine(r, listMaxLineBytes)
		if len(line) > 0 {
			scanSummaryLine(line, info)
			if !info.Empty && info.Cwd != "" && info.Title != "" {
				return
			}
		}
		if err != nil {
			return
		}
	}
}

func readBoundedLine(r *bufio.Reader, max int) ([]byte, error) {
	var out []byte
	oversized := false
	for {
		chunk, err := r.ReadSlice('\n')
		if !oversized {
			if len(out)+len(chunk) > max {
				oversized = true
				out = nil
			} else {
				out = append(out, chunk...)
			}
		}
		if err == nil || errors.Is(err, io.EOF) {
			if oversized {
				return nil, err
			}
			return bytes.TrimRight(out, "\r\n"), err
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		return nil, err
	}
}

func (a *Adapter) Preflight(adapter.WriteOptions) error {
	if !adapter.DirExists(a.home) {
		return fmt.Errorf("%w: Claude Code home %s does not exist (is Claude Code installed? use --home claude=<dir>)", errs.ErrNotFound, a.home)
	}
	return nil
}
