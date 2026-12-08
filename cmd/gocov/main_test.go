package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	blobmem "github.com/gocov/gocov/internal/blobstore/memory"
	"github.com/gocov/gocov/internal/server"
	"github.com/gocov/gocov/internal/store"
	storemem "github.com/gocov/gocov/internal/store/memory"
)

// TestMain runs the tests outside any CI. The tests that drive run() read
// the real environment, and on a CI runner its own variables leak in: a
// GitHub runner's GITHUB_ACTIONS outranks the Bitbucket and GitLab
// variables a test sets, and its GITHUB_EVENT_PATH swaps in the PR's head
// SHA, which the runner's shallow merge checkout cannot show. Which paths
// the tests took — and so the CLI's coverage — depended on the event that
// ran CI. Each test sets the variables it means.
func TestMain(m *testing.M) {
	for _, kv := range os.Environ() {
		name, _, _ := strings.Cut(kv, "=")
		for _, prefix := range []string{"GITHUB_", "ACTIONS_", "BITBUCKET_", "GITLAB_", "CI_", "GOCOV_"} {
			if strings.HasPrefix(name, prefix) {
				os.Unsetenv(name)
			}
		}
	}
	os.Exit(m.Run())
}

// newGatedServer is a live server tracking acme/widgets, whose gate
// requires 90% total coverage.
func newGatedServer(t *testing.T) *httptest.Server {
	t.Helper()
	srv, _, _ := newLiveServer(t, store.Gate{MinCoverage: new(90.0)})
	return srv
}

// newLiveServer is a live server over an in-memory store tracking
// acme/widgets (token "tok") under gate.
func newLiveServer(t *testing.T, gate store.Gate) (*httptest.Server, *storemem.Store, *store.Repo) {
	t.Helper()
	st := storemem.New()
	repo := &store.Repo{Slug: "acme/widgets", Token: "tok", DefaultBranch: "main", Forge: "bitbucket", Gate: gate}
	if err := st.CreateRepo(t.Context(), repo); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(server.New(server.Config{Store: st, Blobs: blobmem.New(), BaseURL: "http://example"}))
	t.Cleanup(srv.Close)
	return srv, st, repo
}

// TestUploadExitStatus pins the exit status a CI wrapper reads. Under
// -fail-on-gate a failed gate has its own, and so has a secret-less upload
// that did not land, whose gate went unchecked; the flag changes nothing
// else — not a passing gate, not an upload error. Without it the
// secret-less rule stands: an upload that does not land never fails the
// build.
func TestUploadExitStatus(t *testing.T) {
	const (
		below = "mode: set\nexample.com/m/a.go:1.1,2.2 4 1\nexample.com/m/a.go:3.1,4.2 1 0\n" // 80%
		above = "mode: set\nexample.com/m/a.go:1.1,2.2 4 1\n"                                 // 100%
		// receipt opens a canned upload response; the gate fields under
		// test close it.
		receipt = `{"id": 1, "total_pct": 80, "covered_stmts": 4, "total_stmts": 5, "build_status": "skipped", `
		// flagged is a failed gate that only gate_failed gives away: its
		// verdict is not worded "failed: …".
		flagged = receipt + `"gate": "total coverage 80% is below the minimum 90%", "gate_failed": true}`
	)
	tests := []struct {
		name       string
		failOnGate bool
		token      string
		oidc       string // a Bitbucket step's OIDC token, for the secret-less path
		profile    string
		serverDown bool
		// canned, when set, is the response a stub answers the upload with,
		// in place of the live server's.
		canned string
		want   int
		// wantErr starts the line main prints after "gocov: "; against a
		// canned response, whose reasons are known, it is the whole line.
		wantErr string
	}{
		{name: "gate failed with -fail-on-gate", failOnGate: true, token: "tok", profile: below,
			want: exitGateFailed, wantErr: "coverage gate failed: "},
		{name: "gate failed by gate_failed alone", failOnGate: true, token: "tok", profile: below, canned: flagged,
			want: exitGateFailed, wantErr: "coverage gate failed: total coverage 80% is below the minimum 90%"},
		{name: "gate failed by an older server's verdict alone", failOnGate: true, token: "tok", profile: below,
			canned: receipt + `"gate": "failed: total coverage 80% is below the minimum 90%"}`,
			want:   exitGateFailed, wantErr: "coverage gate failed: total coverage 80% is below the minimum 90%"},
		{name: "gate passed on an older server", failOnGate: true, token: "tok", profile: below,
			canned: receipt + `"gate": "passed"}`, want: 0},
		{name: "gate failed by gate_failed with no verdict", failOnGate: true, token: "tok", profile: below,
			canned: receipt + `"gate_failed": true}`, want: exitGateFailed, wantErr: "coverage gate failed"},
		{name: "gate_failed alone without the flag", token: "tok", profile: below, canned: flagged, want: 0},
		{name: "gate failed without the flag", token: "tok", profile: below, want: 0},
		{name: "gate passed with -fail-on-gate", failOnGate: true, token: "tok", profile: above, want: 0},
		{name: "rejected token with -fail-on-gate", failOnGate: true, token: "wrong", profile: below,
			want: 1, wantErr: "server returned 401"},
		{name: "unreachable server with -fail-on-gate", failOnGate: true, token: "tok", profile: below, serverDown: true,
			want: 1},
		{name: "unreadable profile with -fail-on-gate", failOnGate: true, token: "tok", profile: "not a coverage profile\n",
			want: 1, wantErr: "could not detect the coverage format"},
		{name: "refused secret-less upload with -fail-on-gate", failOnGate: true, oidc: "bb.jwt.token", profile: below,
			want: exitGateUnchecked, wantErr: "coverage gate not checked: the upload did not land"},
		{name: "refused secret-less upload without the flag", oidc: "bb.jwt.token", profile: below, want: 0},
		{name: "secret-less upload to an unreachable server with -fail-on-gate", failOnGate: true, oidc: "bb.jwt.token",
			profile: below, serverDown: true, want: exitGateUnchecked},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var srv *httptest.Server
			if tt.canned != "" {
				// The read API's stub answers any request with what it is given.
				srv, _ = newReportServer(t, http.StatusCreated, tt.canned)
			} else {
				srv = newGatedServer(t)
			}
			if tt.serverDown {
				srv.Close()
			}
			noGitHubIDToken(t)
			t.Setenv("BITBUCKET_STEP_OIDC_TOKEN", tt.oidc)

			args := []string{"upload", "-server", srv.URL, "-token", tt.token,
				"-repo", "acme/widgets", "-commit", "abc123", "-branch", "main"}
			if tt.failOnGate {
				args = append(args, "-fail-on-gate")
			}
			err := run(append(args, writeProfileOf(t, tt.profile)))
			if got := exitStatus(err); got != tt.want {
				t.Errorf("exit status = %d (run: %v), want %d", got, err, tt.want)
			}
			var line string
			if err != nil {
				line = err.Error()
			}
			switch {
			case tt.wantErr == "":
			case tt.canned != "" && line != tt.wantErr:
				t.Errorf("run error = %q, want %q", line, tt.wantErr)
			case tt.canned == "" && !strings.HasPrefix(line, tt.wantErr):
				t.Errorf("run error = %q, want it to start with %q", line, tt.wantErr)
			}
		})
	}
}
