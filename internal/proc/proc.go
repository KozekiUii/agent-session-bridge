// Package proc detects running agent applications and probes CLI versions.
package proc

import (
	"context"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

type Process struct {
	PID uint32
	Exe string // full image path when available, otherwise the base name
}

// Running reports whether any process executable satisfies match.
func Running(match func(exe string) bool) (bool, error) {
	ps, err := List()
	if err != nil {
		return false, err
	}
	for _, p := range ps {
		if match(p.Exe) {
			return true, nil
		}
	}
	return false, nil
}

// ExeNamed matches executable base names case-insensitively.
func ExeNamed(names ...string) func(string) bool {
	return func(exe string) bool {
		base := filepath.Base(strings.ReplaceAll(exe, `\`, "/"))
		for _, n := range names {
			if strings.EqualFold(base, n) {
				return true
			}
		}
		return false
	}
}

// Version runs "<exe> <args...>" (default "--version") with a 5s timeout and
// returns the first output line, or "" when the tool is missing or fails.
func Version(exe string, args ...string) string {
	path, err := exec.LookPath(exe)
	if err != nil {
		return ""
	}
	if len(args) == 0 {
		args = []string{"--version"}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, path, args...).Output()
	if err != nil {
		return ""
	}
	line := strings.TrimSpace(string(out))
	if i := strings.IndexAny(line, "\r\n"); i >= 0 {
		line = line[:i]
	}
	return line
}
