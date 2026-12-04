package webui

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"sort"
	"strings"

	"github.com/KozekiUii/agent-session-bridge/internal/adapter"
	"github.com/KozekiUii/agent-session-bridge/internal/adapter/agy"
	"github.com/KozekiUii/agent-session-bridge/internal/app"
	"github.com/KozekiUii/agent-session-bridge/internal/errs"
	"github.com/KozekiUii/agent-session-bridge/internal/fsx"
	"github.com/KozekiUii/agent-session-bridge/internal/registry"
)

type toolStatus struct {
	adapter.Installation
	DefaultMode       string `json:"default_mode"`
	NativeVerified    bool   `json:"native_verified"`
	BlocksWhenRunning bool   `json:"blocks_when_running"`
}

func (s *Server) handleDoctor(w http.ResponseWriter, _ *http.Request) {
	appDir, _ := fsx.AppDir()
	tools := make([]toolStatus, 0, len(registry.Names))
	for _, a := range s.reg.All() {
		inst := a.Detect()
		isAgy := strings.HasPrefix(inst.Tool, "agy-")
		verified := true
		if isAgy {
			verified = agy.IsVerifiedVersion(inst.Tool, inst.Version)
		}
		tools = append(tools, toolStatus{
			Installation:      inst,
			DefaultMode:       app.DefaultMode(inst.Tool),
			NativeVerified:    verified,
			BlocksWhenRunning: isAgy,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"version": s.version,
		"app_dir": appDir,
		"tools":   tools,
	})
}

func (s *Server) handleSessions(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	from := strings.TrimSpace(q.Get("from"))
	if from != "" {
		if _, err := s.reg.Get(from); err != nil {
			writeErr(w, err)
			return
		}
	}
	includeEmpty, err := parseBoolParam(q.Get("include_empty"))
	if err != nil {
		writeErr(w, err)
		return
	}
	cwdFilter := strings.TrimSpace(q.Get("cwd"))
	keyword := strings.ToLower(strings.TrimSpace(q.Get("q")))

	all := make([]adapter.SessionInfo, 0)
	warnings := make([]string, 0)
	for _, a := range s.reg.All() {
		if from != "" && a.Name() != from {
			continue
		}
		list, lerr := a.List(adapter.ListFilter{IncludeEmpty: includeEmpty})
		if lerr != nil {
			warnings = append(warnings, fmt.Sprintf("%s: %v", a.Name(), lerr))
			continue
		}
		all = append(all, list...)
	}
	all = adapter.ApplyFilter(all, adapter.ListFilter{IncludeEmpty: true})

	// Collect unique CWDs BEFORE applying cwd/keyword filters so the dropdown stays populated.
	cwds := collectUniqueCwds(all)

	filtered := make([]adapter.SessionInfo, 0, len(all))
	for _, item := range all {
		if cwdFilter != "" && !adapter.SameDir(item.Cwd, cwdFilter) {
			continue
		}
		if keyword != "" && !matchesKeyword(item, keyword) {
			continue
		}
		filtered = append(filtered, item)
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"sessions": filtered,
		"cwds":     cwds,
		"warnings": warnings,
	})
}

type sessionRefReq struct {
	Tool string `json:"tool"`
	ID   string `json:"id"`
}

func (s *Server) handleInspect(w http.ResponseWriter, r *http.Request) {
	var req sessionRefReq
	if !decodeStrictJSON(w, r, &req) {
		return
	}
	a, info, err := resolveExact(s.reg, req.Tool, req.ID)
	if err != nil {
		writeErr(w, err)
		return
	}
	st, err := app.Inspect(a, info)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, st)
}

type exportReq struct {
	Tool   string `json:"tool"`
	ID     string `json:"id"`
	Budget int    `json:"budget"`
}

func (s *Server) handleExport(w http.ResponseWriter, r *http.Request) {
	var req exportReq
	if !decodeStrictJSON(w, r, &req) {
		return
	}
	if req.Budget < 0 {
		writeAPIError(w, http.StatusBadRequest, "usage", "budget must be >= 0")
		return
	}
	a, info, err := resolveExact(s.reg, req.Tool, req.ID)
	if err != nil {
		writeErr(w, err)
		return
	}
	data, err := app.Export(a, info, "md", req.Budget)
	if err != nil {
		writeErr(w, err)
		return
	}
	fname := req.Tool + "-" + sanitizeFilenameID(info.ID) + ".md"
	cd := mime.FormatMediaType("attachment", map[string]string{"filename": fname})
	if cd != "" {
		w.Header().Set("Content-Disposition", cd)
	}
	w.Header().Set("Content-Type", "text/markdown; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}

type migrateReq struct {
	Items        []sessionRefReq `json:"items"`
	To           string          `json:"to"`
	Mode         string          `json:"mode"`
	Experimental bool            `json:"experimental"`
	Cwd          string          `json:"cwd"`
	Budget       int             `json:"budget"`
	DryRun       bool            `json:"dry_run"`
}

type migrateSourceDTO struct {
	Tool  string `json:"tool"`
	ID    string `json:"id"`
	Title string `json:"title,omitempty"`
}

type migrateItemResult struct {
	Source    migrateSourceDTO `json:"source"`
	OK        bool             `json:"ok"`
	Result    *app.Result      `json:"result,omitempty"`
	Error     string           `json:"error,omitempty"`
	ErrorCode string           `json:"error_code,omitempty"`
}

func (s *Server) handleMigrate(w http.ResponseWriter, r *http.Request) {
	var req migrateReq
	if !decodeStrictJSON(w, r, &req) {
		return
	}
	if len(req.Items) == 0 {
		writeAPIError(w, http.StatusBadRequest, "usage", "items must not be empty")
		return
	}
	if len(req.Items) > maxBatchItems {
		writeAPIError(w, http.StatusBadRequest, "usage", fmt.Sprintf("too many items (%d > %d)", len(req.Items), maxBatchItems))
		return
	}
	if _, err := s.reg.Get(req.To); err != nil {
		writeErr(w, err)
		return
	}
	if req.Mode != "" && req.Mode != app.ModeNative && req.Mode != app.ModeHandoff {
		writeAPIError(w, http.StatusBadRequest, "usage", fmt.Sprintf("invalid mode %q (want native, handoff, or empty)", req.Mode))
		return
	}
	if req.Budget < 0 {
		writeAPIError(w, http.StatusBadRequest, "usage", "budget must be >= 0")
		return
	}
	seen := make(map[string]bool, len(req.Items))
	for i, it := range req.Items {
		if _, err := s.reg.Get(it.Tool); err != nil {
			writeErr(w, fmt.Errorf("%w: item %d: %v", errs.ErrUsage, i, err))
			return
		}
		if err := validateSessionID(it.ID); err != nil {
			writeErr(w, fmt.Errorf("%w: item %d: %v", errs.ErrUsage, i, err))
			return
		}
		key := it.Tool + "\x00" + it.ID
		if seen[key] {
			writeAPIError(w, http.StatusBadRequest, "usage", fmt.Sprintf("duplicate item %s:%s", it.Tool, it.ID))
			return
		}
		seen[key] = true
	}

	if !s.migrateMu.TryLock() {
		writeAPIError(w, http.StatusConflict, "busy", "another migration is already in progress")
		return
	}
	defer s.migrateMu.Unlock()

	results := make([]migrateItemResult, 0, len(req.Items))
	for _, it := range req.Items {
		if s.shutdownCtx.Err() != nil {
			break
		}
		a, info, err := resolveExact(s.reg, it.Tool, it.ID)
		if err != nil {
			_, code := mapError(err)
			results = append(results, migrateItemResult{
				Source:    migrateSourceDTO{Tool: it.Tool, ID: it.ID},
				OK:        false,
				Error:     err.Error(),
				ErrorCode: code,
			})
			continue
		}
		res, merr := app.Migrate(s.reg, a, info, app.Options{
			To:           req.To,
			Mode:         req.Mode,
			Cwd:          req.Cwd,
			DryRun:       req.DryRun,
			Experimental: req.Experimental,
			Budget:       req.Budget,
		})
		if merr != nil {
			_, code := mapError(merr)
			results = append(results, migrateItemResult{
				Source:    migrateSourceDTO{Tool: info.Tool, ID: info.ID, Title: info.Title},
				OK:        false,
				Error:     merr.Error(),
				ErrorCode: code,
			})
			continue
		}
		resCopy := res
		results = append(results, migrateItemResult{
			Source: migrateSourceDTO{Tool: info.Tool, ID: info.ID, Title: info.Title},
			OK:     true,
			Result: &resCopy,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"results": results})
}

func (s *Server) handleShutdown(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	if f, ok := w.(http.Flusher); ok {
		f.Flush()
	}
	s.TriggerShutdown()
}

// resolveExact locates a session strictly by adapter name and exact session ID,
// never treating HTTP inputs as filesystem paths or ambiguous prefixes.
func resolveExact(reg *registry.Registry, tool, id string) (adapter.Adapter, adapter.SessionInfo, error) {
	a, err := reg.Get(tool)
	if err != nil {
		return nil, adapter.SessionInfo{}, err
	}
	if err := validateSessionID(id); err != nil {
		return nil, adapter.SessionInfo{}, err
	}
	list, err := a.List(adapter.ListFilter{IncludeEmpty: true})
	if err != nil {
		return nil, adapter.SessionInfo{}, fmt.Errorf("list %s sessions: %w", tool, err)
	}
	for _, s := range list {
		if s.ID == id {
			return a, s, nil
		}
	}
	return nil, adapter.SessionInfo{}, fmt.Errorf("%w: session %s:%s", errs.ErrNotFound, tool, id)
}

func validateSessionID(id string) error {
	if strings.TrimSpace(id) == "" {
		return fmt.Errorf("%w: empty session id", errs.ErrUsage)
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		if c == '/' || c == '\\' || c < 0x20 || c == 0x7f {
			return fmt.Errorf("%w: invalid character in session id", errs.ErrUsage)
		}
	}
	return nil
}

func decodeStrictJSON(w http.ResponseWriter, r *http.Request, dst any) bool {
	ct := r.Header.Get("Content-Type")
	mediaType, _, err := mime.ParseMediaType(ct)
	if err != nil || mediaType != "application/json" {
		writeAPIError(w, http.StatusUnsupportedMediaType, "unsupported_media_type", "Content-Type must be application/json")
		return false
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxJSONBodyBytes)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeAPIError(w, http.StatusRequestEntityTooLarge, "payload_too_large", "request body exceeds 1 MiB limit")
			return false
		}
		writeAPIError(w, http.StatusBadRequest, "usage", fmt.Sprintf("invalid JSON body: %v", err))
		return false
	}
	var extra any
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeAPIError(w, http.StatusRequestEntityTooLarge, "payload_too_large", "request body exceeds 1 MiB limit")
			return false
		}
		writeAPIError(w, http.StatusBadRequest, "usage", "unexpected trailing data after JSON object")
		return false
	}
	return true
}

func parseBoolParam(raw string) (bool, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "0", "false":
		return false, nil
	case "1", "true":
		return true, nil
	default:
		return false, fmt.Errorf("%w: invalid boolean parameter %q", errs.ErrUsage, raw)
	}
}

func collectUniqueCwds(sessions []adapter.SessionInfo) []string {
	cwds := make([]string, 0)
	for _, s := range sessions {
		if strings.TrimSpace(s.Cwd) == "" {
			continue
		}
		dup := false
		for _, existing := range cwds {
			if adapter.SameDir(existing, s.Cwd) {
				dup = true
				break
			}
		}
		if !dup {
			cwds = append(cwds, s.Cwd)
		}
	}
	sort.Slice(cwds, func(i, j int) bool {
		return strings.ToLower(cwds[i]) < strings.ToLower(cwds[j])
	})
	return cwds
}

func matchesKeyword(s adapter.SessionInfo, kw string) bool {
	return strings.Contains(strings.ToLower(s.Title), kw) ||
		strings.Contains(strings.ToLower(s.Cwd), kw) ||
		strings.Contains(strings.ToLower(s.ID), kw) ||
		strings.Contains(strings.ToLower(s.Tool), kw)
}

func sanitizeFilenameID(id string) string {
	var b strings.Builder
	for i := 0; i < len(id) && b.Len() < 16; i++ {
		c := id[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' || c == '_' || c == '.' {
			b.WriteByte(c)
		}
	}
	out := strings.Trim(b.String(), ".")
	if out == "" {
		return "session"
	}
	return out
}

func mapError(err error) (status int, code string) {
	switch {
	case errors.Is(err, errs.ErrUsage):
		return http.StatusBadRequest, "usage"
	case errors.Is(err, errs.ErrNotFound):
		return http.StatusNotFound, "not_found"
	case errors.Is(err, errs.ErrSourceChanging):
		return http.StatusConflict, "source_changing"
	case errors.Is(err, errs.ErrTargetRunning):
		return http.StatusConflict, "target_running"
	case errors.Is(err, errs.ErrExists):
		return http.StatusConflict, "exists"
	case errors.Is(err, errs.ErrUnsupported):
		return http.StatusUnprocessableEntity, "unsupported"
	default:
		return http.StatusInternalServerError, "internal"
	}
}

func writeErr(w http.ResponseWriter, err error) {
	status, code := mapError(err)
	writeAPIError(w, status, code, err.Error())
}

func writeAPIError(w http.ResponseWriter, status int, code, msg string) {
	writeJSON(w, status, map[string]string{"error": msg, "code": code})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
}
