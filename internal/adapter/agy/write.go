package agy

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/KozekiUii/agent-session-bridge/internal/adapter"
	"github.com/KozekiUii/agent-session-bridge/internal/errs"
	"github.com/KozekiUii/agent-session-bridge/internal/fsx"
	"github.com/KozekiUii/agent-session-bridge/internal/ids"
	"github.com/KozekiUii/agent-session-bridge/internal/ir"
	"github.com/KozekiUii/agent-session-bridge/internal/sqlitex"
	_ "modernc.org/sqlite"
)

const (
	summaryRunStatusIdle  = "CASCADE_RUN_STATUS_IDLE"
	summaryTimeLayoutUTC  = "2006-01-02 15:04:05.0000000+00:00"
	convSchemaUserVersion = 1
)

// verifiedVersions maps endpoint -> verified version strings that may be written
// natively without --experimental (spec §5.4). agy-cli 1.5.23 was validated on
// Windows against cold discovery (agy conversations list) and full loopback
// provider replay (messages + linked tool calls + DB append). agy-desktop
// remains unverified until validated against a closed/reopened desktop client.
var verifiedVersions = map[string]map[string]bool{
	NameCLI: {"1.5.23": true},
}

// IsVerifiedVersion reports whether tool+version has passed live native write
// verification and may run --mode native without --experimental.
func IsVerifiedVersion(tool, version string) bool {
	return verifiedVersions[tool][strings.TrimSpace(version)]
}

var insertedSummaryColumns = map[string]bool{
	"conversation_id":            true,
	"title":                      true,
	"preview":                    true,
	"step_count":                 true,
	"last_modified_time":         true,
	"workspace_uris":             true,
	"status":                     true,
	"source":                     true,
	"project_id":                 true,
	"last_user_input_time":       true,
	"last_user_input_step_index": true,
	"app_data_dir":               true,
	"raw_summary":                true,
}

var requiredSummaryWriteTables = map[string][]string{
	"conversation_summaries": {
		"conversation_id",
		"title",
		"preview",
		"step_count",
		"last_modified_time",
		"workspace_uris",
		"status",
		"source",
		"project_id",
		"last_user_input_time",
		"last_user_input_step_index",
		"app_data_dir",
		"raw_summary",
	},
}

var convCreateDDL = []string{
	`PRAGMA user_version = 1;`,
	`PRAGMA journal_mode = DELETE;`,
	"CREATE TABLE `trajectory_meta` (`trajectory_id` text,`cascade_id` text,`trajectory_type` integer,`source` integer,PRIMARY KEY (`trajectory_id`));",
	"CREATE TABLE `steps` (`idx` integer,`step_type` integer NOT NULL DEFAULT 0,`status` integer NOT NULL DEFAULT 0,`has_subtrajectory` numeric NOT NULL DEFAULT false,`metadata` blob,`error_details` blob,`permissions` blob,`task_details` blob,`render_info` blob,`step_payload` blob,`step_format` integer NOT NULL DEFAULT 0,PRIMARY KEY (`idx`));",
	"CREATE TABLE `gen_metadata` (`idx` integer,`data` blob,`size` integer NOT NULL DEFAULT 0,PRIMARY KEY (`idx`));",
	"CREATE TABLE `executor_metadata` (`idx` integer,`data` blob,PRIMARY KEY (`idx`));",
	"CREATE TABLE `parent_references` (`idx` integer,`data` blob,PRIMARY KEY (`idx`));",
	"CREATE TABLE `trajectory_metadata_blob` (`id` text DEFAULT \"main\",`data` blob,PRIMARY KEY (`id`));",
	"CREATE TABLE `battle_mode_infos` (`idx` integer,`data` blob,PRIMARY KEY (`idx`));",
}

func (a *Adapter) summariesPath() string { return filepath.Join(a.home, "conversation_summaries.db") }
func (a *Adapter) summaryProtoPath() string {
	return filepath.Join(a.home, a.variant.SummaryProto)
}

// Preflight enforces the spec §5.4 safety gates before any native write:
//  1. Target home exists.
//  2. Target application process is not running (exit code 5 if running).
//  3. conversation_summaries.db matches expected write schema (and has no unknown
//     NOT NULL columns lacking a DEFAULT).
//  4. Target version is in verifiedVersions or opt.Experimental is true (exit code 4 otherwise).
func (a *Adapter) Preflight(opt adapter.WriteOptions) error {
	if !adapter.DirExists(a.home) {
		return fmt.Errorf("%w: %s home %s does not exist (use --home %s=<dir>)",
			errs.ErrNotFound, a.variant.Name, a.home, a.variant.Name)
	}

	running, rerr := a.isRunning()
	if rerr != nil {
		return fmt.Errorf("%w: cannot verify whether %s is running: %v", errs.ErrUnsupported, a.variant.Name, rerr)
	}
	if running {
		return fmt.Errorf("%w: %s is running; close it before --mode native (or omit --mode to use handoff)",
			errs.ErrTargetRunning, a.variant.Name)
	}

	sdbPath := a.summariesPath()
	db, cleanup, err := sqlitex.SnapshotReadOnly(sdbPath)
	if err != nil {
		if errors.Is(err, errs.ErrNotFound) {
			return fmt.Errorf("%w: %s missing %s; run %s once first or use --mode handoff",
				errs.ErrUnsupported, a.variant.Name, sdbPath, a.variant.Name)
		}
		return err
	}
	schemaErr := sqlitex.CheckTables(db, sdbPath, requiredSummaryWriteTables)
	if schemaErr == nil {
		schemaErr = checkSummaryWritableColumns(db, sdbPath)
	}
	cleanup()
	if schemaErr != nil {
		return schemaErr
	}

	ver := strings.TrimSpace(a.detectVersion())
	if !opt.Experimental && !verifiedVersions[a.variant.Name][ver] {
		return fmt.Errorf("%w: native write for %s (version %q) requires --experimental; pass --mode native --experimental or omit --mode to use handoff",
			errs.ErrUnsupported, a.variant.Name, ver)
	}
	return nil
}

func checkSummaryWritableColumns(db *sql.DB, path string) error {
	rows, err := db.Query(`PRAGMA table_info("conversation_summaries")`)
	if err != nil {
		return fmt.Errorf("inspect conversation_summaries columns in %s: %w", path, err)
	}
	defer rows.Close()
	for rows.Next() {
		var cid, notNull, pk int
		var colName, colType string
		var dflt sql.NullString
		if err := rows.Scan(&cid, &colName, &colType, &notNull, &dflt, &pk); err != nil {
			return fmt.Errorf("scan conversation_summaries columns in %s: %w", path, err)
		}
		if notNull == 1 && !dflt.Valid && pk == 0 && !insertedSummaryColumns[colName] {
			return fmt.Errorf("%w: %s conversation_summaries has unknown required NOT NULL column %q without DEFAULT",
				errs.ErrUnsupported, path, colName)
		}
	}
	return rows.Err()
}

// Write creates a new Antigravity conversation DB, validates it by round-trip
// reading, publishes it without clobbering, registers the summary row inside
// BEGIN IMMEDIATE, and safely updates the summary proto cache with rollback on failure.
func (a *Adapter) Write(s *ir.Session, opt adapter.WriteOptions) (adapter.WriteResult, error) {
	if err := a.Preflight(opt); err != nil {
		return adapter.WriteResult{}, err
	}
	now := opt.Now
	if now.IsZero() {
		now = time.Now()
	}
	cwd := opt.Cwd
	if cwd == "" {
		cwd = s.Cwd
	}
	if strings.TrimSpace(cwd) == "" {
		return adapter.WriteResult{}, fmt.Errorf("%w: %s target needs a working directory; pass --cwd", errs.ErrUsage, a.variant.Name)
	}
	wsURI := PathToFileURI(cwd)
	if wsURI == "" {
		return adapter.WriteResult{}, fmt.Errorf("%w: %s target needs an absolute working directory path, got %q", errs.ErrUsage, a.variant.Name, cwd)
	}

	convID := ids.UUIDv4()
	trajID := ids.UUIDv4()
	sourceStr, summaryProjID := a.inferSummaryDefaults(cwd)
	projectID := summaryProjID
	var createdProjectPath string
	var createdProjectBytes []byte
	if a.variant.Name == NameDesktop {
		var perr error
		projectID, createdProjectPath, createdProjectBytes, perr = a.resolveDesktopProject(cwd, summaryProjID)
		if perr != nil {
			return adapter.WriteResult{}, fmt.Errorf("%s: resolve project for %q: %w", a.variant.Name, cwd, perr)
		}
	}

	enc, err := EncodeSession(s, a.variant, convID, trajID, cwd, projectID, now)
	if err != nil {
		return adapter.WriteResult{}, err
	}

	dbBytes, err := a.buildAndValidateConvDB(enc, enc.DecodedEvents)
	if err != nil {
		return adapter.WriteResult{}, err
	}

	dstDB := filepath.Join(a.conversationsDir(), convID+".db")
	files := []string{dstDB, a.summariesPath()}
	if createdProjectPath != "" {
		files = append(files, createdProjectPath)
	}
	res := adapter.WriteResult{
		ID:         convID,
		Path:       dstDB,
		Files:      files,
		ResumeHint: a.resumeHint(cwd, convID, enc.Title),
	}
	if opt.DryRun {
		return res, nil
	}

	// Step 0: Register new Desktop project JSON when target workspace has none.
	if createdProjectPath != "" {
		if err := fsx.PublishNoClobber(createdProjectPath, createdProjectBytes); err != nil {
			return adapter.WriteResult{}, fmt.Errorf("%s: register project %s: %w", a.variant.Name, createdProjectPath, err)
		}
	}

	// Step 1: Publish conversation DB without clobbering.
	if err := fsx.PublishNoClobber(dstDB, dbBytes); err != nil {
		if createdProjectPath != "" {
			if rmErr := removeIfExists(createdProjectPath); rmErr != nil {
				return adapter.WriteResult{}, fmt.Errorf("%w (rollback removing %s also failed: %v)", err, createdProjectPath, rmErr)
			}
		}
		return adapter.WriteResult{}, err
	}

	// Step 2: Insert conversation_summaries row inside BEGIN IMMEDIATE.
	if err := insertSummaryRow(a.summariesPath(), a.variant, enc, sourceStr); err != nil {
		rbErr := removeIfExists(dstDB)
		if createdProjectPath != "" {
			rbErr = errors.Join(rbErr, removeIfExists(createdProjectPath))
		}
		if rbErr != nil {
			return adapter.WriteResult{}, fmt.Errorf("%s: register summary failed (%w); rollback also failed: %v",
				a.variant.Name, err, rbErr)
		}
		return adapter.WriteResult{}, fmt.Errorf("%s: register summary failed (conversation DB rolled back): %w", a.variant.Name, err)
	}

	// Step 3: Update *_summaries_proto.pb if it exists, preserving unknown fields
	// and aborting cache write if the file changed concurrently.
	protoPath := a.summaryProtoPath()
	if st, err := os.Stat(protoPath); err == nil && !st.IsDir() {
		updated, skippedNote, perr := a.updateSummaryProto(protoPath, convID, enc.RawSummary)
		if perr != nil {
			rbErr := errors.Join(deleteSummaryRow(a.summariesPath(), convID), removeIfExists(dstDB))
			if createdProjectPath != "" {
				rbErr = errors.Join(rbErr, removeIfExists(createdProjectPath))
			}
			if rbErr != nil {
				return adapter.WriteResult{}, fmt.Errorf("%s: update summary cache failed (%w); rollback also failed: %v",
					a.variant.Name, perr, rbErr)
			}
			return adapter.WriteResult{}, fmt.Errorf("%s: update summary cache failed (rolled back summary and DB): %w", a.variant.Name, perr)
		}
		if updated {
			res.Files = append(res.Files, protoPath)
		} else if skippedNote != "" {
			res.ResumeHint += " (" + skippedNote + ")"
		}
	}

	return res, nil
}

func removeIfExists(path string) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

func (a *Adapter) resumeHint(cwd, convID, _ string) string {
	if a.variant.Name == NameCLI {
		return fmt.Sprintf(`cd "%s"; agy --conversation %s`, cwd, convID)
	}
	// Keep ResumeHint free of user prompt text so content-free manifests never quote user text (spec §8).
	return fmt.Sprintf(`Open Antigravity Desktop and select conversation %s`, convID)
}

func (a *Adapter) buildAndValidateConvDB(enc *EncodedTrajectory, expectedEvents int) ([]byte, error) {
	tmpDir, err := fsx.PrivateDir("tmp")
	if err != nil {
		return nil, err
	}
	tmpDB := filepath.Join(tmpDir, "conv-"+ids.Hex(16)+".db")
	defer func() {
		_ = os.Remove(tmpDB)
		_ = os.Remove(tmpDB + "-wal")
		_ = os.Remove(tmpDB + "-shm")
	}()

	uri, err := sqliteURI(tmpDB, "mode=rwc&_pragma=busy_timeout(3000)")
	if err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", uri)
	if err != nil {
		return nil, fmt.Errorf("create temp conversation DB: %w", err)
	}
	db.SetMaxOpenConns(1)

	writeErr := func() error {
		for _, q := range convCreateDDL {
			if _, err := db.Exec(q); err != nil {
				return fmt.Errorf("exec DDL: %w", err)
			}
		}
		tx, err := db.Begin()
		if err != nil {
			return err
		}
		if _, err := tx.Exec(
			`INSERT INTO trajectory_meta (trajectory_id, cascade_id, trajectory_type, source) VALUES (?, ?, ?, ?)`,
			enc.TrajID, enc.ConvID, trajectoryTypeCscd, a.variant.Source,
		); err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("insert trajectory_meta: %w", err)
		}
		if _, err := tx.Exec(
			`INSERT INTO trajectory_metadata_blob (id, data) VALUES ('main', ?)`,
			enc.MainBlob,
		); err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("insert trajectory_metadata_blob: %w", err)
		}
		stmt, err := tx.Prepare(`INSERT INTO steps (idx, step_type, status, metadata, step_payload, step_format) VALUES (?, ?, ?, ?, ?, 0)`)
		if err != nil {
			_ = tx.Rollback()
			return err
		}
		for _, st := range enc.Steps {
			if _, err := stmt.Exec(st.Idx, st.StepType, st.Status, st.Metadata, st.Payload); err != nil {
				_ = stmt.Close()
				_ = tx.Rollback()
				return fmt.Errorf("insert step %d: %w", st.Idx, err)
			}
		}
		if err := stmt.Close(); err != nil {
			_ = tx.Rollback()
			return err
		}
		return tx.Commit()
	}()
	closeErr := db.Close()
	if writeErr != nil {
		return nil, fmt.Errorf("%s: build conversation DB: %w", a.variant.Name, writeErr)
	}
	if closeErr != nil {
		return nil, fmt.Errorf("%s: close temp conversation DB: %w", a.variant.Name, closeErr)
	}

	// Self-validate via our own Read path before touching target store.
	back, err := a.Read(tmpDB)
	if err != nil {
		return nil, fmt.Errorf("%s: generated DB failed read-back validation: %w", a.variant.Name, err)
	}
	if len(back.Events) != expectedEvents {
		return nil, fmt.Errorf("%s: generated DB read back %d events, want %d", a.variant.Name, len(back.Events), expectedEvents)
	}

	raw, err := os.ReadFile(tmpDB)
	if err != nil {
		return nil, fmt.Errorf("read temp conversation DB: %w", err)
	}
	return raw, nil
}

func (a *Adapter) inferSummaryDefaults(targetCwd string) (sourceStr, projectID string) {
	if a.variant.Name == NameCLI {
		projectID = defaultCLIProjectID
	}
	localIDs := map[string]bool{}
	for _, p := range a.files() {
		id := strings.TrimSuffix(filepath.Base(p), filepath.Ext(p))
		localIDs[id] = true
	}
	if len(localIDs) == 0 {
		return sourceStr, projectID
	}

	db, cleanup, err := sqlitex.SnapshotReadOnly(a.summariesPath())
	if err != nil {
		return sourceStr, projectID
	}
	defer cleanup()

	rows, err := db.Query(`SELECT conversation_id, COALESCE(source, ''), COALESCE(project_id, ''), COALESCE(workspace_uris, '') FROM conversation_summaries`)
	if err != nil {
		return sourceStr, projectID
	}
	defer rows.Close()

	srcCounts := map[string]int{}
	wsProjCounts := map[string]int{}

	for rows.Next() {
		var cid, src, proj, wsRaw string
		if err := rows.Scan(&cid, &src, &proj, &wsRaw); err != nil {
			continue
		}
		if !localIDs[cid] {
			continue
		}
		srcCounts[src]++
		if proj != "" && proj != defaultCLIProjectID && proj != outsideOfProjectID {
			if adapter.SameDir(ParseWorkspaceURIs(wsRaw), targetCwd) {
				wsProjCounts[proj]++
			}
		}
	}

	sourceStr = mostFrequent(srcCounts)
	if best := mostFrequent(wsProjCounts); best != "" {
		projectID = best
	}
	return sourceStr, projectID
}

func mostFrequent(counts map[string]int) string {
	if len(counts) == 0 {
		return ""
	}
	keys := make([]string, 0, len(counts))
	for k := range counts {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	bestKey := keys[0]
	bestCnt := counts[bestKey]
	for _, k := range keys[1:] {
		if counts[k] > bestCnt {
			bestKey = k
			bestCnt = counts[k]
		}
	}
	return bestKey
}

func insertSummaryRow(dbPath string, v Variant, enc *EncodedTrajectory, sourceStr string) error {
	uri, err := sqliteURI(dbPath, "mode=rw&_pragma=busy_timeout(3000)")
	if err != nil {
		return err
	}
	db, err := sql.Open("sqlite", uri)
	if err != nil {
		return err
	}
	db.SetMaxOpenConns(1)
	defer db.Close()

	ctx := context.Background()
	conn, err := db.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()

	if _, err := conn.ExecContext(ctx, `BEGIN IMMEDIATE`); err != nil {
		return err
	}
	wsJSON, err := json.Marshal([]string{enc.WorkspaceURI})
	if err != nil {
		_, _ = conn.ExecContext(ctx, `ROLLBACK`)
		return err
	}
	_, execErr := conn.ExecContext(ctx, `INSERT INTO conversation_summaries (
		conversation_id, title, preview, step_count, last_modified_time,
		workspace_uris, status, source, project_id, last_user_input_time,
		last_user_input_step_index, app_data_dir, raw_summary
	) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		enc.ConvID,
		enc.Title,
		enc.Preview,
		len(enc.Steps),
		enc.UpdatedAt.UTC().Format(summaryTimeLayoutUTC),
		string(wsJSON),
		summaryRunStatusIdle,
		sourceStr,
		enc.ProjectID,
		enc.LastUserInputAt.UTC().Format(summaryTimeLayoutUTC),
		enc.LastUserStepIndex,
		v.AppDataDir,
		enc.RawSummary,
	)
	if execErr != nil {
		_, _ = conn.ExecContext(ctx, `ROLLBACK`)
		return execErr
	}
	if _, err := conn.ExecContext(ctx, `COMMIT`); err != nil {
		_, _ = conn.ExecContext(ctx, `ROLLBACK`)
		return err
	}
	return nil
}

func deleteSummaryRow(dbPath, convID string) error {
	uri, err := sqliteURI(dbPath, "mode=rw&_pragma=busy_timeout(3000)")
	if err != nil {
		return err
	}
	db, err := sql.Open("sqlite", uri)
	if err != nil {
		return err
	}
	db.SetMaxOpenConns(1)
	defer db.Close()

	ctx := context.Background()
	conn, err := db.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()

	if _, err := conn.ExecContext(ctx, `BEGIN IMMEDIATE`); err != nil {
		return err
	}
	if _, err := conn.ExecContext(ctx, `DELETE FROM conversation_summaries WHERE conversation_id = ?`, convID); err != nil {
		_, _ = conn.ExecContext(ctx, `ROLLBACK`)
		return err
	}
	if _, err := conn.ExecContext(ctx, `COMMIT`); err != nil {
		_, _ = conn.ExecContext(ctx, `ROLLBACK`)
		return err
	}
	return nil
}

func (a *Adapter) updateSummaryProto(protoPath, convID string, rawSummary []byte) (updated bool, skippedNote string, err error) {
	before, err := fsx.ReadStable(protoPath)
	if err != nil {
		return false, "", err
	}
	beforeHash := sha256.Sum256(before)

	after, err := AppendSummaryProtoEntry(before, convID, rawSummary)
	if err != nil {
		return false, "", err
	}

	// Stage, write, fsync, and close the replacement temp file BEFORE the second
	// hash check so only os.Rename runs after verifying the target has not changed.
	dir := filepath.Dir(protoPath)
	tmp, err := os.CreateTemp(dir, ".asb-*.tmp")
	if err != nil {
		return false, "", fmt.Errorf("create temp summary cache in %s: %w", dir, err)
	}
	tmpName := tmp.Name()
	renamed := false
	defer func() {
		if !renamed {
			_ = os.Remove(tmpName)
		}
	}()
	_, werr := tmp.Write(after)
	serr := tmp.Sync()
	cerr := tmp.Close()
	if err := errors.Join(werr, serr, cerr); err != nil {
		return false, "", fmt.Errorf("write temp summary cache %s: %w", tmpName, err)
	}

	if a.beforeProtoSwapFn != nil {
		a.beforeProtoSwapFn(protoPath)
	}

	cur, err := os.ReadFile(protoPath)
	if err != nil {
		return false, "restart " + a.variant.Name + " to refresh list; summary cache changed concurrently", nil
	}
	if sha256.Sum256(cur) != beforeHash {
		return false, "restart " + a.variant.Name + " to refresh list; summary cache changed concurrently", nil
	}

	if err := os.Rename(tmpName, protoPath); err != nil {
		return false, "", fmt.Errorf("replace %s: %w", protoPath, err)
	}
	renamed = true
	return true, "", nil
}

func sqliteURI(path, query string) (string, error) {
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
