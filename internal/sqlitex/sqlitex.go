// Package sqlitex provides safe, read-only SQLite snapshots (including WAL data)
// and schema verification without modifying source databases.
package sqlitex

import (
	"bytes"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"github.com/KozekiUii/agent-session-bridge/internal/errs"
	"github.com/KozekiUii/agent-session-bridge/internal/fsx"
	"github.com/KozekiUii/agent-session-bridge/internal/ids"
	_ "modernc.org/sqlite"
)

var sqliteMagic = []byte("SQLite format 3\x00")

// IsSQLiteFile reports whether path starts with the 16-byte SQLite 3 header.
func IsSQLiteFile(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	var hdr [16]byte
	if _, err := io.ReadFull(f, hdr[:]); err != nil {
		return false
	}
	return bytes.Equal(hdr[:], sqliteMagic)
}

// SnapshotReadOnly creates an isolated, point-in-time snapshot of path (capturing
// committed WAL frames via VACUUM INTO) under ~/.asb/tmp, verifies its integrity,
// and returns a read-only *sql.DB together with a cleanup function that closes
// the handle and removes the temporary snapshot file.
func SnapshotReadOnly(path string) (*sql.DB, func(), error) {
	st, err := os.Stat(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil, fmt.Errorf("%w: %s", errs.ErrNotFound, path)
		}
		return nil, nil, fmt.Errorf("stat %s: %w", path, err)
	}
	if st.IsDir() {
		return nil, nil, fmt.Errorf("%w: %s is a directory", errs.ErrUnsupported, path)
	}
	if !IsSQLiteFile(path) {
		return nil, nil, fmt.Errorf("%w: %s is not a SQLite database", errs.ErrUnsupported, path)
	}

	tmpDir, err := fsx.PrivateDir("tmp")
	if err != nil {
		return nil, nil, err
	}
	snapPath := filepath.Join(tmpDir, "snap-"+ids.Hex(16)+".db")
	removeSnap := func() {
		_ = os.Remove(snapPath)
		_ = os.Remove(snapPath + "-wal")
		_ = os.Remove(snapPath + "-shm")
	}

	var snapErr error
	hasSidecar := hasNonEmptyWAL(path) || fileExists(path+"-shm") || fileExists(path+"-journal")
	if !hasSidecar {
		// Truly idle database with no WAL/SHM/rollback-journal sidecars: immutable=1
		// prevents SQLite from creating -wal/-shm files in the source directory.
		snapErr = vacuumInto(path, snapPath, "mode=ro&immutable=1")
		after, statErr := os.Stat(path)
		changed := statErr != nil ||
			after.Size() != st.Size() ||
			!after.ModTime().Equal(st.ModTime()) ||
			hasNonEmptyWAL(path) ||
			fileExists(path+"-shm") ||
			fileExists(path+"-journal")
		if changed {
			removeSnap()
			if hasNonEmptyWAL(path) || fileExists(path+"-shm") || fileExists(path+"-journal") {
				snapErr = snapshotLiveWAL(path, tmpDir, snapPath)
			} else {
				return nil, nil, fmt.Errorf("%w: %s changed during immutable snapshot", errs.ErrSourceChanging, path)
			}
		}
	} else {
		snapErr = snapshotLiveWAL(path, tmpDir, snapPath)
	}
	if snapErr != nil {
		removeSnap()
		if errors.Is(snapErr, errs.ErrSourceChanging) || isBusyErr(snapErr) {
			return nil, nil, fmt.Errorf("%w: %s is busy or changing (%v)", errs.ErrSourceChanging, path, snapErr)
		}
		return nil, nil, fmt.Errorf("%w: snapshot %s: %v", errs.ErrUnsupported, path, snapErr)
	}

	snapURI, err := fileURI(snapPath, "mode=ro&_pragma=query_only(ON)")
	if err != nil {
		removeSnap()
		return nil, nil, err
	}
	snap, err := sql.Open("sqlite", snapURI)
	if err != nil {
		removeSnap()
		return nil, nil, fmt.Errorf("open snapshot %s: %w", snapPath, err)
	}
	snap.SetMaxOpenConns(1)

	var integrity string
	if err := snap.QueryRow("PRAGMA integrity_check").Scan(&integrity); err != nil || integrity != "ok" {
		_ = snap.Close()
		removeSnap()
		if err != nil {
			return nil, nil, fmt.Errorf("%w: integrity_check %s: %v", errs.ErrUnsupported, path, err)
		}
		return nil, nil, fmt.Errorf("%w: integrity_check %s returned %q", errs.ErrUnsupported, path, integrity)
	}

	var once sync.Once
	cleanup := func() {
		once.Do(func() {
			_ = snap.Close()
			removeSnap()
		})
	}
	return snap, cleanup, nil
}

func vacuumInto(srcPath, dstPath, query string) error {
	uri, err := fileURI(srcPath, query)
	if err != nil {
		return err
	}
	src, err := sql.Open("sqlite", uri)
	if err != nil {
		return err
	}
	src.SetMaxOpenConns(1)
	_, execErr := src.Exec("VACUUM INTO ?", dstPath)
	closeErr := src.Close()
	if execErr != nil {
		return execErr
	}
	return closeErr
}

func fileURI(path, query string) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	p := filepath.ToSlash(abs)
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	u := url.URL{Scheme: "file", Path: p, RawQuery: query}
	return u.String(), nil
}

func snapshotLiveWAL(srcPath, tmpDir, snapPath string) error {
	if fileExists(srcPath+"-shm") || fileExists(srcPath+"-journal") {
		// Active WAL (with existing -shm) or rollback journal: attach read-only
		// with SQLite locking; no new sidecar files are created.
		return vacuumInto(srcPath, snapPath, "mode=ro&_pragma=busy_timeout(3000)")
	}
	// Orphan non-empty -wal without -shm: stage .db and -wal into our private tmp dir
	// with joint cross-file stability checks so SQLite recovers the copy without
	// creating -shm in the source directory or pairing pre/post-checkpoint files.
	beforeDB, err := os.Stat(srcPath)
	if err != nil {
		return err
	}
	dbBytes, err := fsx.ReadStable(srcPath)
	if err != nil {
		return err
	}
	walBytes, err := fsx.ReadStable(srcPath + "-wal")
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("%w: %s-wal disappeared while staging", errs.ErrSourceChanging, srcPath)
		}
		return err
	}
	afterDB, err := os.Stat(srcPath)
	if err != nil ||
		afterDB.Size() != beforeDB.Size() ||
		!afterDB.ModTime().Equal(beforeDB.ModTime()) ||
		fileExists(srcPath+"-shm") ||
		fileExists(srcPath+"-journal") {
		return fmt.Errorf("%w: %s changed while staging orphan WAL", errs.ErrSourceChanging, srcPath)
	}
	stagePath := filepath.Join(tmpDir, "stage-"+ids.Hex(16)+".db")
	defer func() {
		_ = os.Remove(stagePath)
		_ = os.Remove(stagePath + "-wal")
		_ = os.Remove(stagePath + "-shm")
	}()
	if err := os.WriteFile(stagePath, dbBytes, 0o600); err != nil {
		return err
	}
	if err := os.WriteFile(stagePath+"-wal", walBytes, 0o600); err != nil {
		return err
	}
	return vacuumInto(stagePath, snapPath, "_pragma=busy_timeout(3000)")
}

func fileExists(path string) bool {
	st, err := os.Stat(path)
	return err == nil && !st.IsDir()
}

func hasNonEmptyWAL(path string) bool {
	st, err := os.Stat(path + "-wal")
	return err == nil && !st.IsDir() && st.Size() > 0
}

func isBusyErr(err error) bool {
	s := strings.ToLower(err.Error())
	return strings.Contains(s, "database is locked") || strings.Contains(s, "sqlite_busy") || strings.Contains(s, "busy")
}

// UserVersion returns PRAGMA user_version for db.
func UserVersion(db *sql.DB) (int, error) {
	var v int
	if err := db.QueryRow("PRAGMA user_version").Scan(&v); err != nil {
		return 0, fmt.Errorf("query user_version: %w", err)
	}
	return v, nil
}

// CheckTables verifies that every required table and column exists in db.
func CheckTables(db *sql.DB, path string, required map[string][]string) error {
	tables := make([]string, 0, len(required))
	for tbl := range required {
		tables = append(tables, tbl)
	}
	sort.Strings(tables)

	for _, tbl := range tables {
		if !isIdent(tbl) {
			return fmt.Errorf("invalid table identifier %q", tbl)
		}
		var name string
		err := db.QueryRow(`SELECT name FROM sqlite_master WHERE type='table' AND name=?`, tbl).Scan(&name)
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("%w: %s missing required table %q", errs.ErrUnsupported, path, tbl)
		}
		if err != nil {
			return fmt.Errorf("inspect table %q in %s: %w", tbl, path, err)
		}

		rows, err := db.Query(fmt.Sprintf(`PRAGMA table_info("%s")`, tbl))
		if err != nil {
			return fmt.Errorf("inspect columns of %q in %s: %w", tbl, path, err)
		}
		cols := map[string]bool{}
		for rows.Next() {
			var cid, notNull, pk int
			var colName, colType string
			var dflt sql.NullString
			if err := rows.Scan(&cid, &colName, &colType, &notNull, &dflt, &pk); err != nil {
				rows.Close()
				return fmt.Errorf("scan table_info(%q) in %s: %w", tbl, path, err)
			}
			cols[colName] = true
		}
		if err := rows.Close(); err != nil {
			return fmt.Errorf("close table_info(%q) in %s: %w", tbl, path, err)
		}
		for _, wantCol := range required[tbl] {
			if !cols[wantCol] {
				return fmt.Errorf("%w: %s table %q missing required column %q", errs.ErrUnsupported, path, tbl, wantCol)
			}
		}
	}
	return nil
}

func isIdent(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_') {
			return false
		}
	}
	return true
}
