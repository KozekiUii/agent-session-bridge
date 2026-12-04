package agy

import (
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/KozekiUii/agent-session-bridge/internal/adapter"
	"github.com/KozekiUii/agent-session-bridge/internal/errs"
	"github.com/KozekiUii/agent-session-bridge/internal/ir"
	"github.com/KozekiUii/agent-session-bridge/internal/pbwire"
	"github.com/KozekiUii/agent-session-bridge/internal/sqlitex"
)

var requiredConvTables = map[string][]string{
	"trajectory_meta":          {"trajectory_id", "cascade_id", "trajectory_type", "source"},
	"steps":                    {"idx", "step_type", "status", "metadata", "step_payload", "step_format"},
	"trajectory_metadata_blob": {"id", "data"},
}

var requiredSummaryTables = map[string][]string{
	"conversation_summaries": {
		"conversation_id",
		"title",
		"step_count",
		"last_modified_time",
		"workspace_uris",
		"last_user_input_step_index",
	},
}

type summaryInfo struct {
	Title       string
	Cwd         string
	StepCount   int
	LastUserIdx int
	UpdatedAt   time.Time
}

func (a *Adapter) Read(path string) (*ir.Session, error) {
	db, cleanup, err := sqlitex.SnapshotReadOnly(path)
	if err != nil {
		return nil, err
	}
	defer cleanup()

	if err := sqlitex.CheckTables(db, path, requiredConvTables); err != nil {
		return nil, err
	}
	uv, err := sqlitex.UserVersion(db)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	if uv != 0 && uv != 1 {
		return nil, fmt.Errorf("%w: %s has unsupported sqlite user_version %d (want 0 or 1)", errs.ErrUnsupported, path, uv)
	}

	fileID := strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
	id := fileID
	var meta TrajMeta

	var trajID, cascadeID sql.NullString
	var trajType, source sql.NullInt64
	err = db.QueryRow(`SELECT trajectory_id, cascade_id, trajectory_type, source FROM trajectory_meta LIMIT 1`).
		Scan(&trajID, &cascadeID, &trajType, &source)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("read trajectory_meta in %s: %w", path, err)
	}
	if err == nil {
		if !trajType.Valid || trajType.Int64 != 4 {
			return nil, fmt.Errorf("%w: %s has unsupported trajectory_type %d (want 4)", errs.ErrUnsupported, path, trajType.Int64)
		}
		if !source.Valid || (source.Int64 != 1 && source.Int64 != 17) {
			return nil, fmt.Errorf("%w: %s has unsupported trajectory source %d (want 1 or 17)", errs.ErrUnsupported, path, source.Int64)
		}
		meta.TrajectoryType = int(trajType.Int64)
		meta.Source = int(source.Int64)
		if cascadeID.Valid && strings.TrimSpace(cascadeID.String) != "" {
			id = strings.TrimSpace(cascadeID.String)
		}
	}

	var mainBlob []byte
	if err := db.QueryRow(`SELECT data FROM trajectory_metadata_blob WHERE id = 'main' LIMIT 1`).Scan(&mainBlob); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("read trajectory_metadata_blob in %s: %w", path, err)
	}
	meta.MainBlob = mainBlob

	rows, err := db.Query(`SELECT idx, step_type, status, step_format, step_payload, metadata FROM steps ORDER BY idx ASC`)
	if err != nil {
		return nil, fmt.Errorf("query steps in %s: %w", path, err)
	}
	defer rows.Close()

	var stepRows []StepRow
	for rows.Next() {
		var r StepRow
		if err := rows.Scan(&r.Idx, &r.StepType, &r.Status, &r.StepFormat, &r.Payload, &r.Metadata); err != nil {
			return nil, fmt.Errorf("scan step in %s: %w", path, err)
		}
		stepRows = append(stepRows, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate steps in %s: %w", path, err)
	}

	s, err := DecodeSteps(a.variant.Name, id, meta, stepRows)
	if err != nil {
		return nil, err
	}

	// Derive conversation_summaries.db strictly from the DB's own store root when
	// inside a conversations/ directory; standalone DB files skip summaries lookup.
	var sumHome string
	if strings.EqualFold(filepath.Base(filepath.Dir(path)), "conversations") {
		sumHome = filepath.Dir(filepath.Dir(path))
	}
	if summaries := loadSummaries(sumHome); len(summaries) > 0 {
		sum, ok := summaries[id]
		if !ok && fileID != id {
			sum, ok = summaries[fileID]
		}
		if ok {
			if s.Title == "" && sum.Title != "" {
				s.Title = sum.Title
			}
			if s.Cwd == "" && sum.Cwd != "" {
				s.Cwd = sum.Cwd
			}
		}
	}
	return s, nil
}

func loadSummaries(home string) map[string]summaryInfo {
	out := map[string]summaryInfo{}
	if home == "" {
		return out
	}
	p := filepath.Join(home, "conversation_summaries.db")
	db, cleanup, err := sqlitex.SnapshotReadOnly(p)
	if err != nil {
		return out
	}
	defer cleanup()

	if err := sqlitex.CheckTables(db, p, requiredSummaryTables); err != nil {
		return out
	}
	rows, err := db.Query(`SELECT conversation_id, title, step_count, CAST(last_modified_time AS TEXT), workspace_uris, last_user_input_step_index FROM conversation_summaries`)
	if err != nil {
		return out
	}
	defer rows.Close()

	for rows.Next() {
		var cid, title, modRaw, wsURIs string
		var stepCount, lastUserIdx int
		if err := rows.Scan(&cid, &title, &stepCount, &modRaw, &wsURIs, &lastUserIdx); err != nil {
			continue
		}
		if cid == "" {
			continue
		}
		out[cid] = summaryInfo{
			Title:       strings.TrimSpace(title),
			Cwd:         ParseWorkspaceURIs(wsURIs),
			StepCount:   stepCount,
			LastUserIdx: lastUserIdx,
			UpdatedAt:   parseSQLiteTime(modRaw),
		}
	}
	return out
}

func inspectListDB(path string, info *adapter.SessionInfo) {
	db, cleanup, err := sqlitex.SnapshotReadOnly(path)
	if err != nil {
		return
	}
	defer cleanup()

	if err := sqlitex.CheckTables(db, path, requiredConvTables); err != nil {
		return
	}

	var payload []byte
	if err := db.QueryRow(`SELECT step_payload FROM steps WHERE step_type = ? ORDER BY idx ASC LIMIT 1`, stepTypeUserInput).Scan(&payload); err == nil {
		info.Empty = false
		if info.Title == "" && len(payload) > 0 {
			if fields, err := pbwire.Decode(payload); err == nil {
				tmp := ir.NewSession(info.Tool, info.ID)
				if decodeUserInput(tmp, fields, time.Time{}) == nil && len(tmp.Events) > 0 {
					info.Title = ir.FirstLine(tmp.Events[0].Text, 60)
				}
			}
		}
	}
	if info.Cwd == "" {
		var blob []byte
		if err := db.QueryRow(`SELECT data FROM trajectory_metadata_blob WHERE id = 'main' LIMIT 1`).Scan(&blob); err == nil && len(blob) > 0 {
			if cwd, _, err := DecodeTrajectoryBlob(blob); err == nil && cwd != "" {
				info.Cwd = cwd
			}
		}
	}
}

func parseSQLiteTime(s string) time.Time {
	s = strings.TrimSpace(s)
	if s == "" {
		return time.Time{}
	}
	layouts := []string{
		time.RFC3339Nano,
		time.RFC3339,
		"2006-01-02 15:04:05.999999999-07:00",
		"2006-01-02 15:04:05.999999999Z07:00",
		"2006-01-02 15:04:05-07:00",
		"2006-01-02 15:04:05.999999999",
		"2006-01-02 15:04:05",
	}
	for _, layout := range layouts {
		if t, err := time.Parse(layout, s); err == nil {
			return t
		}
	}
	return time.Time{}
}
