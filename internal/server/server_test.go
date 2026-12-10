package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	blobmem "github.com/gocov/gocov/internal/blobstore/memory"
	forgefake "github.com/gocov/gocov/internal/forge/fake"
	"github.com/gocov/gocov/internal/store"
	storemem "github.com/gocov/gocov/internal/store/memory"
	"github.com/gocov/gocov/internal/text"
)

const testProfile = `mode: set
example.com/m/a.go:1.1,5.2 6 1
example.com/m/a.go:7.1,9.2 2 0
example.com/m/b.go:1.1,3.2 2 1
`

// testProfile: a.go 6/8, b.go 2/2, total 8/10 = 80%.

type fixture struct {
	srv   *Server
	store *storemem.Store
	blobs *blobmem.Store
	forge *forgefake.Forge
	repo  *store.Repo
}

// newFixture builds a bitbucket-forge server with the repo acme/widgets.
// A non-nil connected map wires a one-click Bitbucket connection (grant
// on workspace acme) so the repo's forge surfaces are reachable through
// f.forge; nil leaves the repo with no forge access. The map's contents
// are ignored — only nil vs non-nil matters — so existing call sites that
// passed credential maps keep working.

func newFixture(t *testing.T, connected map[string]string) *fixture {
	t.Helper()
	ctx := t.Context()
	st := storemem.New()
	repo := &store.Repo{
		Forge:         "bitbucket",
		Slug:          "acme/widgets",
		Token:         "secret-token",
		DefaultBranch: "main",
	}
	if err := st.CreateRepo(ctx, repo); err != nil {
		t.Fatal(err)
	}
	blobs := blobmem.New()
	ff := forgefake.New()
	cfg := Config{
		Store:   st,
		Blobs:   blobs,
		BaseURL: "https://gocov.example",
	}
	if connected != nil {
		ws := &store.Workspace{Forge: "bitbucket", Prefix: "acme", Token: "ws-secret", DefaultBranch: "main"}
		if err := st.CreateWorkspace(ctx, ws); err != nil {
			t.Fatal(err)
		}
		if err := st.SetWorkspaceGrant(ctx, ws.ID, "bitbucket", store.Grant{Account: "covbot", RefreshToken: "rt-0"}); err != nil {
			t.Fatal(err)
		}
		cfg.BitbucketConnect = &fakeBBConnect{grantForge: ff}
	}
	return &fixture{srv: New(cfg), store: st, blobs: blobs, forge: ff, repo: repo}
}

// postedFile is one file field of an upload request.
type postedFile struct{ field, name, body string }

// multipartUpload is an upload request's body with one coverage.out in
// the `profile` field, or with no file at all for an empty profileBody.
func multipartUpload(t *testing.T, fields map[string]string, profileBody string) (*bytes.Buffer, string) {
	t.Helper()
	if profileBody == "" {
		return multipartFiles(t, fields)
	}
	return multipartFiles(t, fields, postedFile{"profile", "coverage.out", profileBody})
}

// multipartFiles is an upload request's body carrying the given file
// fields, in order.
func multipartFiles(t *testing.T, fields map[string]string, files ...postedFile) (*bytes.Buffer, string) {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	for k, v := range fields {
		if err := mw.WriteField(k, v); err != nil {
			t.Fatal(err)
		}
	}
	for _, file := range files {
		fw, err := mw.CreateFormFile(file.field, file.name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(fw, file.body); err != nil {
			t.Fatal(err)
		}
	}
	if err := mw.Close(); err != nil {
		t.Fatal(err)
	}
	return &buf, mw.FormDataContentType()
}

func doUpload(t *testing.T, f *fixture, token string, fields map[string]string, profileBody string) *httptest.ResponseRecorder {
	t.Helper()
	body, contentType := multipartUpload(t, fields, profileBody)
	return postUpload(f, token, body, contentType)
}

// doUploadFiles posts an upload carrying the given file fields, in order.
func doUploadFiles(t *testing.T, f *fixture, token string, fields map[string]string, files ...postedFile) *httptest.ResponseRecorder {
	t.Helper()
	body, contentType := multipartFiles(t, fields, files...)
	return postUpload(f, token, body, contentType)
}

func postUpload(f *fixture, token string, body *bytes.Buffer, contentType string) *httptest.ResponseRecorder {
	return postMultipart(f, "/api/v1/upload", token, body, contentType)
}

// postMultipart posts a multipart body to one of the CI endpoints, with
// token as its bearer when there is one.
func postMultipart(f *fixture, path, token string, body *bytes.Buffer, contentType string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, path, body)
	req.Header.Set("Content-Type", contentType)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	f.srv.ServeHTTP(rec, req)
	return rec
}

func getAccept(f *fixture, path, accept string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.Header.Set("Accept", accept)
	rec := httptest.NewRecorder()
	f.srv.ServeHTTP(rec, req)
	return rec
}

// An answer repeats a string it is given whole while the string is no
// longer than a name can be, and only its start past that, whatever the
// string is and however it is formatted. Nothing else about the message
// changes, and the caller's arguments are left as they were.
func TestHTTPErrorHoldsItsStrings(t *testing.T) {
	long := strings.Repeat("a", 1<<20)
	start := strings.Repeat("a", 64) + "…"
	for _, tc := range []struct {
		format string
		args   []any
		want   string
	}{
		{"missing field: commit", nil, "missing field: commit"},
		{"repo %q not found on %s", []any{"acme/widgets", "github"}, `repo "acme/widgets" not found on github`},
		{"invalid commit %q: want up to %d characters", []any{long, 64}, `invalid commit "` + start + `": want up to 64 characters`},
		{"token is for repo %q, not %q", []any{long, long}, `token is for repo "` + start + `", not "` + start + `"`},
		{"%s", []any{long}, start},
		{"%v", []any{strings.Repeat("é", text.MaxWhole/2)}, strings.Repeat("é", text.MaxWhole/2)},
		{"%v", []any{strings.Repeat("é", text.MaxWhole/2) + "x"}, strings.Repeat("é", 64) + "…"},
		// An error is as long as its maker left it.
		{"%s: %v", []any{long, errors.New("no such thing")}, start + ": no such thing"},
	} {
		given := slices.Clone(tc.args)
		rec := httptest.NewRecorder()
		httpError(rec, http.StatusBadRequest, tc.format, tc.args...)
		if got := decodeJSON[map[string]string](t, rec)["error"]; rec.Code != http.StatusBadRequest || got != tc.want {
			t.Errorf("httpError(%q): %d %.200q, want 400 %.200q", tc.format, rec.Code, got, tc.want)
		}
		if !slices.Equal(tc.args, given) {
			t.Errorf("httpError(%q) changed the arguments it was called with", tc.format)
		}
	}
}

func TestHealthz(t *testing.T) {
	get := func(srv *Server) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
		return rec
	}
	base := Config{
		Store: storemem.New(),
		Blobs: blobmem.New(),
	}

	t.Run("no probe configured", func(t *testing.T) {
		if rec := get(New(base)); rec.Code != http.StatusOK {
			t.Errorf("status = %d, want 200", rec.Code)
		}
	})
	t.Run("healthy probe", func(t *testing.T) {
		cfg := base
		cfg.Health = func(context.Context) error { return nil }
		if rec := get(New(cfg)); rec.Code != http.StatusOK {
			t.Errorf("status = %d, want 200", rec.Code)
		}
	})
	t.Run("failing probe", func(t *testing.T) {
		cfg := base
		cfg.Health = func(context.Context) error { return errFake }
		if rec := get(New(cfg)); rec.Code != http.StatusServiceUnavailable {
			t.Errorf("status = %d, want 503", rec.Code)
		}
	})
}

// Every page route answers with the app shell: Go settles the access
// question and the status, React draws the body. The shell is the same
// document on all of them — only the head and the status differ. (/login
// is the exception this fixture cannot show: with no sign-in configured
// it redirects to the dashboard, which oauth_test.go covers.)
func TestPageRoutesServeTheShell(t *testing.T) {
	f := newFixture(t, nil)
	doUpload(t, f, "secret-token", map[string]string{"commit": "abc123def456789", "branch": "main"}, testProfile)

	for _, path := range []string{
		"/",
		"/onboarding",
		"/_components",
		"/w/bitbucket/acme",
		"/workspace-settings/bitbucket/acme",
		"/workspace-setup/bitbucket/acme",
		"/repo-settings/bitbucket/acme/widgets",
		"/repos/bitbucket/acme/widgets",
		"/uploads/1",
		"/uploads/1/files/example.com/m/a.go",
	} {
		rec := get(f, path)
		if rec.Code != http.StatusOK {
			t.Errorf("%s: status = %d, want 200", path, rec.Code)
			continue
		}
		if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/html") {
			t.Errorf("%s: content-type = %q, want text/html", path, ct)
		}
		if !strings.Contains(rec.Body.String(), `id="root"`) {
			t.Errorf("%s did not serve the app shell:\n%s", path, rec.Body)
		}
	}

	// A report that does not exist is a 404 — still the shell, so the app
	// draws its not-found panel.
	for _, path := range []string{"/repos/bitbucket/no/such", "/uploads/999"} {
		rec := get(f, path)
		if rec.Code != http.StatusNotFound {
			t.Errorf("%s: status = %d, want 404", path, rec.Code)
		}
		if !strings.Contains(rec.Body.String(), `id="root"`) {
			t.Errorf("%s: 404 did not serve the shell:\n%s", path, rec.Body)
		}
	}
}

// The shell is servable from a binary built without the web bundle, so
// every status code, redirect and head injection is testable with the Go
// toolchain alone.
func TestShellFallbackWithoutTheWebBuild(t *testing.T) {
	shell := string(injectHead([]byte(fallbackShell), appHead{}))
	for _, want := range []string{"<!doctype html>", shellTitle, `<div id="root"></div>`, "not built into this binary"} {
		if !strings.Contains(shell, want) {
			t.Errorf("the built-in shell misses %q:\n%s", want, shell)
		}
	}
	// Whichever shell the binary carries, head injection has an anchor to
	// replace and the app has a root to mount on.
	built := string(appShell())
	if !strings.Contains(built, shellTitle) || !strings.Contains(built, `id="root"`) {
		t.Errorf("the served shell broke its contract:\n%s", built)
	}
}

// Head injection replaces exactly the one title tag, and escapes every
// dynamic value on the way in: a slug is attacker-chosen (anyone can name
// a repo), so it must never be able to close a tag.
func TestShellHeadInjectionEscapes(t *testing.T) {
	const shell = "<head>" + shellTitle + "</head><body><div id=\"root\"></div></body>"
	got := string(injectHead([]byte(shell), appHead{
		Title: `acme/<script>alert(1)</script> code coverage — gocov`,
		Extra: `<link rel="canonical" href="https://gocov.example/repos/github/acme/x">`,
	}))
	if strings.Contains(got, "<script>") {
		t.Errorf("a slug broke out of the title tag:\n%s", got)
	}
	if !strings.Contains(got, "&lt;script&gt;") {
		t.Errorf("the title was not escaped:\n%s", got)
	}
	if !strings.Contains(got, `<link rel="canonical"`) {
		t.Errorf("the extra head tags were dropped:\n%s", got)
	}
	if strings.Contains(got, shellTitle) {
		t.Errorf("the anchor tag survived the replacement:\n%s", got)
	}
	// Nothing to inject leaves the shell byte for byte as it was.
	if got := string(injectHead([]byte(shell), appHead{})); got != shell {
		t.Errorf("an empty head rewrote the shell:\n%s", got)
	}
}

func TestStaticAssetsServed(t *testing.T) {
	f := newFixture(t, nil)
	rec := get(f, "/static/favicon.svg")
	if rec.Code != http.StatusOK || rec.Body.Len() == 0 {
		t.Errorf("favicon: code=%d len=%d", rec.Code, rec.Body.Len())
	}
	if cc := rec.Header().Get("Cache-Control"); !strings.Contains(cc, "max-age") {
		t.Errorf("favicon: no cache header (%q)", cc)
	}
}

func TestNotFoundPage(t *testing.T) {
	f := newFixture(t, nil)

	t.Run("catch-all serves the shell for a browser GET", func(t *testing.T) {
		rec := getAccept(f, "/does/not/exist", "text/html")
		if rec.Code != http.StatusNotFound {
			t.Fatalf("status = %d, want 404", rec.Code)
		}
		if !strings.Contains(rec.Body.String(), `id="root"`) {
			t.Errorf("body is not the shell:\n%s", rec.Body)
		}
		if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/html") {
			t.Errorf("content-type = %q, want text/html", ct)
		}
		// The requested path is never echoed back: a 404 must read the same
		// for a mistyped URL and for a repo the viewer may not see.
		if strings.Contains(rec.Body.String(), "/does/not/exist") {
			t.Errorf("the 404 echoes the requested path:\n%s", rec.Body)
		}
	})

	t.Run("catch-all stays plain for non-browser GET", func(t *testing.T) {
		rec := getAccept(f, "/does/not/exist", "application/json")
		if rec.Code != http.StatusNotFound {
			t.Fatalf("status = %d, want 404", rec.Code)
		}
		if strings.Contains(rec.Body.String(), `id="root"`) {
			t.Error("a plain 404 should not carry the shell")
		}
	})
}

// A percent-escape can spell any byte, and a path value or a query
// parameter that carries a NUL byte, or bytes that are not UTF-8, is not a
// name the store can be asked about: Postgres fails the query, and the
// request used to end in a 500. Such a URL is malformed, on every route
// alike and before sign-in is looked at, so the answer says nothing about
// what exists.
func TestURLThatIsNotTextIsMalformed(t *testing.T) {
	open := newFixture(t, nil)
	walled, sess := newWorkspaceFixture(t, true)
	// The check is one, ahead of every route (FuzzRequestText sends the
	// same bytes down each of them): a path value and a query value, on a
	// route anyone may read and on one behind sign-in, escaped and raw.
	var targets []string
	for _, bad := range []string{"%00", "%ff", "\xff"} {
		targets = append(targets,
			"/badge/bitbucket/acme/wid"+bad+"gets.svg",
			"/repos/bitbucket/acme/wid"+bad+"gets",
			"/api/v1/reports/bitbucket/acme/widgets?branch="+bad,
			"/api/ui/repo-uploads/bitbucket/acme/widgets?branch="+bad,
		)
	}
	for _, target := range targets {
		for who, rec := range map[string]*httptest.ResponseRecorder{
			"an open instance":      get(open, target),
			"signed out":            get(walled, target),
			"signed in as a member": get(walled, target, sess),
		} {
			if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "malformed URL") {
				t.Errorf("%s, GET %q: status = %d, body = %s; want 400 malformed URL", who, target, rec.Code, rec.Body)
			}
		}
	}
	// The verb does not matter: the check is the URL's.
	if rec := postJSON(t, walled, "/api/ui/repo-settings/save/bitbucket/acme/wid%00gets", repoSettingsInput{DefaultBranch: "main"}, sess); rec.Code != http.StatusBadRequest {
		t.Errorf("POST with a NUL in the slug: status = %d, want 400", rec.Code)
	}

	// Text is text in any script, escaped or not, and reaches its handler.
	for target, want := range map[string]int{
		"/badge/bitbucket/acme/w%C3%AFdgets.svg":                       http.StatusNotFound,
		"/badge/bitbucket/acme/wïdgets.svg":                            http.StatusNotFound,
		"/api/v1/reports/bitbucket/acme/widgets?branch=fe%C3%A2ture/✓": http.StatusNotFound,
		"/api/ui/repo-uploads/bitbucket/acme/widgets?branch=%E2%9C%93": http.StatusOK,
		"/repos/bitbucket/acme/widgets?branch=a%20b%0Ac":               http.StatusOK,
	} {
		if rec := get(open, target); rec.Code != want {
			t.Errorf("GET %q: status = %d, want %d (body %s)", target, rec.Code, want, rec.Body)
		}
	}
}

// Whatever bytes a request carries where it names or describes something
// — in its path, its query, a form field, a file's name, its token, a tool
// argument — the answer is not a 500. The in-memory store refuses what
// Postgres refuses (text.Storable, a negative offset), so a string that
// gets past the server to the store shows up here as it would in
// production.
//
//	go test ./internal/server -run '^$' -fuzz FuzzRequestText -fuzztime 1m -fuzzminimizetime 1x
//
// docs/development.md says why the last flag is there.
func FuzzRequestText(f *testing.F) {
	for _, seed := range []string{
		"main", "", "feature/ünïcödé-✓", "a\x00b", "\xff\xfe", "caf\xe9", "cut \xe2\x9c", "%00", "%ff",
		"a b", "../..", "x\r\ny", `q"uo\te`, "acme/widgets", "secret-token", "feed1234", "42",
		// As a page: past any int, and an int whose offset is past any.
		"99999999999999999999", "922337203685477581", "-1",
	} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, s string) {
		fx := newPublicFixture(t, store.VisibilityPublic, true)
		seedCommitReport(t, fx, prReport())
		check := func(what string, rec *httptest.ResponseRecorder) {
			t.Helper()
			if rec.Code == http.StatusInternalServerError || strings.Contains(rec.Body.String(), "internal error") {
				t.Errorf("%s with %q: status = %d, body = %s", what, s, rec.Code, rec.Body)
			}
		}

		inPath, inQuery := url.PathEscape(s), url.QueryEscape(s)
		for _, target := range []string{
			"/badge/bitbucket/acme/" + inPath + ".svg",
			"/badge/" + inPath + "/acme/widgets.svg",
			"/api/v1/reports/bitbucket/acme/" + inPath,
			"/api/v1/reports/bitbucket/acme/widgets?commit=" + inQuery,
			"/api/v1/reports/bitbucket/acme/widgets?branch=" + inQuery,
			"/api/v1/reports/bitbucket/acme/widgets?commit=feed1234&pr_id=" + inQuery,
			"/repos/bitbucket/acme/" + inPath,
			"/api/ui/repos/bitbucket/acme/" + inPath,
			"/api/ui/repos/bitbucket/acme/widgets?branch=" + inQuery,
			"/api/ui/repo-uploads/bitbucket/acme/widgets?branch=" + inQuery,
			"/api/ui/repo-uploads/bitbucket/acme/widgets?page=" + inQuery,
			"/api/ui/repo-uploads/bitbucket/acme/widgets?branch=main&page=" + inQuery,
			"/api/ui/uploads/7/files/" + inPath + "?parts=" + inQuery,
			"/uploads/" + inPath,
		} {
			check("GET "+target, get(fx, target))
		}
		check("a read with the token", getWith(fx, "/api/v1/reports/bitbucket/acme/widgets?commit=feed1234", s))

		named := map[string]string{"commit": "c1", "branch": s, "pr_id": s, "path_prefix": s}
		shown := map[string]string{"commit": "c1", "uploader": s, "commit_message": s, "commit_author": s, "ci_run_url": s}
		check("an upload it names", doUpload(t, fx, "secret-token", named, testProfile))
		check("an upload it describes", doUploadFiles(t, fx, "secret-token", shown, postedFile{"profile", s, testProfile}))
		check("an upload to the repo", doUpload(t, fx, "ws-secret", map[string]string{"commit": "c1", "repo": s}, testProfile))
		check("an upload of the commit", doUpload(t, fx, "secret-token", map[string]string{"commit": s, "part": s, "format": s, "ignore": s}, testProfile))
		check("an upload with the token", doUpload(t, fx, s, map[string]string{"commit": "c1"}, testProfile))
		check("an upload with no token", doUpload(t, fx, "", map[string]string{"commit": "c1", "repo": s, "run_id": "7", "run_attempt": "1", "pr_id": "3", "head_repo": s}, testProfile))
		check("test results", postTestResults(t, fx, "secret-token", map[string]string{"commit": "c1", "branch": s, "pr_id": s},
			postedFile{"reports", s, junitReport}))

		tok := strangerToken(t, fx)
		for _, args := range []map[string]string{
			{"forge": "bitbucket", "repo": s},
			{"forge": s, "repo": "acme/widgets"},
			{"forge": "bitbucket", "repo": "acme/widgets", "commit": s},
			{"forge": "bitbucket", "repo": "acme/widgets", "branch": s},
			{"forge": "bitbucket", "repo": "acme/widgets", "commit": "feed1234", "pr_id": s},
		} {
			raw, err := json.Marshal(args)
			if err != nil {
				t.Fatal(err)
			}
			check("get_report "+string(raw), postMCP(fx, tok, getReportCall(string(raw))))
		}
	})
}
