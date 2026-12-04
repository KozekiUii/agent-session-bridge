//go:build !windows

package proc

import (
	"fmt"

	"github.com/KozekiUii/agent-session-bridge/internal/errs"
)

func List() ([]Process, error) {
	return nil, fmt.Errorf("%w: process detection is implemented for Windows only in v1", errs.ErrUnsupported)
}
