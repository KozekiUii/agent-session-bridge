package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"text/tabwriter"

	"github.com/KozekiUii/agent-session-bridge/internal/adapter"
	"github.com/KozekiUii/agent-session-bridge/internal/app"
	"github.com/KozekiUii/agent-session-bridge/internal/errs"
	"github.com/KozekiUii/agent-session-bridge/internal/fsx"
	"github.com/KozekiUii/agent-session-bridge/internal/ir"
	"github.com/KozekiUii/agent-session-bridge/internal/registry"
	"github.com/KozekiUii/agent-session-bridge/internal/webui"
)

const usageText = `asb - migrate coding-agent sessions between Claude Code, Codex, Pi and Antigravity

Usage:
  asb         Launch the local Web UI when run interactively (e.g. double-click asb.exe)
  asb ui      [--addr 127.0.0.1:0] [--no-open]
  asb list    [--from <tool>] [--cwd <dir> | --all] [--include-empty] [--limit N] [--json]
  asb inspect <session> [--from <tool>] [--json]
  asb migrate [<session>] --to <tool> [--from <tool>] [--latest] [--mode native|handoff]
              [--experimental] [--cwd <dir>] [--budget N] [--dry-run] [--json]
  asb export  <session> [--format md|ir] [--from <tool>] [--budget N] [-o <file>]
  asb doctor  [--json]
  asb version

Sessions: <tool>:<id>, a unique id prefix, or a session file path.
Tools: claude, codex, pi, agy-desktop, agy-cli.  Every command accepts --home <tool>=<dir> (repeatable).
`

type env struct {
	stdin          io.Reader
	stdout, stderr io.Writer
	isTTY          bool
}

func run(args []string, stdout, stderr io.Writer) int {
	return runWith(args, os.Stdin, stdout, stderr, isInteractiveTerminal())
}

func runWith(args []string, stdin io.Reader, stdout, stderr io.Writer, tty bool) int {
	e := &env{stdin: stdin, stdout: stdout, stderr: stderr, isTTY: tty}
	var err error
	if len(args) == 0 {
		if !e.isTTY {
			fmt.Fprint(stderr, usageText)
			return 2
		}
		err = e.ui(nil)
	} else {
		switch args[0] {
		case "version":
			fmt.Fprintf(stdout, "asb %s\n", version)
		case "help", "-h", "--help":
			fmt.Fprint(stdout, usageText)
		case "ui":
			err = e.ui(args[1:])
		case "list":
			err = e.list(args[1:])
		case "inspect":
			err = e.inspect(args[1:])
		case "migrate":
			err = e.migrate(args[1:])
		case "export":
			err = e.export(args[1:])
		case "doctor":
			err = e.doctor(args[1:])
		default:
			err = fmt.Errorf("%w: unknown command %q", errs.ErrUsage, args[0])
		}
	}
	if err != nil {
		fmt.Fprintf(stderr, "asb: %v\n", err)
		if errors.Is(err, errs.ErrUsage) {
			fmt.Fprintln(stderr, "run 'asb help' for usage")
		}
		return errs.ExitCode(err)
	}
	return 0
}

type homeFlags map[string]string

func (h homeFlags) String() string { return "" }
func (h homeFlags) Set(v string) error {
	k, dir, ok := strings.Cut(v, "=")
	if !ok || k == "" || dir == "" {
		return fmt.Errorf("want <tool>=<dir>, got %q", v)
	}
	h[k] = dir
	return nil
}

type cmdFlags struct {
	fs    *flag.FlagSet
	homes homeFlags
	json  bool
}

func newBaseFlags(name string, stderr io.Writer) *cmdFlags {
	c := &cmdFlags{fs: flag.NewFlagSet(name, flag.ContinueOnError), homes: homeFlags{}}
	c.fs.SetOutput(stderr)
	c.fs.Var(c.homes, "home", "override a tool home: <tool>=<dir> (repeatable)")
	return c
}

func newFlags(name string, stderr io.Writer) *cmdFlags {
	c := newBaseFlags(name, stderr)
	c.fs.BoolVar(&c.json, "json", false, "machine-readable JSON output")
	return c
}

// parse accepts flags both before and after positional arguments.
func (c *cmdFlags) parse(args []string) ([]string, error) {
	var pos []string
	for {
		if err := c.fs.Parse(args); err != nil {
			return nil, fmt.Errorf("%w: %v", errs.ErrUsage, err)
		}
		rest := c.fs.Args()
		if len(rest) == 0 {
			return pos, nil
		}
		pos = append(pos, rest[0])
		args = rest[1:]
	}
}

func (c *cmdFlags) registry() (*registry.Registry, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, fmt.Errorf("locate user home: %w", err)
	}
	homes, err := registry.ResolveHomes(c.homes, os.Getenv, home)
	if err != nil {
		return nil, err
	}
	return registry.New(homes), nil
}

func writeJSON(w io.Writer, v any) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	enc.SetEscapeHTML(false)
	return enc.Encode(v)
}

func short(s adapter.SessionInfo) string {
	id := s.ID
	if len(id) > 13 {
		id = id[:13]
	}
	return s.Tool + ":" + id
}

func (e *env) list(args []string) error {
	c := newFlags("list", e.stderr)
	from := c.fs.String("from", "", "only this tool")
	cwd := c.fs.String("cwd", "", "only sessions recorded in this directory (default: current directory)")
	all := c.fs.Bool("all", false, "sessions from every directory")
	empty := c.fs.Bool("include-empty", false, "include sessions without messages")
	limit := c.fs.Int("limit", 20, "maximum sessions to show (0 = no limit)")
	pos, err := c.parse(args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return fmt.Errorf("%w: list takes no positional arguments", errs.ErrUsage)
	}
	reg, err := c.registry()
	if err != nil {
		return err
	}
	if *from != "" {
		if _, err := reg.Get(*from); err != nil {
			return err
		}
	}
	filter := adapter.ListFilter{IncludeEmpty: *empty}
	if !*all {
		filter.Cwd = *cwd
		if filter.Cwd == "" {
			if filter.Cwd, err = os.Getwd(); err != nil {
				return err
			}
		}
	}
	var out []adapter.SessionInfo
	for _, a := range reg.All() {
		if *from != "" && a.Name() != *from {
			continue
		}
		l, err := a.List(filter)
		if err != nil {
			return fmt.Errorf("list %s: %w", a.Name(), err)
		}
		out = append(out, l...)
	}
	out = adapter.ApplyFilter(out, adapter.ListFilter{IncludeEmpty: true, Limit: *limit})
	if c.json {
		return writeJSON(e.stdout, out)
	}
	if len(out) == 0 {
		fmt.Fprintln(e.stdout, "no sessions found (try --all)")
		return nil
	}
	tw := tabwriter.NewWriter(e.stdout, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "SESSION\tUPDATED\tTITLE\tCWD")
	for _, s := range out {
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", short(s), s.UpdatedAt.Local().Format("2006-01-02 15:04"), s.Title, s.Cwd)
	}
	return tw.Flush()
}

func (e *env) resolve(reg *registry.Registry, pos []string, from string, latest bool) (adapter.Adapter, adapter.SessionInfo, error) {
	switch {
	case len(pos) > 1:
		return nil, adapter.SessionInfo{}, fmt.Errorf("%w: expected one session reference, got %d", errs.ErrUsage, len(pos))
	case len(pos) == 1:
		return reg.Find(pos[0], from)
	case latest:
		wd, err := os.Getwd()
		if err != nil {
			return nil, adapter.SessionInfo{}, err
		}
		return reg.Latest(from, wd)
	case e.isTTY:
		return e.pick(reg, from)
	default:
		return nil, adapter.SessionInfo{}, fmt.Errorf("%w: missing session reference (pass <session> or --latest)", errs.ErrUsage)
	}
}

func (e *env) pick(reg *registry.Registry, from string) (adapter.Adapter, adapter.SessionInfo, error) {
	none := adapter.SessionInfo{}
	wd, err := os.Getwd()
	if err != nil {
		return nil, none, err
	}
	var cands []adapter.SessionInfo
	for _, a := range reg.All() {
		if from != "" && a.Name() != from {
			continue
		}
		l, err := a.List(adapter.ListFilter{Cwd: wd, Limit: 15})
		if err != nil {
			return nil, none, fmt.Errorf("list %s: %w", a.Name(), err)
		}
		cands = append(cands, l...)
	}
	cands = adapter.ApplyFilter(cands, adapter.ListFilter{IncludeEmpty: true, Limit: 15})
	if len(cands) == 0 {
		return nil, none, fmt.Errorf("%w: no sessions recorded in %s; pass a session reference or run 'asb list --all'", errs.ErrNotFound, wd)
	}
	for i, s := range cands {
		fmt.Fprintf(e.stdout, "%2d) %-22s %s  %s\n", i+1, short(s), s.UpdatedAt.Local().Format("01-02 15:04"), s.Title)
	}
	fmt.Fprint(e.stdout, "Select a session number: ")
	line, _ := bufio.NewReader(e.stdin).ReadString('\n')
	n, err := strconv.Atoi(strings.TrimSpace(line))
	if err != nil || n < 1 || n > len(cands) {
		return nil, none, fmt.Errorf("%w: invalid selection %q", errs.ErrUsage, strings.TrimSpace(line))
	}
	fmt.Fprintln(e.stdout)
	a, err := reg.Get(cands[n-1].Tool)
	return a, cands[n-1], err
}

func (e *env) inspect(args []string) error {
	c := newFlags("inspect", e.stderr)
	from := c.fs.String("from", "", "source tool when the reference is ambiguous")
	pos, err := c.parse(args)
	if err != nil {
		return err
	}
	reg, err := c.registry()
	if err != nil {
		return err
	}
	a, info, err := e.resolve(reg, pos, *from, false)
	if err != nil {
		return err
	}
	st, err := app.Inspect(a, info)
	if err != nil {
		return err
	}
	if c.json {
		return writeJSON(e.stdout, st)
	}
	fmt.Fprintf(e.stdout, "Session: %s\nFile:    %s\nTitle:   %s\nCwd:     %s\nModel:   %s\nEvents:  %s\nLosses:  %s\n",
		st.Source.Ref(), st.Source.Path, st.Title, st.Cwd, st.Model, ir.Losses(st.Counts), st.Losses)
	return nil
}

func (e *env) migrate(args []string) error {
	c := newFlags("migrate", e.stderr)
	to := c.fs.String("to", "", "target tool (required)")
	from := c.fs.String("from", "", "source tool")
	latest := c.fs.Bool("latest", false, "use the newest session recorded in the current directory")
	mode := c.fs.String("mode", "", "native or handoff (default depends on the target)")
	cwd := c.fs.String("cwd", "", "working directory recorded in the target session (default: source cwd)")
	budget := c.fs.Int("budget", 0, "handoff character budget (default 60000)")
	dry := c.fs.Bool("dry-run", false, "read, convert and validate without writing anything")
	experimental := c.fs.Bool("experimental", false, "allow native writes to unverified target versions (Antigravity)")
	pos, err := c.parse(args)
	if err != nil {
		return err
	}
	if *to == "" {
		return fmt.Errorf("%w: --to is required", errs.ErrUsage)
	}
	reg, err := c.registry()
	if err != nil {
		return err
	}
	if _, err := reg.Get(*to); err != nil {
		return err
	}
	a, info, err := e.resolve(reg, pos, *from, *latest)
	if err != nil {
		return err
	}
	res, err := app.Migrate(reg, a, info, app.Options{To: *to, Mode: *mode, Cwd: *cwd, DryRun: *dry, Experimental: *experimental, Budget: *budget})
	if err != nil {
		return err
	}
	if c.json {
		return writeJSON(e.stdout, res)
	}
	verb := "Migrated"
	if res.DryRun {
		verb = "Dry run:"
	}
	fmt.Fprintf(e.stdout, "%s %s -> %s (%s)\n", verb, res.Source.Ref(), res.Target, res.Mode)
	if res.FallbackReason != "" {
		fmt.Fprintf(e.stdout, "  Fallback: native write unavailable: %s\n", res.FallbackReason)
	}
	if res.ID != "" {
		fmt.Fprintf(e.stdout, "  New ID:   %s\n", res.ID)
	}
	fmt.Fprintf(e.stdout, "  File:     %s\n  Events:   %d\n  Losses:   %s\n  Continue: %s\n", res.Path, res.Events, res.Losses, res.ResumeHint)
	return nil
}

func (e *env) export(args []string) error {
	c := newFlags("export", e.stderr)
	from := c.fs.String("from", "", "source tool when the reference is ambiguous")
	format := c.fs.String("format", "md", "md (handoff Markdown) or ir (portable JSON)")
	budget := c.fs.Int("budget", 0, "Markdown character budget (default 60000)")
	out := c.fs.String("o", "", "write to this file instead of stdout (never overwrites)")
	pos, err := c.parse(args)
	if err != nil {
		return err
	}
	reg, err := c.registry()
	if err != nil {
		return err
	}
	a, info, err := e.resolve(reg, pos, *from, false)
	if err != nil {
		return err
	}
	data, err := app.Export(a, info, *format, *budget)
	if err != nil {
		return err
	}
	if *out == "" {
		_, err = e.stdout.Write(data)
		return err
	}
	return fsx.PublishNoClobber(*out, data)
}

func (e *env) doctor(args []string) error {
	c := newFlags("doctor", e.stderr)
	if _, err := c.parse(args); err != nil {
		return err
	}
	reg, err := c.registry()
	if err != nil {
		return err
	}
	appDir, _ := fsx.AppDir()
	var ins []adapter.Installation
	for _, a := range reg.All() {
		ins = append(ins, a.Detect())
	}
	if c.json {
		return writeJSON(e.stdout, map[string]any{"version": version, "app_dir": appDir, "tools": ins})
	}
	fmt.Fprintf(e.stdout, "asb %s (state dir: %s)\n\n", version, appDir)
	yes := func(b bool) string {
		if b {
			return "yes"
		}
		return "no"
	}
	tw := tabwriter.NewWriter(e.stdout, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "TOOL\tHOME\tFOUND\tSESSIONS\tVERSION\tRUNNING")
	for _, i := range ins {
		fmt.Fprintf(tw, "%s\t%s\t%s\t%d\t%s\t%s\n", i.Tool, i.Home, yes(i.HomeExists), i.Sessions, i.Version, yes(i.Running))
	}
	return tw.Flush()
}

func (e *env) ui(args []string) error {
	c := newBaseFlags("ui", e.stderr)
	addr := c.fs.String("addr", "127.0.0.1:0", "loopback listen address (127.0.0.1, localhost, or [::1])")
	noOpen := c.fs.Bool("no-open", false, "print the local URL without opening the default browser")
	pos, err := c.parse(args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return fmt.Errorf("%w: ui takes no positional arguments", errs.ErrUsage)
	}
	reg, err := c.registry()
	if err != nil {
		return err
	}
	srv := webui.New(reg, version)
	ln, launchURL, err := srv.Listen(*addr)
	if err != nil {
		return err
	}
	fmt.Fprintf(e.stdout, "asb %s Web UI: %s\n", version, launchURL)
	fmt.Fprintln(e.stdout, `Press Ctrl+C or click "关闭服务" in the browser to stop.`)
	if !*noOpen {
		if oerr := webui.OpenBrowser(launchURL); oerr != nil {
			fmt.Fprintf(e.stderr, "asb: could not open browser automatically (%v); open the URL above manually\n", oerr)
		}
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	return srv.Serve(ctx, ln)
}
