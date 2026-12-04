//go:build windows

package webui

import (
	"fmt"
	"os/exec"
	"path/filepath"

	"golang.org/x/sys/windows"
)

// OpenBrowser opens a validated loopback launch URL in the user's default
// Windows browser via %SystemRoot%\System32\rundll32.exe without invoking cmd.exe.
func OpenBrowser(rawURL string) error {
	if err := validateLaunchURL(rawURL); err != nil {
		return err
	}
	sysDir, err := windows.GetSystemDirectory()
	if err != nil {
		return fmt.Errorf("locate Windows System32 directory: %w", err)
	}
	exe := filepath.Join(sysDir, "rundll32.exe")
	cmd := exec.Command(exe, "url.dll,FileProtocolHandler", rawURL)
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("launch browser: %w", err)
	}
	go func() { _ = cmd.Wait() }()
	return nil
}
