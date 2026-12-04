// Package webui serves an embedded, loopback-only local web workbench for
// browsing, selecting, inspecting, exporting, and migrating agent sessions.
package webui

import (
	"bytes"
	"context"
	"crypto/subtle"
	"embed"
	"errors"
	"fmt"
	"html/template"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/KozekiUii/agent-session-bridge/internal/errs"
	"github.com/KozekiUii/agent-session-bridge/internal/ids"
	"github.com/KozekiUii/agent-session-bridge/internal/registry"
)

//go:embed static/index.html static/app.css static/app.js
var staticFS embed.FS

const (
	maxJSONBodyBytes = 1 << 20 // 1 MiB
	maxBatchItems    = 100
	shutdownTimeout  = 30 * time.Second
)

const cspHeader = "default-src 'self'; script-src 'self'; style-src 'self'; img-src 'self' data:; object-src 'none'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'"

type Server struct {
	reg            *registry.Registry
	version        string
	token          string
	indexHTML      []byte
	appCSS         []byte
	appJS          []byte
	listenHost     string
	listenPort     string
	actualAddr     string
	migrateMu      sync.Mutex
	shutdownCh     chan struct{}
	shutdownOnce   sync.Once
	shutdownCtx    context.Context
	shutdownCancel context.CancelFunc
}

func New(reg *registry.Registry, version string) *Server {
	ctx, cancel := context.WithCancel(context.Background())
	tmpl := template.Must(template.ParseFS(staticFS, "static/index.html"))
	var rendered bytes.Buffer
	if err := tmpl.Execute(&rendered, struct{ Version string }{Version: version}); err != nil {
		panic("webui: render index.html: " + err.Error())
	}
	cssBytes, err := staticFS.ReadFile("static/app.css")
	if err != nil {
		panic("webui: read app.css: " + err.Error())
	}
	jsBytes, err := staticFS.ReadFile("static/app.js")
	if err != nil {
		panic("webui: read app.js: " + err.Error())
	}
	return &Server{
		reg:            reg,
		version:        version,
		token:          ids.Hex(32), // 256-bit ephemeral per-process token
		indexHTML:      rendered.Bytes(),
		appCSS:         cssBytes,
		appJS:          jsBytes,
		shutdownCh:     make(chan struct{}),
		shutdownCtx:    ctx,
		shutdownCancel: cancel,
	}
}

func (s *Server) Token() string { return s.token }

// NormalizeLoopbackAddr restricts --addr strictly to 127.0.0.1, localhost
// (normalized to 127.0.0.1), or ::1, with an explicit port in 0..65535.
func NormalizeLoopbackAddr(raw string) (listenAddr, host string, port int, err error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		raw = "127.0.0.1:0"
	}
	hostStr, portStr, splitErr := net.SplitHostPort(raw)
	if splitErr != nil {
		return "", "", 0, fmt.Errorf("%w: invalid --addr %q (want host:port, e.g. 127.0.0.1:0)", errs.ErrUsage, raw)
	}
	if !isAllDigits(portStr) {
		return "", "", 0, fmt.Errorf("%w: invalid port %q in --addr %q", errs.ErrUsage, portStr, raw)
	}
	p, err := strconv.Atoi(portStr)
	if err != nil || p < 0 || p > 65535 {
		return "", "", 0, fmt.Errorf("%w: port out of range in --addr %q", errs.ErrUsage, raw)
	}

	if strings.EqualFold(hostStr, "localhost") {
		host = "127.0.0.1"
	} else {
		addr, parseErr := netip.ParseAddr(hostStr)
		if parseErr != nil || addr.Zone() != "" || addr.Is4In6() {
			return "", "", 0, fmt.Errorf("%w: --addr %q must use 127.0.0.1, localhost, or [::1]", errs.ErrUsage, raw)
		}
		v4Loop := netip.MustParseAddr("127.0.0.1")
		v6Loop := netip.MustParseAddr("::1")
		if addr != v4Loop && addr != v6Loop {
			return "", "", 0, fmt.Errorf("%w: --addr %q is not an allowed loopback address (use 127.0.0.1, localhost, or [::1])", errs.ErrUsage, raw)
		}
		host = addr.String()
	}
	return net.JoinHostPort(host, strconv.Itoa(p)), host, p, nil
}

// Listen binds to a validated loopback address and returns the listener and the
// full tokenized launch URL.
func (s *Server) Listen(addr string) (net.Listener, string, error) {
	norm, _, _, err := NormalizeLoopbackAddr(addr)
	if err != nil {
		return nil, "", err
	}
	ln, err := net.Listen("tcp", norm)
	if err != nil {
		return nil, "", fmt.Errorf("listen on %s: %w", norm, err)
	}
	s.bindAddr(ln.Addr().String())
	launchURL := fmt.Sprintf("http://%s/?token=%s", s.actualAddr, s.token)
	return ln, launchURL, nil
}

func (s *Server) bindAddr(actual string) {
	s.actualAddr = actual
	h, p, ok := canonicalHostPort(actual, "80")
	if ok {
		s.listenHost, s.listenPort = h, p
	}
}

// Serve runs the HTTP server on ln until ctx is cancelled or POST /api/shutdown
// is invoked, shutting down gracefully within shutdownTimeout.
func (s *Server) Serve(ctx context.Context, ln net.Listener) error {
	if s.actualAddr == "" {
		s.bindAddr(ln.Addr().String())
	}
	httpSrv := &http.Server{
		Handler:           s.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}

	errCh := make(chan error, 1)
	go func() {
		errCh <- httpSrv.Serve(ln)
	}()

	select {
	case err := <-errCh:
		s.shutdownCancel()
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	case <-ctx.Done():
	case <-s.shutdownCh:
	}

	s.shutdownCancel()
	shutCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()
	shutErr := httpSrv.Shutdown(shutCtx)
	serveErr := <-errCh
	if serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
		return serveErr
	}
	return shutErr
}

// TriggerShutdown signals Serve to stop gracefully (idempotent).
func (s *Server) TriggerShutdown() {
	s.shutdownOnce.Do(func() {
		s.shutdownCancel()
		close(s.shutdownCh)
	})
}

func (s *Server) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Baseline security headers on every response (including errors).
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Cross-Origin-Resource-Policy", "same-origin")

		// 1. Host header check (prevents DNS rebinding).
		reqHost, reqPort, ok := canonicalHostPort(r.Host, "80")
		if !ok || reqHost != s.listenHost || reqPort != s.listenPort {
			writeAPIError(w, http.StatusForbidden, "forbidden", "invalid Host header")
			return
		}

		path := r.URL.Path
		isAPI := strings.HasPrefix(path, "/api/")
		isAsset := strings.HasPrefix(path, "/assets/")

		// 2. Origin header check on /api/* and /assets/*.
		if (isAPI || isAsset) && r.Header.Get("Origin") != "" {
			if !s.validOrigin(r.Header.Get("Origin")) {
				writeAPIError(w, http.StatusForbidden, "forbidden", "cross-origin request blocked")
				return
			}
		}

		// 3. Fetch Metadata Sec-Fetch-Site check.
		if sfs := strings.TrimSpace(r.Header.Get("Sec-Fetch-Site")); sfs != "" {
			if isAPI || isAsset {
				if sfs != "same-origin" {
					writeAPIError(w, http.StatusForbidden, "forbidden", "cross-site request blocked")
					return
				}
			} else if path == "/" {
				if sfs != "none" && sfs != "same-origin" {
					writeAPIError(w, http.StatusForbidden, "forbidden", "cross-site navigation blocked")
					return
				}
			}
		}

		// 4. Token check on all /api/* routes.
		if isAPI {
			got := r.Header.Get("X-ASB-Token")
			if len(got) != len(s.token) || subtle.ConstantTimeCompare([]byte(got), []byte(s.token)) != 1 {
				writeAPIError(w, http.StatusForbidden, "forbidden", "missing or invalid X-ASB-Token")
				return
			}
		}

		// 5. Explicit route dispatch (avoids Go ServeMux root subtree catch-all).
		switch path {
		case "/":
			if r.Method != http.MethodGet {
				methodNotAllowed(w, http.MethodGet)
				return
			}
			w.Header().Set("Content-Security-Policy", cspHeader)
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(s.indexHTML)
		case "/assets/app.css":
			if r.Method != http.MethodGet {
				methodNotAllowed(w, http.MethodGet)
				return
			}
			w.Header().Set("Content-Type", "text/css; charset=utf-8")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(s.appCSS)
		case "/assets/app.js":
			if r.Method != http.MethodGet {
				methodNotAllowed(w, http.MethodGet)
				return
			}
			w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(s.appJS)
		case "/api/doctor":
			if r.Method != http.MethodGet {
				methodNotAllowed(w, http.MethodGet)
				return
			}
			s.handleDoctor(w, r)
		case "/api/sessions":
			if r.Method != http.MethodGet {
				methodNotAllowed(w, http.MethodGet)
				return
			}
			s.handleSessions(w, r)
		case "/api/inspect":
			if r.Method != http.MethodPost {
				methodNotAllowed(w, http.MethodPost)
				return
			}
			s.handleInspect(w, r)
		case "/api/export":
			if r.Method != http.MethodPost {
				methodNotAllowed(w, http.MethodPost)
				return
			}
			s.handleExport(w, r)
		case "/api/migrate":
			if r.Method != http.MethodPost {
				methodNotAllowed(w, http.MethodPost)
				return
			}
			s.handleMigrate(w, r)
		case "/api/shutdown":
			if r.Method != http.MethodPost {
				methodNotAllowed(w, http.MethodPost)
				return
			}
			s.handleShutdown(w, r)
		default:
			writeAPIError(w, http.StatusNotFound, "not_found", "endpoint not found")
		}
	})
}

func (s *Server) validOrigin(origin string) bool {
	u, err := url.Parse(origin)
	if err != nil || u.Scheme != "http" || u.User != nil || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" {
		return false
	}
	h, p, ok := canonicalHostPort(u.Host, "80")
	return ok && h == s.listenHost && p == s.listenPort
}

func canonicalHostPort(rawHost, defaultPort string) (host, port string, ok bool) {
	rawHost = strings.TrimSpace(rawHost)
	if rawHost == "" {
		return "", "", false
	}
	h, p, err := net.SplitHostPort(rawHost)
	if err != nil {
		if defaultPort == "" {
			return "", "", false
		}
		h = rawHost
		if strings.HasPrefix(h, "[") && strings.HasSuffix(h, "]") {
			h = h[1 : len(h)-1]
		}
		p = defaultPort
	}
	if !isAllDigits(p) {
		return "", "", false
	}
	n, err := strconv.Atoi(p)
	if err != nil || n < 1 || n > 65535 {
		return "", "", false
	}
	addr, err := netip.ParseAddr(h)
	if err != nil || addr.Zone() != "" || addr.Is4In6() {
		return "", "", false
	}
	v4Loop := netip.MustParseAddr("127.0.0.1")
	v6Loop := netip.MustParseAddr("::1")
	if addr != v4Loop && addr != v6Loop {
		return "", "", false
	}
	return addr.String(), strconv.Itoa(n), true
}

func validateLaunchURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("%w: invalid launch URL", errs.ErrUsage)
	}
	if u.Scheme != "http" || u.User != nil || u.Opaque != "" || u.Path != "/" || u.Fragment != "" {
		return fmt.Errorf("%w: unexpected launch URL structure", errs.ErrUsage)
	}
	h, p, ok := canonicalHostPort(u.Host, "")
	if !ok || (h != "127.0.0.1" && h != "::1") {
		return fmt.Errorf("%w: launch URL must target explicit loopback host:port", errs.ErrUsage)
	}
	tok, ok := strings.CutPrefix(u.RawQuery, "token=")
	if !ok || !isLowerHex64(tok) {
		return fmt.Errorf("%w: invalid token in launch URL", errs.ErrUsage)
	}
	canonical := fmt.Sprintf("http://%s/?token=%s", net.JoinHostPort(h, p), tok)
	if raw != canonical {
		return fmt.Errorf("%w: non-canonical launch URL", errs.ErrUsage)
	}
	return nil
}

func isAllDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func isLowerHex64(s string) bool {
	if len(s) != 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

func methodNotAllowed(w http.ResponseWriter, allow string) {
	w.Header().Set("Allow", allow)
	writeAPIError(w, http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed")
}
