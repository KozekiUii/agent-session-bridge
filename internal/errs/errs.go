// Package errs defines sentinel errors shared across asb and maps them to exit codes.
package errs

import "errors"

var (
	ErrUsage          = errors.New("usage error")
	ErrSourceChanging = errors.New("source session is being written; retry later")
	ErrUnsupported    = errors.New("unsupported format or version")
	ErrTargetRunning  = errors.New("target application is running")
	ErrNotFound       = errors.New("not found")
	ErrExists         = errors.New("target already exists")
)

// ExitCode maps an error to the exit codes documented in spec §7.
func ExitCode(err error) int {
	switch {
	case err == nil:
		return 0
	case errors.Is(err, ErrUsage):
		return 2
	case errors.Is(err, ErrSourceChanging):
		return 3
	case errors.Is(err, ErrUnsupported):
		return 4
	case errors.Is(err, ErrTargetRunning):
		return 5
	default:
		return 1
	}
}
