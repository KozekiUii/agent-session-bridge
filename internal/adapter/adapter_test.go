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

func TestSameDirCrossPlatformAndExtendedPrefix(t *testing.T) {
	yes := [][2]string{
		{`E:\Study\科研`, `e:\Study\科研`},
		{`E:\Study\科研\`, `e:/Study/科研`},
		{`\\?\E:\Study\科研`, `e:\Study\科研`},
		{`\\?\UNC\server\share\repo`, `\\SERVER\share\repo\`},
		{`C:\`, `c:/`},
		{`/home/u/proj/`, `/home/u/proj`},
	}
	for _, c := range yes {
		if !SameDir(c[0], c[1]) {
			t.Errorf("SameDir(%q, %q) = false, want true", c[0], c[1])
		}
	}
	no := [][2]string{
		{`E:\Study\科研`, `D:\Workspace\AGY`},
		{`\\server\share\a`, `\\server\share\b`},
		{"", `E:\Study\科研`},
	}
	for _, c := range no {
		if SameDir(c[0], c[1]) {
			t.Errorf("SameDir(%q, %q) = true, want false", c[0], c[1])
		}
	}
}
