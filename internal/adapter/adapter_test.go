package adapter

import (
	"runtime"
	"testing"
	"time"
)

func TestApplyFilter(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("relies on Windows path semantics")
	}
	now := time.Now()
	in := []SessionInfo{
		{ID: "old", Cwd: `D:\work\calc`, UpdatedAt: now.Add(-time.Hour)},
		{ID: "new", Cwd: `d:/work/calc/`, UpdatedAt: now},
		{ID: "other", Cwd: `D:\elsewhere`, UpdatedAt: now},
		{ID: "empty", Cwd: `D:\work\calc`, UpdatedAt: now, Empty: true},
	}
	got := ApplyFilter(in, ListFilter{Cwd: `D:\work\calc`, Limit: 5})
	if len(got) != 2 || got[0].ID != "new" || got[1].ID != "old" {
		t.Fatalf("got %+v", got)
	}
	if n := len(ApplyFilter(in, ListFilter{IncludeEmpty: true})); n != 4 {
		t.Fatalf("include empty: %d", n)
	}
}
