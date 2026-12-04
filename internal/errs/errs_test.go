package errs

import (
	"errors"
	"fmt"
	"testing"
)

func TestExitCode(t *testing.T) {
	cases := []struct {
		err  error
		want int
	}{
		{nil, 0},
		{errors.New("boom"), 1},
		{fmt.Errorf("x: %w", ErrUsage), 2},
		{fmt.Errorf("x: %w", ErrSourceChanging), 3},
		{fmt.Errorf("x: %w", ErrUnsupported), 4},
		{fmt.Errorf("x: %w", ErrTargetRunning), 5},
	}
	for _, c := range cases {
		if got := ExitCode(c.err); got != c.want {
			t.Errorf("ExitCode(%v) = %d, want %d", c.err, got, c.want)
		}
	}
}
