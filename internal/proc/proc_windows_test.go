//go:build windows

package proc

import (
	"os"
	"strings"
	"testing"
)

func TestListFindsCurrentProcess(t *testing.T) {
	self, _ := os.Executable()
	ps, err := List()
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range ps {
		if strings.EqualFold(p.Exe, self) {
			return
		}
	}
	t.Fatalf("current executable %s not found among %d processes", self, len(ps))
}
