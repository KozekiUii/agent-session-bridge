package main

import (
	"fmt"
	"io"
)

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, "usage: asb <command> [flags]")
		return 2
	}
	switch args[0] {
	case "version":
		fmt.Fprintf(stdout, "asb %s\n", version)
		return 0
	default:
		fmt.Fprintf(stderr, "asb: unknown command %q\n", args[0])
		return 2
	}
}
