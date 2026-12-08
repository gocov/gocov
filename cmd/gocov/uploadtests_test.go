package main

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gocov/gocov/internal/store"
)

const junitXML = `<testsuite name="pkg">
  <testcase classname="pkg" name="TestSlow" time="2"/>
  <testcase classname="pkg" name="TestBroken" time="0.5"><failure message="boom"/></testcase>
</testsuite>`

// writeReport writes a JUnit report into a fresh directory and returns its
// path.
func writeReport(t *testing.T, name, body string) string {
	t.Helper()
	return filepath.Join(writeFiles(t, map[string]string{name: body}), name)
}

func TestUploadTestsEndToEnd(t *testing.T) {
	srv, st, repo := newLiveServer(t, store.Gate{})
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

// A server from before test results answers with a not-found — or, when
// sign-in is on there, with a redirect to it, which must not be followed
// into its sign-in page and read as the answer.
func TestUploadTestsOlderServer(t *testing.T) {
	tests := []struct {
		name    string
		handler http.Handler
		want    string
	}{
		{name: "open instance", handler: http.NotFoundHandler(), want: "older than this CLI"},
		{name: "behind sign-in", handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodPost {
				_, _ = w.Write([]byte("<!doctype html><title>sign in</title>"))
				return
			}
			http.Redirect(w, r, "/login?next="+r.URL.Path, http.StatusFound)
		}), want: "server returned 302: the server redirected the upload instead of taking it"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := httptest.NewServer(tt.handler)
			t.Cleanup(srv.Close)
			err := runUploadTests([]string{"-server", srv.URL, "-token", "tok", "-commit", "abc", writeReport(t, "junit.xml", junitXML)}, new(strings.Builder))
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("err = %v, want it to say %q", err, tt.want)
			}
		})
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
	srv, st, repo := newLiveServer(t, store.Gate{})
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
