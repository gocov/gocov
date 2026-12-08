package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	blobmem "github.com/gocov/gocov/internal/blobstore/memory"
	"github.com/gocov/gocov/internal/server"
	"github.com/gocov/gocov/internal/store"
	storemem "github.com/gocov/gocov/internal/store/memory"
)

const junitXML = `<testsuite name="pkg">
  <testcase classname="pkg" name="TestSlow" time="2"/>
  <testcase classname="pkg" name="TestBroken" time="0.5"><failure message="boom"/></testcase>
</testsuite>`

// writeReport writes a JUnit report into a fresh directory and returns its
// path.
func writeReport(t *testing.T, name, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func newTestResultsServer(t *testing.T) (*httptest.Server, *storemem.Store, *store.Repo) {
	t.Helper()
	st := storemem.New()
	repo := &store.Repo{Slug: "acme/widgets", Token: "tok", DefaultBranch: "main", Forge: "bitbucket"}
	if err := st.CreateRepo(t.Context(), repo); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(server.New(server.Config{Store: st, Blobs: blobmem.New(), BaseURL: "http://example"}))
	t.Cleanup(srv.Close)
	return srv, st, repo
}

func TestUploadTestsEndToEnd(t *testing.T) {
	srv, st, repo := newTestResultsServer(t)
	unit := writeReport(t, "unit.xml", junitXML)
	more := writeReport(t, "more.xml", `<testsuite><testcase name="TestOther" time="0.1"><skipped/></testcase></testsuite>`)

	var out strings.Builder
	err := runUploadTests([]string{
		"-server", srv.URL, "-token", "tok", "-repo", "acme/widgets", "-commit", "abc1234def", "-branch", "main", "-part", "unit",
		unit, more, unit, // a path named twice is sent once
	}, &out)
	if err != nil {
		t.Fatal(err)
	}
	want := "uploaded test results for abc1234: 3 cases (1 failed, 1 skipped)\npart: unit\n"
	if out.String() != want {
		t.Errorf("output:\n%s\nwant:\n%s", out.String(), want)
	}
	snap, err := st.SlowestTests(t.Context(), repo.ID, "main", 1)
	if err != nil {
		t.Fatal(err)
	}
	if snap.Total != 3 || snap.Slowest[0].Name != "TestSlow" {
		t.Errorf("stored = %+v, want 3 cases, TestSlow slowest", snap)
	}

	// The server's refusal surfaces with its reason, and fails a token
	// upload as `gocov upload` does.
	err = runUploadTests([]string{"-server", srv.URL, "-token", "tok", "-repo", "acme/widgets", "-commit", "abc1234def",
		writeReport(t, "coverage.xml", `<coverage/>`)}, &out)
	if err == nil || !strings.Contains(err.Error(), "coverage.xml: not a JUnit XML report") {
		t.Errorf("non-JUnit report: err = %v, want the server's reason", err)
	}
}

func TestUploadTestsOlderServer(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(srv.Close)
	err := runUploadTests([]string{"-server", srv.URL, "-token", "tok", "-commit", "abc", writeReport(t, "junit.xml", junitXML)}, new(strings.Builder))
	if err == nil || !strings.Contains(err.Error(), "older than this CLI") {
		t.Errorf("err = %v, want it to say the server predates test results", err)
	}
}

func TestUploadTestsFlagAfterFile(t *testing.T) {
	err := runUploadTests([]string{"-token", "tok", "junit.xml", "-part", "e2e"}, new(strings.Builder))
	if err == nil || !strings.Contains(err.Error(), "flags go before the files") {
		t.Errorf("err = %v, want the flag-order refusal", err)
	}
	if err := runUploadTests(nil, new(strings.Builder)); err == nil || err.Error() != uploadTestsUsage {
		t.Errorf("no files: err = %v, want the usage", err)
	}
}

// A secret-less upload the server refuses leaves the build green, as a
// coverage upload does.
func TestUploadTestsSecretLessRefusalExitsZero(t *testing.T) {
	srv, st, repo := newTestResultsServer(t)
	t.Setenv("GOCOV_TOKEN", "")
	t.Setenv("BITBUCKET_STEP_OIDC_TOKEN", "bb.jwt.token")
	err := runUploadTests([]string{"-server", srv.URL, "-repo", "acme/widgets", "-commit", "abc", writeReport(t, "junit.xml", junitXML)}, new(strings.Builder))
	if err != nil {
		t.Errorf("err = %v, want nil: a refused OIDC upload must not fail the build", err)
	}
	if _, err := st.SlowestTests(t.Context(), repo.ID, "main", 1); err == nil {
		t.Error("the refused upload stored test results")
	}
}
