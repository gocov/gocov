// Who is signed in, and the middleware that insists on it: the session
// cookie, its server-side row, and the redirect a signed-out visitor gets
// on a page that is not public.

package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/gocov/gocov/internal/store"
)

// Session lifetime is fixed (no sliding renewal); logout revokes
// server-side immediately, and dropped forge membership is re-checked at
// each sign-in.
const sessionTTL = 30 * 24 * time.Hour

const (
	sessionCookie = "gocov_session"
	// stateCookie binds the OAuth callback to the browser that started the
	// flow (CSRF/replay protection). It also carries the in-site path to
	// return to after login.
	stateCookie = "gocov_oauth_state"
)

type ctxKey int

const userKey ctxKey = 0

// currentUser returns the signed-in user, or nil on public pages and when
// auth is not configured.
func currentUser(r *http.Request) *store.User { return currentUserCtx(r.Context()) }

// currentUserCtx is currentUser for code that holds only the context, such
// as an MCP tool.
func currentUserCtx(ctx context.Context) *store.User {
	u, _ := ctx.Value(userKey).(*store.User)
	return u
}

func withUser(ctx context.Context, u *store.User) context.Context {
	return context.WithValue(ctx, userKey, u)
}

// authEnabled reports whether at least one sign-in provider is
// configured — the switch between the open UI and enforced sign-in.
func (s *Server) authEnabled() bool { return len(s.auths) > 0 }

// requireAuth is the enforcement middleware. With no provider configured
// the UI stays open exactly as before (the layout shows a banner instead);
// with one configured, every non-public path needs a valid session — except
// the report pages of repos that may be public, which pass through
// sessionless for the handler to decide by the repo's effective state.
func (s *Server) requireAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !s.authEnabled() || publicPath(r.URL.Path) {
			next.ServeHTTP(w, r)
			return
		}
		u := s.sessionUser(r)
		if u == nil {
			if s.publicReportCandidate(r) || apiSignedOutPath(r.URL.Path) {
				// No session and possibly no login wall: the handler
				// checks whether the repo behind the path is effectively
				// public and redirects to login itself when it is not,
				// so a signed-out browser learns nothing it could not
				// see before these pages existed. No no-store header:
				// the render is anonymous and cacheable.
				next.ServeHTTP(w, r)
				return
			}
			if apiUIPath(r.URL.Path) {
				// The app, not the browser, follows up on a missing
				// session: it sends the viewer to /login itself.
				httpError(w, http.StatusUnauthorized, "sign-in required")
				return
			}
			redirectToLogin(w, r)
			return
		}
		// Protected pages must not be served from cache after logout.
		w.Header().Set("Cache-Control", "no-store")
		next.ServeHTTP(w, r.WithContext(withUser(r.Context(), u)))
	})
}

// publicReportCandidate reports whether a sessionless request may reach
// its handler for a per-repo public decision: a GET (or HEAD — the mux's
// GET patterns serve those too, and crawlers probe with them) on the
// read-only report pages, and only while the instance-level switch
// (GOCOV_PUBLIC_REPORTS) is on. Everything mutating or administrative
// keeps the login wall unconditionally.
func (s *Server) publicReportCandidate(r *http.Request) bool {
	if !s.publicReports || (r.Method != http.MethodGet && r.Method != http.MethodHead) {
		return false
	}
	// The same two report surfaces, as pages and as the UI API behind the
	// single-page app's versions of them; the repo page's upload history
	// is an API read of its own.
	if strings.HasPrefix(r.URL.Path, apiUIPrefix+"repo-uploads/") {
		return true
	}
	p := strings.TrimPrefix(r.URL.Path, strings.TrimSuffix(apiUIPrefix, "/"))
	return strings.HasPrefix(p, "/repos/") || strings.HasPrefix(p, "/uploads/")
}

// publicPath reports whether a path must work without a session: the CI
// surface (upload and test-results APIs, read API, badges, health), the MCP server and the
// OAuth endpoints its clients call (which take tokens, never the cookie),
// embedded assets, the login flow itself and the crawler files. Everything
// else is a protected page.
func publicPath(p string) bool {
	if p == "/api/v1/upload" || p == "/api/v1/test-results" || p == "/healthz" || p == "/login" ||
		p == "/mcp" || p == "/mcp/register" || p == "/mcp/token" ||
		p == "/github/webhook" || p == "/robots.txt" || p == "/sitemap.xml" {
		return true
	}
	return strings.HasPrefix(p, "/badge/") ||
		strings.HasPrefix(p, "/.well-known/") ||
		strings.HasPrefix(p, "/api/v1/reports/") ||
		strings.HasPrefix(p, "/static/") ||
		strings.HasPrefix(p, "/oauth/")
}

// sessionUser resolves the session cookie to a user, or nil.
func (s *Server) sessionUser(r *http.Request) *store.User {
	c, err := r.Cookie(sessionCookie)
	if err != nil || c.Value == "" {
		return nil
	}
	u, err := s.store.UserBySession(r.Context(), hashToken(c.Value))
	if err != nil {
		if !errors.Is(err, store.ErrNotFound) {
			s.log.Error("session lookup", "err", err)
		}
		return nil
	}
	return u
}

// loginURL is the sign-in page, coming back to next afterwards.
func loginURL(next string) string {
	return "/login?next=" + url.QueryEscape(next)
}

func redirectToLogin(w http.ResponseWriter, r *http.Request) {
	next := r.URL.Path
	if r.URL.RawQuery != "" {
		next += "?" + r.URL.RawQuery
	}
	http.Redirect(w, r, loginURL(next), http.StatusFound)
}

// handleLogout implements POST /logout: the session dies server-side, so a
// saved cookie or the back button cannot restore access.
func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(sessionCookie); err == nil && c.Value != "" {
		if err := s.store.DeleteSession(r.Context(), hashToken(c.Value)); err != nil && !errors.Is(err, store.ErrNotFound) {
			s.internalError(w, "deleting session", err)
			return
		}
	}
	clearCookie(w, sessionCookie, s.secureCookies)
	if !s.authEnabled() {
		http.Redirect(w, r, "/", http.StatusFound)
		return
	}
	http.Redirect(w, r, "/login", http.StatusFound)
}

// hashToken is what the sessions table stores instead of the token: a DB
// leak then reveals nothing that authenticates.
func hashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// setCookie writes one of gocov's own cookies: site-wide, script-proof and
// held back from cross-site subrequests. A negative maxAge deletes it.
func setCookie(w http.ResponseWriter, name, value string, maxAge time.Duration, secure bool) {
	http.SetCookie(w, &http.Cookie{
		Name:     name,
		Value:    value,
		Path:     "/",
		MaxAge:   int(maxAge.Seconds()),
		HttpOnly: true,
		Secure:   secure,
		SameSite: http.SameSiteLaxMode,
	})
}

func clearCookie(w http.ResponseWriter, name string, secure bool) {
	setCookie(w, name, "", -time.Second, secure)
}

// stateCookieTTL bounds how long an OAuth round trip may take.
const stateCookieTTL = 10 * time.Minute
