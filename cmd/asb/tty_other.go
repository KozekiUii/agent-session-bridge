//go:build !windows && !linux && !darwin && !freebsd && !openbsd && !netbsd

package main

func isInteractiveTerminal() bool { return false }
