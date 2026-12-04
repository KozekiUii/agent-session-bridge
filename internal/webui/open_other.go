//go:build !windows

package webui

import (
	"fmt"
	"os/exec"
	"runtime"

	"github.com/KozekiUii/agent-session-bridge/internal/errs"
)

// OpenBrowser opens a validated loopback launch URL in the default browser.
func OpenBrowser(rawURL string) error {
	if err := validateLaunchURL(rawURL); err != nil {
		return err
	}
	var bin string
	switch runtime.GOOS {
	case "darwin":
		bin = "open"
	case "linux":
		bin = "xdg-open"
	default:
		return fmt.Errorf("%w: cannot open browser on %s", errs.ErrUnsupported, runtime.GOOS)
	}
	cmd := exec.Command(bin, rawURL)
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("launch browser (%s): %w", bin, err)
	}
	go func() { _ = cmd.Wait() }()
	return nil
}
