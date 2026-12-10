package server

import (
	"encoding/json/v2"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gocov/gocov/internal/core"
	"github.com/gocov/gocov/internal/store"
)

const junitReport = `<?xml version="1.0" encoding="UTF-8"?>
<testsuites>
  <testsuite name="github.com/acme/widgets/store">
    <testcase classname="github.com/acme/widgets/store" name="TestSlow" time="2.5"/>
    <testcase classname="github.com/acme/widgets/store" name="TestBroken" time="0.1"><failure message="boom"/></testcase>
    <testcase classname="github.com/acme/widgets/store" name="TestLater"><skipped/></testcase>
  </testsuite>
</testsuites>`

// postTestResults posts a test-results upload carrying the given files.
func postTestResults(t *testing.T, f *fixture, token string, fields map[string]string, files ...postedFile) *httptest.ResponseRecorder {
	t.Helper()
	body, contentType := multipartFiles(t, fields, files...)
	return postMultipart(f, "/api/v1/test-results", token, body, contentType)
}

func report(body string) postedFile { return postedFile{"reports", "junit.xml", body} }

func TestTestResultsUpload(t *testing.T) {
	f := newFixture(t, nil)
	ctx := t.Context()
	fields := map[string]string{"repo": "acme/widgets", "commit": "abc123", "part": "Unit"}

	rec := postTestResults(t, f, "secret-token", fields, report(junitReport))
	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body)
	}
	var resp testResultsResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	want := testResultsResponse{Commit: "abc123", Branch: "main", Part: "unit", Cases: 3, Failed: 1, Skipped: 1}
	if resp != want {
		t.Errorf("response = %+v, want %+v", resp, want)
	}
	snap, err := f.store.SlowestTests(ctx, f.repo.ID, "main", 1)
	if err != nil {
		t.Fatal(err)
	}
	if snap.CommitSHA != "abc123" || len(snap.Slowest) != 1 || snap.Slowest[0].Name != "TestSlow" {
		t.Errorf("stored = %+v, want abc123 with TestSlow slowest", snap)
	}

	// Several reports make one run, and uploading the part again replaces it.
	rec = postTestResults(t, f, "secret-token", fields,
		postedFile{"reports", "a.xml", `<testsuite><testcase name="a" time="1"/></testsuite>`},
		postedFile{"reports", "b.xml", `<testsuite><testcase name="b" time="3"/></testsuite>`})
	if rec.Code != http.StatusCreated {
		t.Fatalf("re-upload: status = %d, body = %s", rec.Code, rec.Body)
	}
	if snap, err = f.store.SlowestTests(ctx, f.repo.ID, "main", 0); err != nil {
		t.Fatal(err)
	}
	if snap.Total != 2 || snap.Slowest[0].Name != "b" {
		t.Errorf("after re-upload = %+v, want the two new cases, b slowest", snap)
	}

	// Test results are not coverage: no upload, so no report or forge push.
	if ups, err := f.store.ListUploads(ctx, f.repo.ID, 0, 0); err != nil || len(ups) != 0 {
		t.Errorf("coverage uploads = %d (%v), want none", len(ups), err)
	}
}

func TestTestResultsRefusals(t *testing.T) {
	fields := func(extra ...string) map[string]string {
		m := map[string]string{"repo": "acme/widgets", "commit": "abc123"}
		for i := 0; i+1 < len(extra); i += 2 {
			if extra[i+1] == "" {
				delete(m, extra[i])
			} else {
				m[extra[i]] = extra[i+1]
			}
		}
		return m
	}
	tooManyFiles := make([]postedFile, maxTestReportsPerUpload+1)
	for i := range tooManyFiles {
		tooManyFiles[i] = postedFile{"reports", fmt.Sprintf("TEST-%d.xml", i), junitReport}
	}
	tooManyCases := "<testsuite>" + strings.Repeat(`<testcase name="a"/>`, core.MaxTestCases+1) + "</testsuite>"
	tests := []struct {
		name     string
		token    string
		fields   map[string]string
		files    []postedFile
		wantCode int
		wantMsg  string
	}{
		{name: "no credential", fields: fields(), files: []postedFile{report(junitReport)}, wantCode: http.StatusUnauthorized},
		{name: "wrong token", token: "nope", fields: fields(), files: []postedFile{report(junitReport)}, wantCode: http.StatusUnauthorized},
		{name: "another repo's slug", token: "secret-token", fields: fields("repo", "acme/other"), files: []postedFile{report(junitReport)}, wantCode: http.StatusForbidden},
		{name: "no commit", token: "secret-token", fields: fields("commit", ""), files: []postedFile{report(junitReport)}, wantCode: http.StatusBadRequest, wantMsg: "missing field: commit"},
		{name: "bad part", token: "secret-token", fields: fields("part", "a b"), files: []postedFile{report(junitReport)}, wantCode: http.StatusBadRequest},
		{name: "no report", token: "secret-token", fields: fields(), wantCode: http.StatusBadRequest, wantMsg: "missing file field: reports"},
		{name: "coverage in the profile field", token: "secret-token", fields: fields(), files: []postedFile{{"profile", "coverage.out", testProfile}}, wantCode: http.StatusBadRequest, wantMsg: "reports"},
		{name: "too many reports", token: "secret-token", fields: fields(), files: tooManyFiles, wantCode: http.StatusBadRequest, wantMsg: "split them across parts"},
		{name: "not JUnit", token: "secret-token", fields: fields(), files: []postedFile{{"reports", "cobertura.xml", `<coverage line-rate="1"/>`}}, wantCode: http.StatusUnprocessableEntity, wantMsg: "cobertura.xml: not a JUnit XML report"},
		{name: "malformed", token: "secret-token", fields: fields(), files: []postedFile{report(`<testsuite><testcase>`)}, wantCode: http.StatusUnprocessableEntity, wantMsg: "invalid JUnit XML"},
		{name: "no cases", token: "secret-token", fields: fields(), files: []postedFile{report(`<testsuites/>`)}, wantCode: http.StatusUnprocessableEntity, wantMsg: "no test cases"},
		{name: "too many cases", token: "secret-token", fields: fields(), files: []postedFile{report(tooManyCases)}, wantCode: http.StatusRequestEntityTooLarge, wantMsg: "at most 100000"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFixture(t, nil)
			rec := postTestResults(t, f, tt.token, tt.fields, tt.files...)
			if rec.Code != tt.wantCode {
				t.Fatalf("status = %d, want %d; body = %s", rec.Code, tt.wantCode, rec.Body)
			}
			if !strings.Contains(rec.Body.String(), tt.wantMsg) {
				t.Errorf("body = %s, want it to mention %q", rec.Body, tt.wantMsg)
			}
			if _, err := f.store.SlowestTests(t.Context(), f.repo.ID, "main", 1); err == nil {
				t.Error("a refused upload stored test results")
			}
		})
	}
}

// A fork PR's workflow run uploads its coverage and its test results, each
// claimed on its own; a replay of either is refused, and a refused report
// frees the claim for the retry.
func TestTestResultsTokenless(t *testing.T) {
	f, _, _ := newTokenlessFixture(t)
	if rec := doUpload(t, f, "", tokenlessFields(), testProfile); rec.Code != http.StatusCreated {
		t.Fatalf("coverage: status = %d, body = %s", rec.Code, rec.Body)
	}
	if rec := postTestResults(t, f, "", tokenlessFields(), report(`<testsuite/>`)); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("empty report: status = %d, body = %s", rec.Code, rec.Body)
	}
	rec := postTestResults(t, f, "", tokenlessFields(), report(junitReport))
	if rec.Code != http.StatusCreated {
		t.Fatalf("test results after the coverage and a refused try: status = %d, body = %s", rec.Code, rec.Body)
	}
	if rec := postTestResults(t, f, "", tokenlessFields(), report(junitReport)); rec.Code != http.StatusConflict ||
		!strings.Contains(rec.Body.String(), `already uploaded tests for part \"default\"`) {
		t.Errorf("replayed test results: status = %d, body = %s", rec.Code, rec.Body)
	}
	// The fork's PR build is its branch's history, not the default branch's.
	if _, err := f.store.SlowestTests(t.Context(), f.repo.ID, "main", 1); err == nil {
		t.Error("a fork PR's test results showed on the default branch")
	}
	if snap, err := f.store.SlowestTests(t.Context(), f.repo.ID, "feature", 1); err != nil || snap.CommitSHA != "abc123" {
		t.Errorf("feature branch = %+v (%v), want abc123", snap, err)
	}
}

func TestTestResultsOIDC(t *testing.T) {
	f, is := newOIDCFixture(t)
	rec := postTestResults(t, f, "", map[string]string{
		"repo":       "acme/widgets",
		"commit":     "abc123",
		"branch":     "main",
		"oidc_token": is.mint(t, githubClaims("https://gocov.example")),
	}, report(junitReport))
	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body)
	}
}

// Like the upload, the endpoint is the CI's: sign-in does not wall it off.
func TestTestResultsBehindSignIn(t *testing.T) {
	f := newAuthFixture(t, &fakeProvider{identity: memberIdentity()}, nil)
	rec := postTestResults(t, f, "secret-token", map[string]string{"commit": "abc123"}, report(junitReport))
	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body)
	}
	if _, err := f.store.SlowestTests(t.Context(), f.repo.ID, "main", 1); err != nil {
		t.Errorf("stored nothing: %v", err)
	}
}

// A commit's test results take at most maxPartsPerCommit parts, as its
// coverage does; a part it has can always be uploaded again.
func TestTestResultsPartsCap(t *testing.T) {
	f := newFixture(t, nil)
	for i := range maxPartsPerCommit {
		run := &store.TestRun{RepoID: f.repo.ID, CommitSHA: "abc123", Branch: "main", Part: fmt.Sprintf("job-%d", i)}
		if err := f.store.ReplaceTestRun(t.Context(), run, []store.TestCase{{Name: "a", Outcome: store.TestPassed}}); err != nil {
			t.Fatal(err)
		}
	}
	fields := map[string]string{"repo": "acme/widgets", "commit": "abc123", "part": "job-50"}
	rec := postTestResults(t, f, "secret-token", fields, report(junitReport))
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "test results for 50 parts") {
		t.Errorf("a new part over the cap: status = %d, body = %s", rec.Code, rec.Body)
	}
	fields["part"] = "job-7"
	if rec := postTestResults(t, f, "secret-token", fields, report(junitReport)); rec.Code != http.StatusCreated {
		t.Errorf("re-uploading a part at the cap: status = %d, body = %s", rec.Code, rec.Body)
	}
	// Another commit starts from none.
	fields["commit"], fields["part"] = "def456", "job-50"
	if rec := postTestResults(t, f, "secret-token", fields, report(junitReport)); rec.Code != http.StatusCreated {
		t.Errorf("another commit: status = %d, body = %s", rec.Code, rec.Body)
	}
}

// A megabyte where the decoder repeats a report — the name of an element
// or an entity, the version or the encoding it declares — or in the name
// of a report that is refused, is answered in a body and logged in a line
// no longer than a short one gets. Both carried the megabyte, and the
// encoding twice: the reader passed the decoder's message on whole, and
// the file's name was the client's.
func TestTestResultsAnswersDoNotGrowWithTheReport(t *testing.T) {
	long := strings.Repeat("a", 1<<20)
	cut := strings.Repeat("a", maxFileNameLen)
	for _, lr := range []longRequest{
		{name: "an element's name", files: []postedFile{report("<testsuites><" + long + "></testsuites>")},
			msg: "junit.xml: invalid JUnit XML: XML syntax error on line 1: element "},
		{name: "an entity's name", files: []postedFile{report(`<testsuites a="&` + long + `;"/>`)},
			msg: "junit.xml: invalid JUnit XML: XML syntax error on line 1: invalid character entity "},
		{name: "the version", files: []postedFile{report(`<?xml version="` + long + `"?><testsuites/>`)},
			msg: "junit.xml: invalid JUnit XML: xml: unsupported version "},
		{name: "the encoding", files: []postedFile{report(`<?xml version="1.0" encoding="` + long + `"?><testsuites/>`)},
			msg: "junit.xml: invalid JUnit XML: xml: opening charset "},
		{name: "the name of a report that is not JUnit", files: []postedFile{{"reports", long, `<coverage line-rate="1"/>`}},
			msg: cut + ": not a JUnit XML report"},
		{name: "the name of a report that is not well-formed", files: []postedFile{{"reports", long, `<testsuite><testcase>`}},
			msg: cut + ": invalid JUnit XML: XML syntax error"},
		{name: "the name of a report and what it says", files: []postedFile{{"reports", long, "<testsuites></" + long + ">"}},
			msg: cut + ": invalid JUnit XML: XML syntax error on line 1: element "},
	} {
		t.Run(lr.name, func(t *testing.T) {
			lr.code = http.StatusUnprocessableEntity
			// The refusal is logged as it is answered.
			if log := lr.check(t, "/api/v1/test-results", postedFile{}); !strings.Contains(log, "test results failed") || !strings.Contains(log, lr.msg) {
				t.Errorf("log = %.300s, want the refusal in it", log)
			}
		})
	}
}
