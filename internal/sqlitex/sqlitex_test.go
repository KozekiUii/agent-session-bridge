package sqlitex

import (
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/KozekiUii/agent-session-bridge/internal/errs"
	_ "modernc.org/sqlite"
)

func TestSnapshotReadOnlyCapturesWALAndCleansUp(t *testing.T) {
	asbHome := t.TempDir()
	t.Setenv("ASB_HOME", asbHome)

	dir := filepath.Join(t.TempDir(), "测试 目录")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	dbPath := filepath.Join(dir, "live.db")

	wdb, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer wdb.Close()

	stmts := []string{
		`PRAGMA journal_mode=WAL;`,
		`PRAGMA wal_autocheckpoint=0;`,
		`PRAGMA user_version=1;`,
		`CREATE TABLE items (id INTEGER PRIMARY KEY, val TEXT);`,
		`INSERT INTO items VALUES (1, 'base');`,
		`PRAGMA wal_checkpoint(TRUNCATE);`,
		`INSERT INTO items VALUES (2, 'in-wal-only');`,
	}
	for _, q := range stmts {
		if _, err := wdb.Exec(q); err != nil {
			t.Fatalf("exec %q: %v", q, err)
		}
	}

	// Confirm the second row really sits in -wal.
	if st, err := os.Stat(dbPath + "-wal"); err != nil || st.Size() == 0 {
		t.Fatalf("expected non-empty WAL file, stat=%v err=%v", st, err)
	}

	snap, cleanup, err := SnapshotReadOnly(dbPath)
	if err != nil {
		t.Fatalf("SnapshotReadOnly: %v", err)
	}

	ver, err := UserVersion(snap)
	if err != nil || ver != 1 {
		cleanup()
		t.Fatalf("UserVersion = %d, %v", ver, err)
	}
	rows, err := snap.Query(`SELECT id, val FROM items ORDER BY id`)
	if err != nil {
		cleanup()
		t.Fatal(err)
	}
	var got []string
	for rows.Next() {
		var id int
		var val string
		if err := rows.Scan(&id, &val); err != nil {
			rows.Close()
			cleanup()
			t.Fatal(err)
		}
		got = append(got, val)
	}
	rows.Close()
	if strings.Join(got, ",") != "base,in-wal-only" {
		cleanup()
		t.Fatalf("got rows %v, want [base in-wal-only]", got)
	}

	// Snapshot must be read-only (query_only=ON).
	if _, err := snap.Exec(`INSERT INTO items VALUES (3, 'nope')`); err == nil {
		cleanup()
		t.Fatal("snapshot accepted write, expected read-only")
	}

	cleanup()
	entries, err := os.ReadDir(filepath.Join(asbHome, "tmp"))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("leftover snapshot files in tmp: %v", entries)
	}
}

func TestSnapshotReadOnlyErrors(t *testing.T) {
	asbHome := t.TempDir()
	t.Setenv("ASB_HOME", asbHome)

	if _, _, err := SnapshotReadOnly(filepath.Join(t.TempDir(), "missing.db")); !errors.Is(err, errs.ErrNotFound) {
		t.Fatalf("missing err = %v, want ErrNotFound", err)
	}

	bad := filepath.Join(t.TempDir(), "bad.db")
	if err := os.WriteFile(bad, []byte("this is definitely not a sqlite database"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := SnapshotReadOnly(bad); !errors.Is(err, errs.ErrUnsupported) {
		t.Fatalf("bad db err = %v, want ErrUnsupported", err)
	}
	if entries, _ := os.ReadDir(filepath.Join(asbHome, "tmp")); len(entries) != 0 {
		t.Fatalf("leftover files after error: %v", entries)
	}
}

func TestCheckTables(t *testing.T) {
	t.Setenv("ASB_HOME", t.TempDir())
	dbPath := filepath.Join(t.TempDir(), "schema.db")
	wdb, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := wdb.Exec(`CREATE TABLE steps (idx INTEGER, step_type INTEGER, step_payload BLOB);`); err != nil {
		t.Fatal(err)
	}
	wdb.Close()

	snap, cleanup, err := SnapshotReadOnly(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()

	if err := CheckTables(snap, dbPath, map[string][]string{"steps": {"idx", "step_type", "step_payload"}}); err != nil {
		t.Fatalf("valid schema failed: %v", err)
	}
	if err := CheckTables(snap, dbPath, map[string][]string{"missing_tbl": {"id"}}); !errors.Is(err, errs.ErrUnsupported) || !strings.Contains(err.Error(), "missing_tbl") {
		t.Fatalf("missing table err = %v", err)
	}
	if err := CheckTables(snap, dbPath, map[string][]string{"steps": {"idx", "no_such_col"}}); !errors.Is(err, errs.ErrUnsupported) || !strings.Contains(err.Error(), "no_such_col") {
		t.Fatalf("missing col err = %v", err)
	}
}

func TestSnapshotReadOnlyCreatesNoSidecarsOnIdleWALDB(t *testing.T) {
	t.Setenv("ASB_HOME", t.TempDir())
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "idle.db")

	wdb, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`PRAGMA journal_mode=WAL;`,
		`CREATE TABLE t (v TEXT);`,
		`INSERT INTO t VALUES ('hello');`,
	} {
		if _, err := wdb.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	if err := wdb.Close(); err != nil {
		t.Fatal(err)
	}
	// Ensure clean idle state (no -wal/-shm left by writer close).
	_ = os.Remove(dbPath + "-wal")
	_ = os.Remove(dbPath + "-shm")

	snap, cleanup, err := SnapshotReadOnly(dbPath)
	if err != nil {
		t.Fatalf("SnapshotReadOnly: %v", err)
	}
	var got string
	if err := snap.QueryRow(`SELECT v FROM t`).Scan(&got); err != nil || got != "hello" {
		cleanup()
		t.Fatalf("got=%q err=%v", got, err)
	}
	cleanup()

	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(ents) != 1 || ents[0].Name() != "idle.db" {
		names := make([]string, len(ents))
		for i, e := range ents {
			names[i] = e.Name()
		}
		t.Fatalf("SnapshotReadOnly polluted source dir with sidecars: %v", names)
	}
}

func TestSnapshotReadOnlyHandlesOrphanWALWithoutCreatingSHM(t *testing.T) {
	t.Setenv("ASB_HOME", t.TempDir())
	srcDir := t.TempDir()
	livePath := filepath.Join(srcDir, "live.db")

	wdb, err := sql.Open("sqlite", livePath)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`PRAGMA journal_mode=WAL;`,
		`PRAGMA wal_autocheckpoint=0;`,
		`CREATE TABLE t (id INTEGER PRIMARY KEY, v TEXT);`,
		`INSERT INTO t VALUES (1, 'base');`,
		`PRAGMA wal_checkpoint(TRUNCATE);`,
		`INSERT INTO t VALUES (2, 'orphan-wal');`,
	} {
		if _, err := wdb.Exec(q); err != nil {
			wdb.Close()
			t.Fatal(err)
		}
	}
	// Copy .db and -wal (without -shm) into a clean directory to simulate an orphan WAL.
	orphanDir := t.TempDir()
	orphanDB := filepath.Join(orphanDir, "orphan.db")
	for _, suffix := range []string{"", "-wal"} {
		b, err := os.ReadFile(livePath + suffix)
		if err != nil {
			wdb.Close()
			t.Fatal(err)
		}
		if err := os.WriteFile(orphanDB+suffix, b, 0o600); err != nil {
			wdb.Close()
			t.Fatal(err)
		}
	}
	wdb.Close()

	snap, cleanup, err := SnapshotReadOnly(orphanDB)
	if err != nil {
		t.Fatalf("SnapshotReadOnly(orphan): %v", err)
	}
	var count int
	if err := snap.QueryRow(`SELECT COUNT(*) FROM t`).Scan(&count); err != nil || count != 2 {
		cleanup()
		t.Fatalf("count=%d err=%v, want 2", count, err)
	}
	cleanup()

	if _, err := os.Stat(orphanDB + "-shm"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("SnapshotReadOnly created -shm in source dir: err=%v", err)
	}
}
