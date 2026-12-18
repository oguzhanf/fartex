package api

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"path"
	"strings"
	"sync/atomic"
	"time"

	"github.com/oguzhanf/fartex/internal/auth"
	"github.com/oguzhanf/fartex/internal/collector"
	"github.com/oguzhanf/fartex/internal/evidence"
	"github.com/oguzhanf/fartex/internal/ledger"
	"github.com/oguzhanf/fartex/internal/version"
)

const databaseCheckTimeout = 2 * time.Second

type Database interface {
	Ping(context.Context) error
	SchemaVersion(context.Context) (int, error)
}

type Server struct {
	database         Database
	portalDir        string
	startedAt        time.Time
	requiredSchema   atomic.Int64
	allowedHosts     map[string]bool
	backend          Backend
	routes           router
	reachApprovalKey []byte
}

// Backend holds what the case, evidence and sign-in routes need. A server
// without a backend still serves the M0 routes; every other API route answers
// 401.
type Backend struct {
	// Only the isolated decision authority implements these capabilities.
	// Neither is installed by default. The API pool retains no table grants.
	ContainmentAuthority ContainmentAuthority
	ContainmentSigner    ledger.ContainmentSigner
	// Optional isolated fixture lane. Neither capability is provisioned by default.
	BriefLane *ledger.DB
	BriefKey  []byte
	Auth      *auth.Service
	Ledger    *ledger.DB
	Evidence  *evidence.Store
	// ImportStaging and BrokeredEvidence are independent optional capabilities.
	ImportStaging    *ImportStaging
	BrokeredEvidence *evidence.Store
	// EventReader is the optional private event-lake query client.
	EventReader EventReader
	// MaxUploadBytes is the size limit of one evidence file. Zero means 4 GiB.
	MaxUploadBytes int64
	// Profiles are the collection profiles that ship with this version. The first is the default.
	Profiles []collector.Profile
	// ModelStatusDir is the directory where the launcher writes status.json.
	ModelStatusDir string
}

// SetBackend installs the backend. Call it before the server starts.
func (s *Server) SetBackend(backend Backend) {
	if backend.MaxUploadBytes <= 0 {
		backend.MaxUploadBytes = defaultMaxUploadBytes
	}
	s.backend = backend
	s.reachApprovalKey = loadReachApprovalKey()
}

// DefaultAllowedHosts are the host names the server answers to unless
// FARTEX_ALLOWED_HOSTS says otherwise.
var DefaultAllowedHosts = []string{"127.0.0.1", "localhost", "::1"}

func NewServer(database Database, portalDir string, startedAt time.Time) *Server {
	s := &Server{database: database, portalDir: portalDir, startedAt: startedAt}
	s.SetAllowedHosts(DefaultAllowedHosts)
	s.backend.MaxUploadBytes = defaultMaxUploadBytes
	s.registerRoutes()
	return s
}

// ParseAllowedHosts reads a comma-separated list of host names. An empty list
// gives the defaults.
func ParseAllowedHosts(value string) []string {
	var hosts []string
	for _, entry := range strings.Split(value, ",") {
		if entry = strings.TrimSpace(entry); entry != "" {
			hosts = append(hosts, entry)
		}
	}
	if len(hosts) == 0 {
		return append([]string(nil), DefaultAllowedHosts...)
	}
	return hosts
}

// SetAllowedHosts replaces the host names that may reach the server. Ports are
// ignored. Call it before the server starts.
func (s *Server) SetAllowedHosts(hosts []string) {
	allowed := make(map[string]bool, len(hosts))
	for _, host := range hosts {
		allowed[normalizeHost(host)] = true
	}
	s.allowedHosts = allowed
}

// normalizeHost removes a port and the brackets of an IPv6 literal and folds
// case. A name with no port is returned as it is.
func normalizeHost(hostport string) string {
	host := strings.TrimSpace(hostport)
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	host = strings.TrimSuffix(strings.TrimPrefix(host, "["), "]")
	return strings.ToLower(host)
}

// MarkMigrationsApplied allows readiness checks to use the migrated schema.
func (s *Server) MarkMigrationsApplied(schemaVersion int) {
	s.requiredSchema.Store(int64(schemaVersion))
}

// contentSecurityPolicy lets the portal run its own scripts, styles and
// requests and nothing else: no inline script or style, no other origin, no
// plug-in, no frame around it, no change of the base address.
const contentSecurityPolicy = "default-src 'self'; script-src 'self'; style-src 'self'; img-src 'self' data:; " +
	"connect-src 'self'; object-src 'none'; base-uri 'none'; form-action 'self'; frame-ancestors 'none'"

// setSecurityHeaders puts the same headers on every response, whatever its
// status. The server never sets an Access-Control-* header, so no other site
// can read an answer.
func setSecurityHeaders(h http.Header) {
	h.Set("Content-Security-Policy", contentSecurityPolicy)
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Cross-Origin-Resource-Policy", "same-origin")
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	setSecurityHeaders(w.Header())
	// Order: Host check, session, request-header check, handler.
	// Refuse unknown Host headers on every path to block DNS rebinding.
	if host := normalizeHost(r.Host); host == "" || !s.allowedHosts[host] {
		writeError(w, http.StatusForbidden, "host_not_allowed",
			"This host name is not allowed. Open Fartex at http://127.0.0.1 or http://localhost.")
		return
	}
	cleanPath := path.Clean(r.URL.Path)

	route, allowed := s.routes.match(r.Method, r.URL.Path)
	switch {
	case route != nil:
		s.dispatch(w, r, route)
		return
	case len(allowed) > 0:
		allow := strings.Join(allowed, ", ")
		w.Header().Set("Allow", allow)
		writeError(w, http.StatusMethodNotAllowed, "method_not_allowed",
			"This path does not accept that method. Use one of: "+allow+".")
		return
	case strings.HasPrefix(r.URL.Path, "/api/") || cleanPath == "/api" || strings.HasPrefix(cleanPath, "/api/"):
		// An unknown API path is 404 for everyone. It leaks nothing.
		writeError(w, http.StatusNotFound, "not_found", "This API path does not exist. Check the URL.")
		return
	}

	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		writeError(w, http.StatusMethodNotAllowed, "method_not_allowed",
			"This path accepts GET and HEAD requests. Use one of those methods.")
		return
	}
	s.servePortal(w, r, strings.TrimPrefix(cleanPath, "/"))
}

func (s *Server) ready(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), databaseCheckTimeout)
	defer cancel()

	if reason := s.notReadyReason(ctx); reason != "" {
		writeStarting(w, reason)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ready"})
}

// notReadyReason returns "" when the server is ready, and plain words
// otherwise. /readyz and the ready field of /api/v1/status both use it.
func (s *Server) notReadyReason(ctx context.Context) string {
	if err := s.database.Ping(ctx); err != nil {
		return "The database is unavailable. Check that it is running."
	}
	requiredSchema := int(s.requiredSchema.Load())
	if requiredSchema == 0 {
		return "The ledger is being prepared. Try again shortly."
	}
	schemaVersion, err := s.database.SchemaVersion(ctx)
	if err != nil || schemaVersion < requiredSchema {
		return "The ledger schema is unavailable. Check the database and restart Fartex."
	}
	return ""
}

type statusResponse struct {
	Version       string `json:"version"`
	Profile       string `json:"profile"`
	Database      string `json:"database"`
	SchemaVersion int    `json:"schema_version"`
	Model         string `json:"model"`
	StartedAt     string `json:"started_at"`
	// Ready is true only when /readyz would return 200.
	Ready bool `json:"ready"`
}

func (s *Server) status(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), databaseCheckTimeout)
	defer cancel()

	response := statusResponse{
		Version:   version.Version,
		Profile:   "kit",
		Database:  "down",
		StartedAt: s.startedAt.UTC().Format(time.RFC3339),
	}
	if err := s.database.Ping(ctx); err == nil {
		response.Database = "ok"
		if schemaVersion, err := s.database.SchemaVersion(ctx); err == nil {
			response.SchemaVersion = schemaVersion
		}
	}
	response.Ready = s.notReadyReason(ctx) == ""
	response.Model = readModelStatus(s.backend.ModelStatusDir).Label
	writeJSON(w, http.StatusOK, response)
}

func (s *Server) servePortal(w http.ResponseWriter, r *http.Request, name string) {
	root, err := os.OpenRoot(s.portalDir)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer root.Close()

	if name != "" && servePortalFile(w, r, root, name) {
		return
	}
	if name == "index.html" || !servePortalFile(w, r, root, "index.html") {
		http.NotFound(w, r)
	}
}

func servePortalFile(w http.ResponseWriter, r *http.Request, root *os.Root, name string) bool {
	file, err := root.Open(name)
	if err != nil {
		return false
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return false
	}
	http.ServeContent(w, r, info.Name(), info.ModTime(), file)
	return true
}

func writeStarting(w http.ResponseWriter, reason string) {
	writeJSON(w, http.StatusServiceUnavailable, map[string]string{"status": "starting", "reason": reason})
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

// writeError writes {"error": code, "message": plain words}. Every error
// response of the API has this shape.
func writeError(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, map[string]string{"error": code, "message": showText(message)})
}
