package fsx

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/KozekiUii/agent-session-bridge/internal/errs"
)

func TestPublishNoClobber(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "sub", "a.jsonl")
	if err := PublishNoClobber(p, []byte("one\n")); err != nil {
		t.Fatal(err)
	}
	err := PublishNoClobber(p, []byte("two\n"))
	if !errors.Is(err, errs.ErrExists) {
		t.Fatalf("second publish err = %v, want ErrExists", err)
	}
	got, _ := os.ReadFile(p)
	if string(got) != "one\n" {
		t.Fatalf("content overwritten: %q", got)
	}
	entries, _ := os.ReadDir(filepath.Dir(p))
	if len(entries) != 1 {
		t.Fatalf("leftover temp files: %v", entries)
	}
}

func TestAppendLineAddsMissingNewline(t *testing.T) {
	p := filepath.Join(t.TempDir(), "idx.jsonl")
	os.WriteFile(p, []byte(`{"a":1}`), 0o600)
	if err := AppendLine(p, []byte(`{"b":2}`)); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(p)
	if string(got) != "{\"a\":1}\n{\"b\":2}\n" {
		t.Fatalf("got %q", got)
	}
}

func TestReadFirstLineAndHead(t *testing.T) {
	p := filepath.Join(t.TempDir(), "f.jsonl")
	os.WriteFile(p, []byte("\xef\xbb\xbffirst\r\nsecond\nthird"), 0o600)
	line, err := ReadFirstLine(p, 1024)
	if err != nil || string(line) != "first" {
		t.Fatalf("ReadFirstLine = %q, %v", line, err)
	}
	head, err := ReadHead(p, 10)
	if err != nil || string(head) != "\xef\xbb\xbffirst\r\n" {
		t.Fatalf("ReadHead = %q, %v", head, err)
	}
	data, err := ReadStable(p)
	if err != nil || len(data) == 0 {
		t.Fatalf("ReadStable = %d bytes, %v", len(data), err)
	}
}

func TestPrivateDirUsesASBHome(t *testing.T) {
	t.Setenv("ASB_HOME", t.TempDir())
	d, err := PrivateDir("manifests")
	if err != nil {
		t.Fatal(err)
	}
	if st, err := os.Stat(d); err != nil || !st.IsDir() {
		t.Fatalf("dir not created: %v", err)
	}
}

func TestReplaceFileOverwritesAtomically(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "cache.pb")
	if err := ReplaceFile(p, []byte("v1")); err != nil {
		t.Fatalf("ReplaceFile create: %v", err)
	}
	if err := ReplaceFile(p, []byte("v2-longer")); err != nil {
		t.Fatalf("ReplaceFile overwrite: %v", err)
	}
	got, err := os.ReadFile(p)
	if err != nil || string(got) != "v2-longer" {
		t.Fatalf("got %q (%v), want v2-longer", got, err)
	}
	ents, _ := os.ReadDir(dir)
	if len(ents) != 1 || ents[0].Name() != "cache.pb" {
		t.Fatalf("leftover files: %v", ents)
	}
}
