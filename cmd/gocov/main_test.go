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
	st := storemem.New()
	repo := &store.Repo{Slug: "acme/widgets", Token: "tok", DefaultBranch: "main", Forge: "bitbucket",
		Gate: store.Gate{MinCoverage: new(90.0)}}
	if err := st.CreateRepo(t.Context(), repo); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(server.New(server.Config{Store: st, Blobs: blobmem.New(), BaseURL: "http://example"}))
	t.Cleanup(srv.Close)
	return srv
}

// newCannedServer is an upload endpoint that answers every request with
// 201 and body: a response the live server does not send, such as an older
// server's.
func newCannedServer(t *testing.T, body string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return srv
}

// TestUploadExitStatus pins the exit status a CI wrapper reads: a failed
// gate under -fail-on-gate has its own, and the flag changes nothing else —
// not a passing gate, not an upload error, not the secret-less rule that a
// refused upload never fails the build. The gate has failed when the server
// says so in gate_failed, whatever its verdict reads, and when an older
// server, which has no such field, says so in the verdict's words.
func TestUploadExitStatus(t *testing.T) {
	const (
		below = "mode: set\nexample.com/m/a.go:1.1,2.2 4 1\nexample.com/m/a.go:3.1,4.2 1 0\n" // 80%
		above = "mode: set\nexample.com/m/a.go:1.1,2.2 4 1\n"                                 // 100%
		// receipt opens a canned upload response; the gate fields under
		// test close it.
		receipt = `{"id": 1, "total_pct": 80, "covered_stmts": 4, "total_stmts": 5, "build_status": "skipped", `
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
		// wantErr starts the line main prints after "gocov: ".
		wantErr string
	}{
		{name: "gate failed with -fail-on-gate", failOnGate: true, token: "tok", profile: below,
			want: exitGateFailed, wantErr: "coverage gate failed: "},
		{name: "gate failed by gate_failed alone", failOnGate: true, token: "tok", profile: below,
			canned: receipt + `"gate": "total coverage 80% is below the minimum 90%", "gate_failed": true}`,
			want:   exitGateFailed, wantErr: "coverage gate failed: total coverage 80% is below the minimum 90%"},
		{name: "gate failed by an older server's verdict alone", failOnGate: true, token: "tok", profile: below,
			canned: receipt + `"gate": "failed: total coverage 80% is below the minimum 90%"}`,
			want:   exitGateFailed, wantErr: "coverage gate failed: total coverage 80% is below the minimum 90%"},
		{name: "gate passed on an older server", failOnGate: true, token: "tok", profile: below,
			canned: receipt + `"gate": "passed"}`, want: 0},
		{name: "gate_failed alone without the flag", token: "tok", profile: below,
			canned: receipt + `"gate": "total coverage 80% is below the minimum 90%", "gate_failed": true}`,
			want:   0},
		{name: "gate failed without the flag", token: "tok", profile: below, want: 0},
		{name: "gate passed with -fail-on-gate", failOnGate: true, token: "tok", profile: above, want: 0},
		{name: "rejected token with -fail-on-gate", failOnGate: true, token: "wrong", profile: below,
			want: 1, wantErr: "server returned 401"},
		{name: "unreachable server with -fail-on-gate", failOnGate: true, token: "tok", profile: below, serverDown: true,
			want: 1},
		{name: "unreadable profile with -fail-on-gate", failOnGate: true, token: "tok", profile: "not a coverage profile\n",
			want: 1, wantErr: "could not detect the coverage format"},
		{name: "refused secret-less upload with -fail-on-gate", failOnGate: true, oidc: "bb.jwt.token", profile: below,
			want: 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var srv *httptest.Server
			if tt.canned != "" {
				srv = newCannedServer(t, tt.canned)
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
			if tt.wantErr != "" && (err == nil || !strings.HasPrefix(err.Error(), tt.wantErr)) {
				t.Errorf("run error = %v, want it to start with %q", err, tt.wantErr)
			}
		})
	}
}
