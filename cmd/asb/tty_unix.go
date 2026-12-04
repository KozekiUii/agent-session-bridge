//go:build linux || darwin || freebsd || openbsd || netbsd

package main

import (
	"os"

	"golang.org/x/sys/unix"
)

func isInteractiveTerminal() bool {
	return isTerminalHandle(os.Stdin) && isTerminalHandle(os.Stdout)
}

func isTerminalHandle(f *os.File) bool {
	if f == nil {
		return false
	}
	_, err := unix.IoctlGetTermios(int(f.Fd()), ioctlReadTermios)
	return err == nil
}
