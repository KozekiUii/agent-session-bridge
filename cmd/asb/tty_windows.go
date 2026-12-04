//go:build windows

package main

import (
	"os"

	"golang.org/x/sys/windows"
)

// isInteractiveTerminal reports true only when both stdin and stdout are real
// Windows console handles (true for Explorer double-click and interactive
// terminals; false for NUL, pipes, and redirected files).
func isInteractiveTerminal() bool {
	return isConsoleHandle(os.Stdin) && isConsoleHandle(os.Stdout)
}

func isConsoleHandle(f *os.File) bool {
	if f == nil {
		return false
	}
	var mode uint32
	return windows.GetConsoleMode(windows.Handle(f.Fd()), &mode) == nil
}
