package api

import (
	"context"
	"errors"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/oguzhanf/fartex/internal/auth"
)

// requestHeader must be "1" on every request that is not GET or HEAD. A page
// on another site cannot add a custom header without a CORS preflight, which
// this server never allows.
const requestHeader = "X-Fartex-Request"

type route struct {
	method  string
	parts   []string
	public  bool
	handler http.HandlerFunc
}

type matchedRoute struct {
	*route
	params map[string]string
}

type router struct{ routes []*route }

func (rt *router) add(method, pattern string, public bool, handler http.HandlerFunc) {
	rt.routes = append(rt.routes, &route{method: method, parts: strings.Split(pattern, "/"), public: public, handler: handler})
}

// match finds the route for a request. When the path exists but not for this
// method, it returns no route and the methods that are allowed.
func (rt *router) match(method, path string) (*matchedRoute, []string) {
	parts := strings.Split(path, "/")
	var allowed []string
	for _, candidate := range rt.routes {
		params, ok := matchParts(candidate.parts, parts)
		if !ok {
			continue
		}
		if candidate.method == method || (method == http.MethodHead && candidate.method == http.MethodGet) {
			return &matchedRoute{route: candidate, params: params}, nil
		}
		allowed = append(allowed, candidate.method)
		if candidate.method == http.MethodGet {
			allowed = append(allowed, http.MethodHead)
		}
	}
	return nil, allowed
}

func matchParts(pattern, parts []string) (map[string]string, bool) {
	if len(pattern) != len(parts) {
		return nil, false
	}
	var params map[string]string
	for i, want := range pattern {
		if strings.HasPrefix(want, "{") && strings.HasSuffix(want, "}") {
			if parts[i] == "" {
				return nil, false
			}
			if params == nil {
				params = map[string]string{}
			}
			params[want[1:len(want)-1]] = parts[i]
			continue
		}
		if want != parts[i] {
			return nil, false
		}
	}
	return params, true
}

type sessionKey struct{}

// sessionFrom returns the signed-in session. Handlers behind the session
// check can rely on it.
func sessionFrom(ctx context.Context) auth.Session {
	session, _ := ctx.Value(sessionKey{}).(auth.Session)
	return session
}

// dispatch applies the session check and then the request-header check.
func (s *Server) dispatch(w http.ResponseWriter, r *http.Request, matched *matchedRoute) {
	if !matched.public {
		session, ok := s.authenticate(w, r)
		if !ok {
			return
		}
		r = r.WithContext(context.WithValue(r.Context(), sessionKey{}, session))
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead && r.Header.Get(requestHeader) != "1" {
		writeError(w, http.StatusForbidden, "request_header",
			"This request is missing the "+requestHeader+" header. Use the Fartex portal or add the header with the value 1.")
		return
	}
	for name, value := range matched.params {
		r.SetPathValue(name, value)
	}
	matched.handler(w, r)
}

func (s *Server) authenticate(w http.ResponseWriter, r *http.Request) (auth.Session, bool) {
	if s.backend.Auth != nil {
		if cookie, err := r.Cookie(auth.CookieName); err == nil {
			session, err := s.backend.Auth.Authenticate(r.Context(), cookie.Value)
			switch {
			case err == nil:
				return session, true
			case !errors.Is(err, auth.ErrNoSession):
				log.Printf("session check failed: %v", err)
				writeError(w, http.StatusServiceUnavailable, "unavailable",
					"Fartex could not check your session. Check that the database is running and try again.")
				return auth.Session{}, false
			}
		}
	}
	writeError(w, http.StatusUnauthorized, "unauthorized",
		"Sign in is required. Open the sign-in link, or run: fartex login-link")
	return auth.Session{}, false
}

// Deadlines. The server has a short ReadTimeout and WriteTimeout. Long routes
// replace them with an idle timeout that restarts on every read or write, so a
// big upload or download, or an open event stream, is cut only when it stalls.
// http.ResponseController returns an error where the writer cannot set
// deadlines (a test recorder). That error is ignored on purpose.
var idleTimeout = 2 * time.Minute

func clearReadDeadline(w http.ResponseWriter) {
	_ = http.NewResponseController(w).SetReadDeadline(time.Time{})
}

func extendWriteDeadline(w http.ResponseWriter) {
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(idleTimeout))
}

// idleReader pushes the read deadline forward on every read.
type idleReader struct {
	reader interface{ Read([]byte) (int, error) }
	rc     *http.ResponseController
}

func (r idleReader) Read(p []byte) (int, error) {
	_ = r.rc.SetReadDeadline(time.Now().Add(idleTimeout))
	return r.reader.Read(p)
}
