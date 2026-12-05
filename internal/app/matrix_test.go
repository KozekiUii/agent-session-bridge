package app

import (
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/KozekiUii/agent-session-bridge/internal/adapter"
	"github.com/KozekiUii/agent-session-bridge/internal/adapter/agy"
	"github.com/KozekiUii/agent-session-bridge/internal/errs"
	"github.com/KozekiUii/agent-session-bridge/internal/ir"
	"github.com/KozekiUii/agent-session-bridge/internal/registry"
)

func messageTexts(s *ir.Session) string {
	var b []string
	for _, e := range s.Events {
		if e.Kind == ir.KindMessage {
			b = append(b, e.Text)
		}
	}
	return strings.Join(b, "\n")
}

func countKind(s *ir.Session, k ir.Kind) int {
	n := 0
	for _, e := range s.Events {
		if e.Kind == k {
			n++
		}
	}
	return n
}

func TestRouteMatrix(t *testing.T) {
	restoreRun := agy.SetRunningCheck(func(func(string) bool) (bool, error) { return false, nil })
	defer restoreRun()
	restoreVer := agy.SetVersionCheck(func(string, ...string) string { return "9.9.9-unverified" })
	defer restoreVer()
	for _, from := range registry.Names {
		for _, to := range registry.Names {
			t.Run(from+"->"+to, func(t *testing.T) {
				reg, _ := setup(t)
				src, info, err := reg.Find(from+":"+strings.SplitN(fixtureID(from), "-", 2)[0], "")
				if err != nil {
					t.Fatal(err)
				}
				orig, err := src.Read(info.Path)
				if err != nil {
					t.Fatal(err)
				}
				res, err := Migrate(reg, src, info, Options{To: to})
				if err != nil {
					t.Fatal(err)
				}
				if strings.HasPrefix(to, "agy-") {
					if res.Mode != ModeHandoff || res.FallbackReason != "" || res.TargetSHA256 == "" {
						t.Fatalf("agy target must default to handoff cleanly: %+v", res)
					}
					mdBytes, err := os.ReadFile(res.Path)
					if err != nil {
						t.Fatalf("read handoff %s: %v", res.Path, err)
					}
					md := string(mdBytes)
					if !strings.Contains(md, "# Session handoff") ||
						!strings.Contains(md, "Fix the failing test in calc.go") ||
						!strings.Contains(md, "wait for the user's next instruction") {
						t.Fatalf("handoff content incomplete:\n%s", md)
					}
					last := orig.Events[len(orig.Events)-1]
					if last.Kind == ir.KindMessage && !strings.Contains(md, last.Text) {
						t.Fatalf("last message %q missing in handoff", last.Text)
					}
					if _, err := Migrate(reg, src, info, Options{To: to, Mode: ModeNative}); !errors.Is(err, errs.ErrUnsupported) {
						t.Fatalf("explicit native for %s err = %v, want ErrUnsupported", to, err)
					}
					return
				}
				if res.Mode != ModeNative {
					t.Fatalf("expected native mode for %s, got %s", to, res.Mode)
				}
				dst, _ := reg.Get(to)
				back, err := dst.Read(res.Path)
				if err != nil {
					t.Fatalf("read back: %v", err)
				}
				got := messageTexts(back)
				if !strings.Contains(got, "Fix the failing test in calc.go") {
					t.Fatalf("first user message lost:\n%s", got)
				}
				last := orig.Events[len(orig.Events)-1]
				if last.Kind == ir.KindMessage && !strings.Contains(got, last.Text) {
					t.Fatalf("last message %q lost:\n%s", last.Text, got)
				}
				if from == to {
					if countKind(back, ir.KindToolCall) != countKind(orig, ir.KindToolCall) {
						t.Fatalf("same-format must preserve tool calls")
					}
				} else if countKind(back, ir.KindToolCall) != 0 {
					t.Fatalf("cross-format must render tools as text")
				}
			})
		}
	}
}

func fixtureID(tool string) string {
	switch tool {
	case "claude":
		return "11111111-1111-4111-8111-111111111111"
	case "codex":
		return "01900000-0000-7000-8000-000000000002"
	case "pi":
		return "01900000-0000-7000-8000-0000000000aa"
	case "agy-desktop":
		return "22222222-2222-4222-8222-222222222222"
	default:
		return "33333333-3333-4333-8333-333333333333"
	}
}

func TestAntigravityNativeMatrix(t *testing.T) {
	restore := agy.SetRunningCheck(func(func(string) bool) (bool, error) { return false, nil })
	defer restore()
	for _, from := range registry.Names {
		for _, to := range []string{agy.NameDesktop, agy.NameCLI} {
			t.Run(from+"->"+to+"(native)", func(t *testing.T) {
				reg, _ := setup(t)
				src, info, err := reg.Find(from+":"+strings.SplitN(fixtureID(from), "-", 2)[0], "")
				if err != nil {
					t.Fatal(err)
				}
				orig, err := src.Read(info.Path)
				if err != nil {
					t.Fatal(err)
				}
				res, err := Migrate(reg, src, info, Options{To: to, Mode: ModeNative, Experimental: true})
				if err != nil {
					t.Fatalf("native migrate failed: %v", err)
				}
				if res.Mode != ModeNative || res.ID == "" || res.TargetSHA256 == "" || res.Manifest == "" {
					t.Fatalf("result = %+v", res)
				}
				dst, _ := reg.Get(to)
				back, err := dst.Read(res.Path)
				if err != nil {
					t.Fatalf("read back: %v", err)
				}
				got := messageTexts(back)
				if !strings.Contains(got, "Fix the failing test in calc.go") {
					t.Fatalf("first user message lost:\n%s", got)
				}
				last := orig.Events[len(orig.Events)-1]
				if last.Kind == ir.KindMessage && !strings.Contains(got, last.Text) {
					t.Fatalf("last message %q lost:\n%s", last.Text, got)
				}
				// Antigravity native targets preserve structured tool calls and readable thinking
				// across all source formats so Desktop/CLI render native collapsible steps.
				if countKind(back, ir.KindToolCall) != countKind(orig, ir.KindToolCall) {
					t.Fatalf("agy native must preserve tool calls: got %d, want %d", countKind(back, ir.KindToolCall), countKind(orig, ir.KindToolCall))
				}
				if countKind(back, ir.KindThinking) != countKind(orig, ir.KindThinking) {
					t.Fatalf("agy native must preserve thinking blocks: got %d, want %d", countKind(back, ir.KindThinking), countKind(orig, ir.KindThinking))
				}
				list, err := dst.List(adapter.ListFilter{Cwd: orig.Cwd})
				if err != nil {
					t.Fatal(err)
				}
				found := false
				for _, item := range list {
					if item.ID == res.ID {
						found = true
						break
					}
				}
				if !found {
					t.Fatalf("newly migrated %s session %s not returned by List", to, res.ID)
				}
			})
		}
	}
}
