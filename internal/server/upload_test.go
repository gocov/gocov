package server

import (
	"archive/zip"
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"net/url"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/gocov/gocov/internal/profile"
	"github.com/gocov/gocov/internal/store"
	"github.com/gocov/gocov/internal/text"
)

func TestUploadHappyPath(t *testing.T) {
	f := newFixture(t, map[string]string{"username": "u", "app_password": "p"})
	rec := doUpload(t, f, "secret-token", map[string]string{
		"repo":   "acme/widgets",
		"commit": "abc123def456",
		"branch": "main",
	}, testProfile)

	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body)
	}
	var resp uploadResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.TotalPct != 80 || resp.CoveredStmts != 8 || resp.TotalStmts != 10 {
		t.Errorf("totals = %.1f%% %d/%d, want 80%% 8/10", resp.TotalPct, resp.CoveredStmts, resp.TotalStmts)
	}
	if resp.DeltaPct != nil {
		t.Errorf("first upload should have no delta, got %v", *resp.DeltaPct)
	}
	if resp.BuildStatus != "posted" {
		t.Errorf("build_status = %q, want posted", resp.BuildStatus)
	}

	// Stored upload and per-file rows.
	u, err := f.store.Upload(t.Context(), resp.ID)
	if err != nil {
		t.Fatal(err)
	}
	if u.CommitSHA != "abc123def456" || u.Branch != "main" || u.Format != "go" {
		t.Errorf("stored upload = %+v", u)
	}
	if u.Part != "default" {
		t.Errorf("part = %q, want default (no explicit part)", u.Part)
	}
	files, err := f.store.UploadFiles(t.Context(), resp.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 2 {
		t.Fatalf("got %d files, want 2", len(files))
	}
	if files[0].Path != "example.com/m/a.go" || files[0].Pct != 75 {
		t.Errorf("file[0] = %s %.1f%%, want a.go 75%%", files[0].Path, files[0].Pct)
	}
	if len(files[0].Blocks) != 2 {
		t.Errorf("file[0] blocks = %d, want 2 (block data must be preserved)", len(files[0].Blocks))
	}

	// Raw profile persisted in the blobstore.
	raw, err := f.blobs.Get(t.Context(), u.RawBlobKey)
	if err != nil {
		t.Fatalf("raw blob: %v", err)
	}
	if string(raw) != testProfile {
		t.Error("raw blob does not match uploaded profile")
	}

	// Build status pushed to the forge.
	if len(f.forge.StatusCalls) != 1 {
		t.Fatalf("got %d status calls, want 1", len(f.forge.StatusCalls))
	}
	call := f.forge.StatusCalls[0]
	if call.RepoSlug != "acme/widgets" || call.CommitSHA != "abc123def456" {
		t.Errorf("status call = %+v", call)
	}
	if call.Status.Description != "coverage: 80.0%" {
		t.Errorf("description = %q, want %q", call.Status.Description, "coverage: 80.0%")
	}
	if !strings.HasPrefix(call.Status.URL, "https://gocov.example/uploads/") {
		t.Errorf("status URL = %q", call.Status.URL)
	}
}

func TestUploadDelta(t *testing.T) {
	f := newFixture(t, map[string]string{"username": "u", "app_password": "p"})
	// First upload: 80%.
	doUpload(t, f, "secret-token", map[string]string{"commit": "c1"}, testProfile)

	// Second upload: 100%.
	better := "mode: set\nexample.com/m/a.go:1.1,5.2 10 3\n"
	rec := doUpload(t, f, "secret-token", map[string]string{"commit": "c2"}, better)
	var resp uploadResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.DeltaPct == nil || *resp.DeltaPct != 20 {
		t.Fatalf("delta = %v, want +20", resp.DeltaPct)
	}
	last := f.forge.StatusCalls[len(f.forge.StatusCalls)-1]
	if last.Status.Description != "coverage: 100.0% (+20.0%)" {
		t.Errorf("description = %q", last.Status.Description)
	}
}

func TestUploadFeatureBranchDeltaAgainstDefault(t *testing.T) {
	f := newFixture(t, nil)
	doUpload(t, f, "secret-token", map[string]string{"commit": "c1", "branch": "main"}, testProfile)

	worse := "mode: set\nexample.com/m/a.go:1.1,5.2 2 1\nexample.com/m/a.go:6.1,7.2 2 0\n"
	rec := doUpload(t, f, "secret-token", map[string]string{"commit": "c2", "branch": "feature/x"}, worse)
	var resp uploadResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.DeltaPct == nil || *resp.DeltaPct != -30 {
		t.Fatalf("delta = %v, want -30 (50%% vs 80%% on main)", resp.DeltaPct)
	}
}

func TestUploadPartStored(t *testing.T) {
	f := newFixture(t, nil)
	rec := doUpload(t, f, "secret-token", map[string]string{
		"commit": "c1",
		"part":   "frontend",
	}, testProfile)
	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body)
	}
	var resp uploadResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	u, err := f.store.Upload(t.Context(), resp.ID)
	if err != nil {
		t.Fatal(err)
	}
	if u.Part != "frontend" {
		t.Errorf("part = %q, want frontend", u.Part)
	}

	// The server normalizes the part: "  Frontend  " trims and lowercases to
	// the same "frontend" bucket, so mixed-case callers don't split a commit.
	norm := doUpload(t, f, "secret-token", map[string]string{
		"commit": "c1",
		"part":   "  Frontend  ",
	}, testProfile)
	var nr uploadResponse
	if err := json.Unmarshal(norm.Body.Bytes(), &nr); err != nil {
		t.Fatal(err)
	}
	if nu, err := f.store.Upload(t.Context(), nr.ID); err != nil {
		t.Fatal(err)
	} else if nu.Part != "frontend" {
		t.Errorf("normalized part = %q, want frontend", nu.Part)
	}

	// Re-uploading the same part appends a fresh immutable row (uploads stay
	// append-only); the merge feature reads the latest row per part.
	rec = doUpload(t, f, "secret-token", map[string]string{
		"commit": "c1",
		"part":   "frontend",
	}, testProfile)
	if rec.Code != http.StatusCreated {
		t.Fatalf("re-upload status = %d, body = %s", rec.Code, rec.Body)
	}
	var resp2 uploadResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp2); err != nil {
		t.Fatal(err)
	}
	if resp2.ID == resp.ID {
		t.Errorf("re-upload reused id %d; uploads must stay append-only", resp.ID)
	}
}

// Parts covering disjoint files: backend is 8/8, frontend 0/2, so the
// merged commit is 8/10 = 80%.

func TestUploadPartsCap(t *testing.T) {
	f := newFixture(t, nil)
	for i := range maxPartsPerCommit {
		rec := doUpload(t, f, "secret-token", map[string]string{
			"commit": "c1", "part": fmt.Sprintf("p%d", i),
		}, testProfile)
		if rec.Code != http.StatusCreated {
			t.Fatalf("part %d: status %d, body %s", i, rec.Code, rec.Body)
		}
	}
	// A new part beyond the cap is rejected before any work.
	rec := doUpload(t, f, "secret-token", map[string]string{"commit": "c1", "part": "overflow"}, testProfile)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("part past the cap = %d, want 400", rec.Code)
	}
	// Re-uploading an existing part is still allowed — it replaces.
	rec = doUpload(t, f, "secret-token", map[string]string{"commit": "c1", "part": "p0"}, testProfile)
	if rec.Code != http.StatusCreated {
		t.Errorf("re-upload of an existing part = %d, want 201", rec.Code)
	}
	// A different commit is unaffected by another commit's part count.
	rec = doUpload(t, f, "secret-token", map[string]string{"commit": "c2", "part": "fresh"}, testProfile)
	if rec.Code != http.StatusCreated {
		t.Errorf("new commit part = %d, want 201", rec.Code)
	}
}

// The parts a repo carries forward count against the cap — the merge may
// take any of them — but uploading one of them adds nothing to it.
func TestUploadPartsCapCountsCarriedParts(t *testing.T) {
	f := newFixture(t, nil)
	f.repo.CarryforwardParts = []string{"carried-a", "carried-b"}
	if err := f.store.UpdateRepo(t.Context(), f.repo); err != nil {
		t.Fatal(err)
	}
	for i := range maxPartsPerCommit - 2 {
		rec := doUpload(t, f, "secret-token", map[string]string{"commit": "c1", "part": fmt.Sprintf("p%d", i)}, testProfile)
		if rec.Code != http.StatusCreated {
			t.Fatalf("part %d: status %d, body %s", i, rec.Code, rec.Body)
		}
	}
	if rec := doUpload(t, f, "secret-token", map[string]string{"commit": "c1", "part": "overflow"}, testProfile); rec.Code != http.StatusBadRequest {
		t.Errorf("own and carried parts at the cap: a new part = %d, want 400", rec.Code)
	}
	if rec := doUpload(t, f, "secret-token", map[string]string{"commit": "c1", "part": "carried-a"}, testProfile); rec.Code != http.StatusCreated {
		t.Errorf("a carried part uploaded at the cap = %d, want 201: it replaces its stand-in", rec.Code)
	}
}

func TestUploadAuth(t *testing.T) {
	f := newFixture(t, nil)
	tests := []struct {
		name  string
		token string
		want  int
	}{
		{"missing token", "", http.StatusUnauthorized},
		{"wrong token", "nope", http.StatusUnauthorized},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := doUpload(t, f, tt.token, map[string]string{"commit": "c"}, testProfile)
			if rec.Code != tt.want {
				t.Errorf("status = %d, want %d", rec.Code, tt.want)
			}
		})
	}

	t.Run("invalid token rejected before body parsing", func(t *testing.T) {
		// A garbage body with a bad token must yield 401, not 400: the
		// token check runs before the multipart parse.
		req := httptest.NewRequest(http.MethodPost, "/api/v1/upload", strings.NewReader("not multipart"))
		req.Header.Set("Content-Type", "multipart/form-data; boundary=xxx")
		req.Header.Set("Authorization", "Bearer nope")
		rec := httptest.NewRecorder()
		f.srv.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("status = %d, want 401 before parsing", rec.Code)
		}
	})
}

func TestUploadValidation(t *testing.T) {
	f := newFixture(t, nil)
	tests := []struct {
		name    string
		fields  map[string]string
		profile string
		want    int
	}{
		{"repo mismatch", map[string]string{"repo": "other/repo", "commit": "c"}, testProfile, http.StatusForbidden},
		{"missing commit", map[string]string{}, testProfile, http.StatusBadRequest},
		{"missing profile file", map[string]string{"commit": "c"}, "", http.StatusBadRequest},
		{"unknown format", map[string]string{"commit": "c", "format": "teamcity"}, testProfile, http.StatusBadRequest},
		{"malformed profile", map[string]string{"commit": "c"}, "not a profile", http.StatusUnprocessableEntity},
		{"part with slash", map[string]string{"commit": "c", "part": "back/end"}, testProfile, http.StatusBadRequest},
		{"part leading dash", map[string]string{"commit": "c", "part": "-backend"}, testProfile, http.StatusBadRequest},
		{"part with space inside", map[string]string{"commit": "c", "part": "back end"}, testProfile, http.StatusBadRequest},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := doUpload(t, f, "secret-token", tt.fields, tt.profile)
			if rec.Code != tt.want {
				t.Errorf("status = %d, want %d; body = %s", rec.Code, tt.want, rec.Body)
			}
		})
	}
}

func TestUploadLCOV(t *testing.T) {
	f := newFixture(t, map[string]string{"username": "u", "app_password": "p"})
	// PR diff touches src/app.js lines 2 (covered) and 5 (uncovered).
	f.forge.DiffText = `diff --git a/src/app.js b/src/app.js
--- a/src/app.js
+++ b/src/app.js
@@ -1,5 +1,5 @@
 ctx
-old
+added 2
 ctx
 ctx
-old
+added 5
`
	lcov := `SF:src/app.js
DA:1,1
DA:2,1
DA:3,2
DA:5,0
end_of_record
SF:src/util.js
DA:1,0
end_of_record
`
	// No format field: the server must sniff LCOV from the content.
	rec := doUpload(t, f, "secret-token", map[string]string{
		"commit": "jsc1", "branch": "main", "pr_id": "9",
	}, lcov)
	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body)
	}
	var resp uploadResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	// 3 of 5 lines covered across both files.
	if resp.TotalPct != 60 || resp.CoveredStmts != 3 || resp.TotalStmts != 5 {
		t.Errorf("totals = %.1f%% %d/%d, want 60%% 3/5", resp.TotalPct, resp.CoveredStmts, resp.TotalStmts)
	}
	// Diff coverage: line 2 covered, line 5 uncovered -> 1/2. Exact path
	// match, no path_prefix needed for repo-relative lcov paths.
	if resp.DiffStatus != "computed" || resp.DiffTotalLines == nil || *resp.DiffTotalLines != 2 ||
		*resp.DiffCoveredLines != 1 {
		t.Errorf("diff = %v/%v (%s), want 1/2 computed; body = %s",
			resp.DiffCoveredLines, resp.DiffTotalLines, resp.DiffStatus, rec.Body)
	}
	// The sniffed format is what gets stored.
	u, err := f.store.Upload(t.Context(), resp.ID)
	if err != nil {
		t.Fatal(err)
	}
	if u.Format != "lcov" {
		t.Errorf("stored format = %q, want lcov (sniffed)", u.Format)
	}
}

func TestUploadJaCoCo(t *testing.T) {
	f := newFixture(t, map[string]string{"username": "u", "app_password": "p"})
	// PR touches Foo.java under its source root: line 11 covered, 13 not.
	f.forge.DiffText = `diff --git a/src/main/java/com/example/app/Foo.java b/src/main/java/com/example/app/Foo.java
--- a/src/main/java/com/example/app/Foo.java
+++ b/src/main/java/com/example/app/Foo.java
@@ -10,4 +10,4 @@
 ctx
-old
+added 11
 ctx
-old
+added 13
`
	jacoco := `<?xml version="1.0" encoding="UTF-8"?>
<report name="app">
  <package name="com/example/app">
    <sourcefile name="Foo.java">
      <line nr="10" mi="0" ci="4"/>
      <line nr="11" mi="0" ci="4"/>
      <line nr="13" mi="2" ci="0"/>
    </sourcefile>
  </package>
</report>
`
	// No format field: sniffed from the XML content.
	rec := doUpload(t, f, "secret-token", map[string]string{
		"commit": "javac1", "branch": "main", "pr_id": "3",
	}, jacoco)
	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body)
	}
	var resp uploadResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.TotalPct != float64(2)/float64(3)*100 || resp.CoveredStmts != 2 || resp.TotalStmts != 3 {
		t.Errorf("totals = %v%% %d/%d, want 2/3", resp.TotalPct, resp.CoveredStmts, resp.TotalStmts)
	}
	// Reverse suffix matching bridges src/main/java: 1/2 changed lines.
	if resp.DiffStatus != "computed" || resp.DiffTotalLines == nil || *resp.DiffTotalLines != 2 ||
		*resp.DiffCoveredLines != 1 {
		t.Errorf("diff = %v/%v (%s), want 1/2 computed; body = %s",
			resp.DiffCoveredLines, resp.DiffTotalLines, resp.DiffStatus, rec.Body)
	}
	u, err := f.store.Upload(t.Context(), resp.ID)
	if err != nil {
		t.Fatal(err)
	}
	if u.Format != "jacoco" {
		t.Errorf("stored format = %q, want jacoco (sniffed)", u.Format)
	}
}

func TestUploadCobertura(t *testing.T) {
	f := newFixture(t, map[string]string{"username": "u", "app_password": "p"})
	// PR touches myapp/app.py: line 2 covered, line 6 not.
	f.forge.DiffText = `diff --git a/myapp/app.py b/myapp/app.py
--- a/myapp/app.py
+++ b/myapp/app.py
@@ -1,6 +1,6 @@
 ctx
-old
+added 2
 ctx
 ctx
 ctx
-old
+added 6
`
	cobertura := `<?xml version="1.0" ?>
<coverage lines-valid="4" lines-covered="3" line-rate="0.75">
  <packages><package name="myapp"><classes>
    <class name="app.py" filename="myapp/app.py">
      <lines>
        <line number="1" hits="1"/>
        <line number="2" hits="4"/>
        <line number="3" hits="4"/>
        <line number="6" hits="0"/>
      </lines>
    </class>
  </classes></package></packages>
</coverage>
`
	// No format field: sniffed from the XML content.
	rec := doUpload(t, f, "secret-token", map[string]string{
		"commit": "pyc1", "branch": "main", "pr_id": "5",
	}, cobertura)
	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body)
	}
	var resp uploadResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.TotalPct != 75 || resp.CoveredStmts != 3 || resp.TotalStmts != 4 {
		t.Errorf("totals = %v%% %d/%d, want 75%% 3/4", resp.TotalPct, resp.CoveredStmts, resp.TotalStmts)
	}
	// Repo-relative cobertura paths match the diff exactly: 1/2.
	if resp.DiffStatus != "computed" || resp.DiffTotalLines == nil || *resp.DiffTotalLines != 2 ||
		*resp.DiffCoveredLines != 1 {
		t.Errorf("diff = %v/%v (%s), want 1/2 computed; body = %s",
			resp.DiffCoveredLines, resp.DiffTotalLines, resp.DiffStatus, rec.Body)
	}
	u, err := f.store.Upload(t.Context(), resp.ID)
	if err != nil {
		t.Fatal(err)
	}
	if u.Format != "cobertura" {
		t.Errorf("stored format = %q, want cobertura (sniffed)", u.Format)
	}
}

func TestUploadClover(t *testing.T) {
	f := newFixture(t, map[string]string{"username": "u", "app_password": "p"})
	// PR touches src/Greeter.php: line 11 covered, line 14 not.
	f.forge.DiffText = `diff --git a/src/Greeter.php b/src/Greeter.php
--- a/src/Greeter.php
+++ b/src/Greeter.php
@@ -10,5 +10,5 @@
 ctx
-old
+added 11
 ctx
 ctx
-old
+added 14
`
	// PHPUnit-style clover: no clover attribute, so detection must key off
	// the <project> element under the ambiguous <coverage> root.
	clover := `<?xml version="1.0" encoding="UTF-8"?>
<coverage generated="1700000000">
  <project timestamp="1700000000">
    <file name="src/Greeter.php">
      <line num="8" type="method" name="greet" count="3"/>
      <line num="10" type="stmt" count="3"/>
      <line num="11" type="stmt" count="3"/>
      <line num="14" type="stmt" count="0"/>
    </file>
  </project>
</coverage>
`
	rec := doUpload(t, f, "secret-token", map[string]string{
		"commit": "phpc1", "branch": "main", "pr_id": "7",
	}, clover)
	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body)
	}
	var resp uploadResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	// Method line 8 does not count: 2 of 3 statements covered.
	if resp.CoveredStmts != 2 || resp.TotalStmts != 3 {
		t.Errorf("totals = %d/%d, want 2/3", resp.CoveredStmts, resp.TotalStmts)
	}
	if resp.DiffStatus != "computed" || resp.DiffTotalLines == nil || *resp.DiffTotalLines != 2 ||
		*resp.DiffCoveredLines != 1 {
		t.Errorf("diff = %v/%v (%s), want 1/2 computed; body = %s",
			resp.DiffCoveredLines, resp.DiffTotalLines, resp.DiffStatus, rec.Body)
	}
	u, err := f.store.Upload(t.Context(), resp.ID)
	if err != nil {
		t.Fatal(err)
	}
	if u.Format != "clover" {
		t.Errorf("stored format = %q, want clover (sniffed)", u.Format)
	}
}

func TestUploadSimpleCov(t *testing.T) {
	f := newFixture(t, map[string]string{"username": "u", "app_password": "p"})
	// PR touches lib/greeter.rb: line 2 covered, line 5 not.
	f.forge.DiffText = `diff --git a/lib/greeter.rb b/lib/greeter.rb
--- a/lib/greeter.rb
+++ b/lib/greeter.rb
@@ -1,5 +1,5 @@
 ctx
-old
+added 2
 ctx
 ctx
-old
+added 5
`
	simplecov := `{
  "RSpec": {
    "coverage": {
      "lib/greeter.rb": {
        "lines": [1, 5, 5, null, 0]
      }
    },
    "timestamp": 1700000000
  }
}
`
	rec := doUpload(t, f, "secret-token", map[string]string{
		"commit": "rbc1", "branch": "main", "pr_id": "8",
	}, simplecov)
	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body)
	}
	var resp uploadResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	// Null line 4 is not executable: 3 of 4 lines covered.
	if resp.TotalPct != 75 || resp.CoveredStmts != 3 || resp.TotalStmts != 4 {
		t.Errorf("totals = %v%% %d/%d, want 75%% 3/4", resp.TotalPct, resp.CoveredStmts, resp.TotalStmts)
	}
	if resp.DiffStatus != "computed" || resp.DiffTotalLines == nil || *resp.DiffTotalLines != 2 ||
		*resp.DiffCoveredLines != 1 {
		t.Errorf("diff = %v/%v (%s), want 1/2 computed; body = %s",
			resp.DiffCoveredLines, resp.DiffTotalLines, resp.DiffStatus, rec.Body)
	}
	u, err := f.store.Upload(t.Context(), resp.ID)
	if err != nil {
		t.Fatal(err)
	}
	if u.Format != "simplecov" {
		t.Errorf("stored format = %q, want simplecov (sniffed)", u.Format)
	}
}

const testPRDiff = `diff --git a/m/a.go b/m/a.go
--- a/m/a.go
+++ b/m/a.go
@@ -1,3 +1,5 @@
 ctx
+added 2
+added 3
 ctx
 ctx
@@ -7,2 +8,3 @@
 ctx
+added line 9
 ctx
diff --git a/m/untested.go b/m/untested.go
--- /dev/null
+++ b/m/untested.go
@@ -0,0 +1,2 @@
+l1
+l2
diff --git a/m/a_test.go b/m/a_test.go
--- /dev/null
+++ b/m/a_test.go
@@ -0,0 +1,1 @@
+package m
diff --git a/README.md b/README.md
--- a/README.md
+++ b/README.md
@@ -1 +1,2 @@
 x
+docs
`

func TestUploadDiffCoverage(t *testing.T) {
	f := newFixture(t, map[string]string{"username": "u", "app_password": "p"})
	f.forge.DiffText = testPRDiff

	rec := doUpload(t, f, "secret-token", map[string]string{
		"commit": "prcommit1", "branch": "feature/x", "pr_id": "42",
	}, testProfile)
	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body)
	}
	var resp uploadResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}

	if resp.DiffStatus != "computed" {
		t.Fatalf("diff_status = %q, body = %s", resp.DiffStatus, rec.Body)
	}
	// a.go: lines 2,3 covered; line 9 ("added 8 wait no" lands on line 9,
	// inside the uncovered 7-9 block). untested.go has no profile entry.
	if resp.DiffTotalLines == nil || *resp.DiffTotalLines != 3 ||
		resp.DiffCoveredLines == nil || *resp.DiffCoveredLines != 2 {
		t.Fatalf("diff lines = %v/%v, want 2/3; body = %s",
			resp.DiffCoveredLines, resp.DiffTotalLines, rec.Body)
	}
	if resp.PRComment != "posted" {
		t.Errorf("pr_comment = %q", resp.PRComment)
	}

	// The diff was requested for the right PR.
	if len(f.forge.DiffCalls) != 1 || f.forge.DiffCalls[0].PRID != "42" {
		t.Errorf("diff calls = %+v", f.forge.DiffCalls)
	}

	// Stored upload round-trips the result.
	u, err := f.store.Upload(t.Context(), resp.ID)
	if err != nil {
		t.Fatal(err)
	}
	if u.DiffCoverage == nil || u.DiffCoverage.TotalLines != 3 {
		t.Fatalf("stored diff coverage = %+v", u.DiffCoverage)
	}
	if len(u.DiffCoverage.UnmatchedFiles) != 1 || u.DiffCoverage.UnmatchedFiles[0] != "m/untested.go" {
		t.Errorf("unmatched = %v, want [m/untested.go] (README.md and m/a_test.go filtered out)",
			u.DiffCoverage.UnmatchedFiles)
	}

	// PR comment content.
	if len(f.forge.CommentCalls) != 1 {
		t.Fatalf("comment calls = %d, want 1", len(f.forge.CommentCalls))
	}
	body := f.forge.CommentCalls[0].Body
	for _, want := range []string{
		"66.7%",         // diff pct 2/3
		"2/3",           // covered/total
		"m/a.go",        // uncovered file listed
		"m/untested.go", // unmatched file listed
		"/uploads/",     // report link
		"80.0%",         // total coverage
	} {
		if !strings.Contains(body, want) {
			t.Errorf("comment missing %q:\n%s", want, body)
		}
	}
	if f.forge.CommentCalls[0].PRID != "42" {
		t.Errorf("comment PR = %q", f.forge.CommentCalls[0].PRID)
	}
}

//go:fix inline

func TestUploadDiffCoverageErrorPaths(t *testing.T) {
	t.Run("no credentials", func(t *testing.T) {
		f := newFixture(t, nil)
		rec := doUpload(t, f, "secret-token", map[string]string{"commit": "c", "pr_id": "1"}, testProfile)
		var resp uploadResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		if rec.Code != http.StatusCreated || !strings.HasPrefix(resp.DiffStatus, "skipped") {
			t.Errorf("code=%d diff_status=%q", rec.Code, resp.DiffStatus)
		}
		if resp.PRComment != "skipped" {
			t.Errorf("pr_comment = %q", resp.PRComment)
		}
	})

	t.Run("forge diff not implemented", func(t *testing.T) {
		f := newFixture(t, map[string]string{"username": "u", "app_password": "p"})
		// fake forge with empty DiffText returns ErrNotImplemented
		rec := doUpload(t, f, "secret-token", map[string]string{"commit": "c", "pr_id": "1"}, testProfile)
		var resp uploadResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		if rec.Code != http.StatusCreated || resp.DiffStatus != "skipped: diff not supported by forge" {
			t.Errorf("code=%d diff_status=%q", rec.Code, resp.DiffStatus)
		}
		// Comment still posted with total coverage only.
		if resp.PRComment != "posted" {
			t.Errorf("pr_comment = %q", resp.PRComment)
		}
	})

	t.Run("diff fetch error does not fail upload", func(t *testing.T) {
		f := newFixture(t, map[string]string{"username": "u", "app_password": "p"})
		f.forge.DiffErr = errFake
		rec := doUpload(t, f, "secret-token", map[string]string{"commit": "c", "pr_id": "1"}, testProfile)
		var resp uploadResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		if rec.Code != http.StatusCreated || !strings.HasPrefix(resp.DiffStatus, "error:") {
			t.Errorf("code=%d diff_status=%q", rec.Code, resp.DiffStatus)
		}
	})

	t.Run("non-PR upload has no diff fields", func(t *testing.T) {
		f := newFixture(t, map[string]string{"username": "u", "app_password": "p"})
		f.forge.DiffText = testPRDiff
		rec := doUpload(t, f, "secret-token", map[string]string{"commit": "c"}, testProfile)
		var resp uploadResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		if resp.DiffStatus != "" || resp.DiffPct != nil || resp.PRComment != "" {
			t.Errorf("non-PR upload leaked diff fields: %s", rec.Body)
		}
		if len(f.forge.DiffCalls) != 0 {
			t.Errorf("diff fetched for non-PR upload")
		}
	})
}

func TestBuildUploadMeta(t *testing.T) {
	r := httptest.NewRequest(http.MethodPost, "/api/v1/upload", nil)
	r.Form = url.Values{
		"uploader":       {"gocov v1.0.0"},
		"uploader_kind":  {"action"},
		"ci_provider":    {"GitHub"},
		"ci_run_url":     {"https://github.com/acme/widgets/actions/runs/9"},
		"commit_message": {"Fix the thing\n\nlong body dropped"},
		"commit_author":  {"  Ada  "},
	}
	m := buildUploadMeta(r, []string{"coverage.out"}, 2048, 1500*time.Millisecond)
	if m.ProfileName != "coverage.out" || m.ProfileBytes != 2048 || m.ProcessMillis != 1500 {
		t.Errorf("server-measured fields wrong: %+v", m)
	}
	if m.CommitMessage != "Fix the thing" || m.CommitAuthor != "Ada" {
		t.Errorf("commit fields not normalized: %+v", m)
	}
	if m.UploaderKind != "action" || m.CIProvider != "github" || m.CIRunURL == "" {
		t.Errorf("ci fields wrong: %+v", m)
	}

	// CircleCI is not a forge, but it is a CI service the CLI names.
	r.Form.Set("ci_provider", "circleci")
	r.Form.Set("ci_run_url", "https://circleci.com/gh/acme/widgets/9")
	if m := buildUploadMeta(r, []string{"coverage.out"}, 1, 0); m.CIProvider != "circleci" || m.CIRunURL == "" {
		t.Errorf("circleci fields wrong: %+v", m)
	}
}

func TestBuildUploadMetaRejectsBadInput(t *testing.T) {
	r := httptest.NewRequest(http.MethodPost, "/api/v1/upload", nil)
	r.Form = url.Values{
		"uploader_kind": {"hacker"},
		"ci_provider":   {"evil"},
		"ci_run_url":    {"javascript:alert(1)"},
	}
	m := buildUploadMeta(r, nil, 0, 0)
	if m.UploaderKind != "" {
		t.Errorf("unknown uploader_kind kept: %q", m.UploaderKind)
	}
	if m.CIProvider != "" {
		t.Errorf("unknown ci_provider kept: %q", m.CIProvider)
	}
	if m.CIRunURL != "" {
		t.Errorf("non-http ci_run_url kept: %q", m.CIRunURL)
	}
}

// The repo's ignore patterns and the request's own `ignore` fields both
// trim the report before it is measured; a bad pattern is refused up front.
func TestUploadIgnorePatterns(t *testing.T) {
	f := newFixture(t, nil)
	ctx := t.Context()
	f.repo.IgnorePaths = []string{"**/b.go"}
	if err := f.store.UpdateRepo(ctx, f.repo); err != nil {
		t.Fatal(err)
	}

	// testProfile: a.go 6/8, b.go 2/2. The repo pattern drops b.go.
	rec := doUpload(t, f, "secret-token", map[string]string{"commit": "c1"}, testProfile)
	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body)
	}
	var resp uploadResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.IgnoredFiles != 1 || resp.TotalStmts != 8 || resp.TotalPct != 75 {
		t.Errorf("repo pattern: %+v, want 1 ignored and 6/8 = 75%%", resp)
	}
	if files, _ := f.store.UploadFiles(ctx, resp.ID); len(files) != 1 || files[0].Path != "example.com/m/a.go" {
		t.Errorf("stored files = %+v, want a.go alone", files)
	}

	// The request adds its own, matched through the path prefix, and the
	// upload page says how many files went.
	f.repo.IgnorePaths = nil
	if err := f.store.UpdateRepo(ctx, f.repo); err != nil {
		t.Fatal(err)
	}
	rec = doUpload(t, f, "secret-token", map[string]string{
		"commit": "c2", "path_prefix": "example.com", "ignore": "m/b.go, nothing/**",
	}, testProfile)
	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body)
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.IgnoredFiles != 1 || resp.TotalPct != 75 {
		t.Errorf("request pattern: %+v, want 1 ignored and 75%%", resp)
	}
	got := decodeJSON[uploadPageDTO](t, get(f, fmt.Sprintf("/api/ui/uploads/%d", resp.ID)))
	if got.Provenance.IgnoredFiles != 1 {
		t.Errorf("upload provenance ignored = %d, want the one ignored file", got.Provenance.IgnoredFiles)
	}

	// Patterns that leave nothing to measure are refused, not landed as 0%.
	rec = doUpload(t, f, "secret-token", map[string]string{"commit": "c3", "ignore": "**"}, testProfile)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "matched every file") {
		t.Errorf("all ignored: status = %d, body = %s", rec.Code, rec.Body)
	}

	// Malformed and oversized pattern lists are 400s with the reason.
	rec = doUpload(t, f, "secret-token", map[string]string{"commit": "c3", "ignore": "src/["}, testProfile)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "ignore pattern") {
		t.Errorf("bad pattern: status = %d, body = %s", rec.Code, rec.Body)
	}
	rec = doUpload(t, f, "secret-token", map[string]string{
		"commit": "c3", "ignore": strings.Repeat("x,", 101),
	}, testProfile)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "too many ignore patterns") {
		t.Errorf("too many patterns: status = %d, body = %s", rec.Code, rec.Body)
	}
}

// A changed file that the ignore patterns dropped must not resurface as
// "changed but no coverage data": it neither counts for nor against the PR.
func TestUploadIgnoredFilesLeaveDiffCoverage(t *testing.T) {
	f := newFixture(t, map[string]string{"username": "u", "app_password": "p"})
	ctx := t.Context()
	f.repo.IgnorePaths = []string{"**/b.go", "**/untested.go"}
	if err := f.store.UpdateRepo(ctx, f.repo); err != nil {
		t.Fatal(err)
	}
	// The PR touches a.go (covered line 2), b.go (ignored, in the profile)
	// and untested.go (ignored, never in the profile).
	f.forge.DiffText = `diff --git a/m/a.go b/m/a.go
--- a/m/a.go
+++ b/m/a.go
@@ -1,3 +1,3 @@
 ctx
-old
+added 2
 ctx
diff --git a/m/b.go b/m/b.go
--- a/m/b.go
+++ b/m/b.go
@@ -1,2 +1,2 @@
-old
+added 1
 ctx
diff --git a/m/untested.go b/m/untested.go
--- a/m/untested.go
+++ b/m/untested.go
@@ -1,1 +1,1 @@
-old
+added 1
`
	rec := doUpload(t, f, "secret-token", map[string]string{
		"commit": "c1", "pr_id": "42", "path_prefix": "example.com",
	}, testProfile)
	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body)
	}
	var resp uploadResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.IgnoredFiles != 1 {
		t.Errorf("ignored_files = %d, want 1 (b.go)", resp.IgnoredFiles)
	}
	if resp.DiffTotalLines == nil || *resp.DiffTotalLines != 1 || resp.DiffCoveredLines == nil || *resp.DiffCoveredLines != 1 {
		t.Fatalf("diff lines = %v/%v, want 1/1 (a.go only); body = %s", resp.DiffCoveredLines, resp.DiffTotalLines, rec.Body)
	}
	u, err := f.store.Upload(ctx, resp.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(u.DiffCoverage.UnmatchedFiles) != 0 {
		t.Errorf("unmatched = %v, want none: ignored files must not be flagged as untested", u.DiffCoverage.UnmatchedFiles)
	}
}

// Clover and SimpleCov reports flag only changed source files as untested,
// and download under their conventional names.
func TestCloverAndSimpleCovSourcesAndDownloads(t *testing.T) {
	for _, tc := range []struct {
		format, profile, untested, filename string
	}{
		{"clover", `<?xml version="1.0"?><coverage generated="1" clover="3"><project>
<file name="src/A.php"><line num="1" type="stmt" count="1"/><line num="2" type="stmt" count="0"/></file>
</project></coverage>`, "src/Untested.php", "clover.xml"},
		{"simplecov", `{"RSpec":{"coverage":{"lib/a.rb":{"lines":[1,null,0]}},"timestamp":1}}`,
			"lib/untested.rb", "resultset.json"},
	} {
		t.Run(tc.format, func(t *testing.T) {
			f := newFixture(t, map[string]string{"username": "u", "app_password": "p"})
			f.forge.DiffText = "diff --git a/" + tc.untested + " b/" + tc.untested + "\n--- /dev/null\n+++ b/" + tc.untested +
				"\n@@ -0,0 +1,1 @@\n+x\ndiff --git a/README.md b/README.md\n--- a/README.md\n+++ b/README.md\n@@ -1 +1,2 @@\n x\n+docs\n"
			rec := doUpload(t, f, "secret-token", map[string]string{"commit": "c1", "branch": "feat", "pr_id": "1"}, tc.profile)
			if rec.Code != http.StatusCreated {
				t.Fatalf("upload: %d %s", rec.Code, rec.Body)
			}
			u, err := f.store.Upload(t.Context(), 1)
			if err != nil {
				t.Fatal(err)
			}
			if u.Format != tc.format {
				t.Fatalf("detected format %q, want %q", u.Format, tc.format)
			}
			if u.DiffCoverage == nil || !slices.Equal(u.DiffCoverage.UnmatchedFiles, []string{tc.untested}) {
				t.Errorf("unmatched = %+v, want only %s (README.md is not source)", u.DiffCoverage, tc.untested)
			}
			if cd := get(f, "/uploads/1/profile").Header().Get("Content-Disposition"); !strings.Contains(cd, "-"+tc.filename) {
				t.Errorf("content-disposition = %q, want the %s name", cd, tc.filename)
			}
		})
	}
}

// Uploads without a bearer token are read before they can be refused, so
// how many may be reading at once is bounded: past the bound they get a
// 503 to retry, while bearer-token uploads, refused before their body is
// read, are unaffected.
func TestUploadWithoutBearerTokenIsBounded(t *testing.T) {
	f := newFixture(t, nil)
	for range cap(f.srv.preAuthUploads) {
		f.srv.preAuthUploads <- struct{}{}
	}
	fields := map[string]string{"repo": "acme/widgets", "commit": "c1"}
	rec := doUpload(t, f, "", fields, testProfile)
	if rec.Code != http.StatusServiceUnavailable || rec.Header().Get("Retry-After") == "" {
		t.Fatalf("anonymous upload past the bound: status = %d, Retry-After = %q, body = %s", rec.Code, rec.Header().Get("Retry-After"), rec.Body)
	}
	if rec := doUpload(t, f, "secret-token", fields, testProfile); rec.Code != http.StatusCreated {
		t.Fatalf("bearer upload while the bound is reached: status = %d, body = %s", rec.Code, rec.Body)
	}
	for range cap(f.srv.preAuthUploads) {
		<-f.srv.preAuthUploads
	}
	if rec := doUpload(t, f, "", fields, testProfile); rec.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous upload with a free slot: status = %d, want 401 for the missing credential; body = %s", rec.Code, rec.Body)
	}
	if n := len(f.srv.preAuthUploads); n != 0 {
		t.Errorf("%d pre-auth slots still held after the requests ended", n)
	}
}

// An anonymous upload's body is parsed before its credential is checked;
// it must not be held in memory meanwhile, or a few clients streaming
// large bodies could exhaust the server before being refused.
func TestAnonymousUploadBodyIsNotHeldInMemory(t *testing.T) {
	f := newFixture(t, nil)
	const size = 16 << 20
	pr, pw := io.Pipe()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/upload", pr)
	req.Header.Set("Content-Type", "multipart/form-data; boundary=XB")
	rec := httptest.NewRecorder()
	done := make(chan struct{})
	go func() { f.srv.ServeHTTP(rec, req); close(done) }()

	var before, held runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	if _, err := io.WriteString(pw, "--XB\r\nContent-Disposition: form-data; name=\"profile\"; filename=\"c.out\"\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	chunk := bytes.Repeat([]byte("a"), 1<<20)
	for range size >> 20 {
		if _, err := pw.Write(chunk); err != nil {
			t.Fatal(err)
		}
	}
	runtime.GC()
	runtime.ReadMemStats(&held)
	if _, err := io.WriteString(pw, "\r\n--XB--\r\n"); err != nil {
		t.Fatal(err)
	}
	pw.Close()
	<-done
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401; body = %s", rec.Code, rec.Body)
	}
	if grew := int64(held.HeapInuse) - int64(before.HeapInuse); grew > size/4 {
		t.Errorf("heap grew by %d MiB while a %d MiB anonymous body was read; it should spill to disk", grew>>20, size>>20)
	}
}

// Coverage files for the uploads that carry several: each is a whole Go
// profile on its own.
const (
	// a.go, 4 of 4 statements.
	profileA = "mode: set\nexample.com/m/a.go:1.1,5.2 4 1\n"
	// b.go, 0 of 4 statements.
	profileB = "mode: set\nexample.com/m/b.go:1.1,5.2 4 0\n"
	// a.go again, from another suite: the block profileA covers, not run
	// here, and a second block that is.
	profileA2 = "mode: set\nexample.com/m/a.go:1.1,5.2 4 0\nexample.com/m/a.go:7.1,9.2 2 1\n"
	lcovA     = "TN:\nSF:src/a.js\nDA:1,1\nDA:2,0\nend_of_record\n"
)

// zipEntries reads an archive into name → content, failing on a repeat.
func zipEntries(t *testing.T, data []byte) map[string]string {
	t.Helper()
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatalf("the stored blob is not a zip: %v", err)
	}
	entries := map[string]string{}
	for _, zf := range zr.File {
		rc, err := zf.Open()
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(rc)
		rc.Close()
		if err != nil {
			t.Fatal(err)
		}
		if _, dup := entries[zf.Name]; dup {
			t.Fatalf("archive holds %s twice", zf.Name)
		}
		entries[zf.Name] = string(body)
	}
	return entries
}

// Several coverage files in one upload are one report: merged before
// anything measures them, stored as one upload of one part, so none
// replaces another the way separate uploads of a part do.
func TestUploadSeveralFilesMergeIntoOneReport(t *testing.T) {
	f := newFixture(t, nil)
	ctx := t.Context()
	rec := doUploadFiles(t, f, "secret-token", map[string]string{"commit": "c1", "branch": "main"},
		postedFile{"profiles", "a.out", profileA},
		postedFile{"profiles", "b.out", profileB},
		postedFile{"profiles", "a2.out", profileA2})
	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body)
	}
	resp := decodeJSON[uploadResponse](t, rec)
	// a.go: both blocks covered by one file or the other, 6 of 6; b.go 0 of 4.
	if resp.Files != 3 || resp.CoveredStmts != 6 || resp.TotalStmts != 10 || resp.TotalPct != 60 {
		t.Errorf("response = %d files, %d/%d (%.1f%%), want 3 files, 6/10 (60%%)", resp.Files, resp.CoveredStmts, resp.TotalStmts, resp.TotalPct)
	}

	uploads, err := f.store.ListUploads(ctx, f.repo.ID, 0, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(uploads) != 1 {
		t.Fatalf("stored %d uploads, want the one", len(uploads))
	}
	u := uploads[0]
	if u.Format != "go" || u.CoveredStmts != 6 || u.TotalStmts != 10 {
		t.Errorf("upload = %s %d/%d, want go 6/10", u.Format, u.CoveredStmts, u.TotalStmts)
	}
	wantBytes := int64(len(profileA) + len(profileB) + len(profileA2))
	if u.Meta.ProfileCount != 3 || u.Meta.ProfileName != "3 files: a.out, b.out, a2.out" || u.Meta.ProfileBytes != wantBytes {
		t.Errorf("provenance = %d files, %q, %d bytes; want 3, the three names, %d", u.Meta.ProfileCount, u.Meta.ProfileName, u.Meta.ProfileBytes, wantBytes)
	}
	files, err := f.store.UploadFiles(ctx, u.ID)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string][2]int64{}
	for _, file := range files {
		got[file.Path] = [2]int64{file.CoveredStmts, file.TotalStmts}
	}
	if len(got) != 2 || got["example.com/m/a.go"] != [2]int64{6, 6} || got["example.com/m/b.go"] != [2]int64{0, 4} {
		t.Errorf("files = %v, want a.go 6/6 and b.go 0/4", got)
	}
	if cr, err := f.store.CommitReport(ctx, f.repo.ID, "c1"); err != nil || cr.PartCount != 1 || cr.CoveredStmts != 6 || cr.TotalStmts != 10 {
		t.Errorf("commit report = %+v (%v), want 1 part 6/10", cr, err)
	}

	// What is kept of them is an archive, and the download serves it as one.
	raw, err := f.blobs.Get(ctx, u.RawBlobKey)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"a.out": profileA, "b.out": profileB, "a2.out": profileA2}
	if entries := zipEntries(t, raw); fmt.Sprint(entries) != fmt.Sprint(want) {
		t.Errorf("archive = %v, want the three files as posted", entries)
	}
	dl := get(f, fmt.Sprintf("/uploads/%d/profile", u.ID))
	if dl.Code != http.StatusOK || dl.Header().Get("Content-Type") != "application/zip" ||
		!strings.Contains(dl.Header().Get("Content-Disposition"), "c1-profiles.zip") {
		t.Errorf("download = %d %q %q, want a zip named for the commit", dl.Code, dl.Header().Get("Content-Type"), dl.Header().Get("Content-Disposition"))
	}
	if len(zipEntries(t, dl.Body.Bytes())) != 3 {
		t.Error("the download is not the archive of the three files")
	}

	// The step run again replaces all of it, as one upload of the part.
	rec = doUploadFiles(t, f, "secret-token", map[string]string{"commit": "c1", "branch": "main"},
		postedFile{"profiles", "a.out", profileA}, postedFile{"profiles", "b.out", profileB})
	if resp := decodeJSON[uploadResponse](t, rec); rec.Code != http.StatusCreated || resp.Files != 2 || resp.CoveredStmts != 4 || resp.TotalStmts != 8 {
		t.Errorf("retry = %d, %d files, %d/%d; want 201, 2 files, 4/8", rec.Code, resp.Files, resp.CoveredStmts, resp.TotalStmts)
	}
}

// One file is the upload it always was: the profile field, the profile
// kept as posted, and no count in the response.
func TestUploadOneFileIsUnchanged(t *testing.T) {
	f := newFixture(t, nil)
	rec := doUploadFiles(t, f, "secret-token", map[string]string{"commit": "c1"}, postedFile{"profile", "ci/coverage.out", profileA})
	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body)
	}
	if strings.Contains(rec.Body.String(), `"files"`) {
		t.Errorf("a single file's response carries a files count: %s", rec.Body)
	}
	u, err := f.store.Upload(t.Context(), decodeJSON[uploadResponse](t, rec).ID)
	if err != nil {
		t.Fatal(err)
	}
	if u.Meta.ProfileCount != 0 || u.Meta.ProfileName != "coverage.out" || u.Meta.ProfileBytes != int64(len(profileA)) {
		t.Errorf("provenance = %+v, want the one file's name and size", u.Meta)
	}
	if raw, err := f.blobs.Get(t.Context(), u.RawBlobKey); err != nil || string(raw) != profileA {
		t.Errorf("stored blob = %q (%v), want the profile as posted", raw, err)
	}
}

// Reports that share a name, a coverage.out per module, all stay in the
// archive, and the provenance names the file once.
func TestUploadSeveralFilesOfOneName(t *testing.T) {
	f := newFixture(t, nil)
	// The third name is the one the second file would be numbered to, and
	// the last is no file name at all: the client chooses these.
	rec := doUploadFiles(t, f, "secret-token", map[string]string{"commit": "c1"},
		postedFile{"profiles", "coverage.out", profileA}, postedFile{"profiles", "coverage.out", profileB},
		postedFile{"profiles", "2-coverage.out", profileA2}, postedFile{"profiles", "sub/..", profileA})
	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body)
	}
	u, err := f.store.Upload(t.Context(), decodeJSON[uploadResponse](t, rec).ID)
	if err != nil {
		t.Fatal(err)
	}
	if u.Meta.ProfileName != "4 files: coverage.out, 2-coverage.out, .." {
		t.Errorf("profile name = %q", u.Meta.ProfileName)
	}
	raw, err := f.blobs.Get(t.Context(), u.RawBlobKey)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"coverage.out": profileA, "2-coverage.out": profileB,
		"2-2-coverage.out": profileA2, "profile": profileA}
	if entries := zipEntries(t, raw); fmt.Sprint(entries) != fmt.Sprint(want) {
		t.Errorf("archive = %v, want every file under a name of its own", entries)
	}
}

// What an upload of several files is refused for, each with its reason,
// and with nothing stored.
func TestUploadSeveralFilesRefused(t *testing.T) {
	tooMany := make([]postedFile, maxProfilesPerUpload+1)
	for i := range tooMany {
		tooMany[i] = postedFile{"profiles", fmt.Sprintf("%d.out", i), profileA}
	}
	for _, tc := range []struct {
		name   string
		files  []postedFile
		status int
		want   string
	}{
		{"files of different formats", []postedFile{{"profiles", "coverage.out", profileA}, {"profiles", "lcov.info", lcovA}},
			http.StatusBadRequest, "lcov.info is lcov where coverage.out is go: upload each format as its own part"},
		{"both fields", []postedFile{{"profile", "a.out", profileA}, {"profiles", "b.out", profileB}},
			http.StatusBadRequest, "not both"},
		{"the single field twice", []postedFile{{"profile", "a.out", profileA}, {"profile", "b.out", profileB}},
			http.StatusBadRequest, "send several as profiles"},
		{"more files than an upload takes", tooMany,
			http.StatusBadRequest, fmt.Sprintf("up to %d coverage files", maxProfilesPerUpload)},
		{"one file that does not parse", []postedFile{{"profiles", "a.out", profileA}, {"profiles", "broken.out", "mode: set\nexample.com/m/a.go:nonsense 1 1\n"}},
			http.StatusUnprocessableEntity, "parsing go profile broken.out"},
		{"no file at all", nil, http.StatusBadRequest, "missing file field: profile"},
		// A file whose format cannot be told is read as the others are,
		// and refused for what it is, not as a report of another format.
		{"one file that is no report", []postedFile{{"profiles", "lcov.info", lcovA}, {"profiles", "empty.info", "\n"}, {"profiles", "b.info", lcovA}},
			http.StatusUnprocessableEntity, "parsing lcov profile empty.info"},
		{"formats that differ behind a file that is no report", []postedFile{{"profiles", "empty.out", "\n"}, {"profiles", "lcov.info", lcovA}, {"profiles", "a.out", profileA}},
			http.StatusBadRequest, "a.out is go where lcov.info is lcov"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t, nil)
			rec := doUploadFiles(t, f, "secret-token", map[string]string{"commit": "c1"}, tc.files...)
			if rec.Code != tc.status || !strings.Contains(rec.Body.String(), tc.want) {
				t.Errorf("got %d %s, want %d mentioning %q", rec.Code, rec.Body, tc.status, tc.want)
			}
			if uploads, err := f.store.ListUploads(t.Context(), f.repo.ID, 0, 10); err != nil || len(uploads) != 0 {
				t.Errorf("a refused upload stored %d uploads (%v)", len(uploads), err)
			}
		})
	}
}

// An explicit format is every file's, so content the server would sniff
// as something else is parsed as asked.
func TestUploadSeveralFilesExplicitFormat(t *testing.T) {
	f := newFixture(t, nil)
	rec := doUploadFiles(t, f, "secret-token", map[string]string{"commit": "c1", "format": "go"},
		postedFile{"profiles", "a.out", profileA}, postedFile{"profiles", "b.out", profileB})
	if resp := decodeJSON[uploadResponse](t, rec); rec.Code != http.StatusCreated || resp.CoveredStmts != 4 || resp.TotalStmts != 8 {
		t.Errorf("got %d %d/%d, want 201 4/8", rec.Code, resp.CoveredStmts, resp.TotalStmts)
	}
}

// A field that names something — the repo, the commit, the branch, the
// pull request, where the report's paths start — is refused when it is not
// text, by name. Postgres takes neither a NUL byte nor bytes that are not
// UTF-8, so the upload used to fail at the store with a 500 where the
// request was malformed. Nothing of a refused upload is kept.
func TestUploadRefusesAFieldThatIsNotText(t *testing.T) {
	f := newFixture(t, map[string]string{})
	for _, bad := range []string{"a\x00b", "\xff\xfe"} {
		for _, field := range []string{
			"commit", "branch", "pr_id", "path_prefix", "part", "format", "ignore",
			"ci_run_url", "ci_provider", "uploader_kind", "a_field_nobody_reads",
		} {
			fields := map[string]string{"commit": "c1", "branch": "main"}
			fields[field] = bad
			rec := doUpload(t, f, "secret-token", fields, testProfile)
			if want := `invalid field "` + field + `"`; rec.Code != http.StatusBadRequest ||
				!strings.Contains(decodeJSON[map[string]string](t, rec)["error"], want) {
				t.Errorf("%s = %q: status = %d, body = %s; want 400 %s", field, bad, rec.Code, rec.Body, want)
			}
		}
		// The repo field is read with a workspace token, which may also
		// register the repo it names.
		rec := doUpload(t, f, "ws-secret", map[string]string{"commit": "c1", "repo": "acme/" + bad}, testProfile)
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), `invalid field \"repo\"`) {
			t.Errorf("repo = %q with a workspace token: status = %d, body = %s", "acme/"+bad, rec.Code, rec.Body)
		}
		// Test results read the same fields through the same door.
		rec = postTestResults(t, f, "secret-token", map[string]string{"commit": "c1", "branch": bad}, report(junitReport))
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), `invalid field \"branch\"`) {
			t.Errorf("test results, branch = %q: status = %d, body = %s", bad, rec.Code, rec.Body)
		}
		// So does an upload with no token, whose credential is in the form:
		// its repo is looked up before anything else is known about it.
		rec = doUpload(t, f, "", map[string]string{"commit": "c1", "repo": "acme/" + bad, "run_id": "7", "run_attempt": "1", "pr_id": "3", "head_repo": "fork/widgets"}, testProfile)
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), `invalid field \"repo\"`) {
			t.Errorf("tokenless, repo = %q: status = %d, body = %s", "acme/"+bad, rec.Code, rec.Body)
		}
	}

	ctx := t.Context()
	if uploads, err := f.store.ListUploads(ctx, f.repo.ID, 0, 0); err != nil || len(uploads) != 0 {
		t.Errorf("uploads kept after the refusals: %v, %v", uploads, err)
	}
	if repos, err := f.store.ListRepos(ctx); err != nil || len(repos) != 1 {
		t.Errorf("repos after the refusals: %v, %v", repos, err)
	}
	if parts, err := f.store.CommitTestParts(ctx, f.repo.ID, "c1"); err != nil || len(parts) != 0 {
		t.Errorf("test runs kept after the refusals: %v, %v", parts, err)
	}
	// The fields are fine as text in any script.
	rec := doUpload(t, f, "secret-token", map[string]string{"commit": "c1", "branch": "fonctionnalité/✓", "path_prefix": "módulo"}, testProfile)
	if rec.Code != http.StatusCreated {
		t.Errorf("a branch that is text: status = %d, body = %s", rec.Code, rec.Body)
	}
}

// A branch, a pull request id and a path prefix are kept as they are sent,
// and each has a length, in bytes, it may not pass (store.MaxBranchLen
// says why the branch's matters: an upload with a longer one used to end
// in a 500). The refusal names the field and keeps nothing; a value of
// exactly the length is kept as it was sent.
func TestUploadRefusesAFieldThatIsTooLong(t *testing.T) {
	f := newFixture(t, nil)
	ctx := t.Context()
	limits := map[string]int{"branch": store.MaxBranchLen, "pr_id": maxPRIDLen, "path_prefix": maxPathPrefixLen}
	// with is an upload's fields with one of them set.
	with := func(field, value string) map[string]string {
		fields := map[string]string{"commit": "c1", "branch": "main"}
		fields[field] = value
		return fields
	}
	refused := func(what string, rec *httptest.ResponseRecorder, field, sent string) {
		t.Helper()
		want := fmt.Sprintf("invalid %s: want at most %d bytes, got %d", field, limits[field], len(sent))
		if rec.Code != http.StatusBadRequest || decodeJSON[map[string]string](t, rec)["error"] != want {
			t.Errorf("%s: status = %d, body = %s; want 400 %q", what, rec.Code, rec.Body, want)
		}
	}
	for field, limit := range limits {
		// One byte over, and over only in bytes: the limit is the store's,
		// which counts those, and half as many two-byte characters are as
		// long.
		for _, long := range []string{strings.Repeat("b", limit+1), strings.Repeat("é", limit/2+1)} {
			refused("an upload", doUpload(t, f, "secret-token", with(field, long), testProfile), field, long)
		}
	}
	// Test results read the branch and the pull request through the same
	// door.
	for _, field := range []string{"branch", "pr_id"} {
		long := strings.Repeat("b", limits[field]+1)
		refused("test results", postTestResults(t, f, "secret-token", with(field, long), report(junitReport)), field, long)
	}
	if uploads, err := f.store.ListUploads(ctx, f.repo.ID, 0, 0); err != nil || len(uploads) != 0 {
		t.Errorf("uploads kept after the refusals: %d, %v", len(uploads), err)
	}
	if parts, err := f.store.CommitTestParts(ctx, f.repo.ID, "c1"); err != nil || len(parts) != 0 {
		t.Errorf("test runs kept after the refusals: %v, %v", parts, err)
	}

	// Exactly as long as each may be.
	longest := map[string]string{"commit": "c1"}
	for field, limit := range limits {
		longest[field] = strings.Repeat("b", limit)
	}
	rec := doUpload(t, f, "secret-token", longest, testProfile)
	if rec.Code != http.StatusCreated {
		t.Fatalf("an upload with each field at its limit: status = %d, body = %s", rec.Code, rec.Body)
	}
	u, err := f.store.Upload(ctx, decodeJSON[uploadResponse](t, rec).ID)
	if err != nil {
		t.Fatal(err)
	}
	if u.Branch != longest["branch"] || u.PRID != longest["pr_id"] || u.PathPrefix != longest["path_prefix"] {
		t.Errorf("kept a branch of %d bytes, a pr_id of %d and a path_prefix of %d; want each as sent", len(u.Branch), len(u.PRID), len(u.PathPrefix))
	}
	if rec := postTestResults(t, f, "secret-token", longest, report(junitReport)); rec.Code != http.StatusCreated {
		t.Errorf("test results with each field at its limit: status = %d, body = %s", rec.Code, rec.Body)
	}

	// An upload that names no branch takes the repo's default, and a
	// default saved before the settings forms had the limit is as long as
	// it was: the branch is checked as it will be kept.
	f.repo.DefaultBranch = strings.Repeat("b", store.MaxBranchLen+1)
	if err := f.store.UpdateRepo(ctx, f.repo); err != nil {
		t.Fatal(err)
	}
	refused("an upload onto a default branch that is too long",
		doUpload(t, f, "secret-token", map[string]string{"commit": "c2"}, testProfile), "branch", f.repo.DefaultBranch)
}

// A report's file paths have a length, in bytes, they may not pass
// (profile.MaxPathLen says why: an upload with a longer one used to end in
// a 500). The parsers refuse such a report, so the upload is a 422 that
// says a path is too long, and by how much, and keeps nothing; a path of
// exactly the length is kept as the report wrote it.
func TestUploadRefusesAReportPathThatIsTooLong(t *testing.T) {
	f := newFixture(t, nil)
	ctx := t.Context()
	// A Go profile of one file, whose path is n bytes.
	report := func(n int) (body, path string) {
		path = "example.com/m/" + strings.Repeat("a", n-len("example.com/m/.go")) + ".go"
		return "mode: set\n" + path + ":1.1,2.2 1 1\n", path
	}
	fields := map[string]string{"commit": "c1", "branch": "main"}

	over, _ := report(profile.MaxPathLen + 1)
	rec := doUpload(t, f, "secret-token", fields, over)
	want := fmt.Sprintf("parsing go profile: line 2: file path too long: want at most %d bytes, got %d", profile.MaxPathLen, profile.MaxPathLen+1)
	if rec.Code != http.StatusUnprocessableEntity || !strings.HasPrefix(decodeJSON[map[string]string](t, rec)["error"], want) {
		t.Errorf("a path one byte over: status = %d, body = %s; want 422 %q", rec.Code, rec.Body, want)
	}
	if uploads, err := f.store.ListUploads(ctx, f.repo.ID, 0, 0); err != nil || len(uploads) != 0 {
		t.Errorf("uploads kept after the refusal: %d, %v", len(uploads), err)
	}

	longest, path := report(profile.MaxPathLen)
	rec = doUpload(t, f, "secret-token", fields, longest)
	if rec.Code != http.StatusCreated {
		t.Fatalf("an upload with a path at the limit: status = %d, body = %s", rec.Code, rec.Body)
	}
	if file, err := f.store.UploadFile(ctx, decodeJSON[uploadResponse](t, rec).ID, path); err != nil || file.Path != path {
		t.Errorf("the file at the longest path was not kept under it: %v", err)
	}
}

// Who uploaded, and the commit's subject and author, are only ever shown.
// A commit written in Latin-1 has a subject that is not UTF-8, and its
// coverage is no worse for it: the upload is accepted, with U+FFFD where
// the bytes were not text. A file's name is shown the same way, and can
// carry any byte in its RFC 2231 spelling (filename*).
func TestUploadMakesTextOfWhatIsOnlyShown(t *testing.T) {
	f := newFixture(t, nil)
	const fffd = string(utf8.RuneError)

	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	for k, v := range map[string]string{
		"commit":         "c1",
		"uploader":       "gocov\x00 v1.2.3",
		"commit_message": "r\xe9sum\xe9 of the caf\xe9\n\nbody",
		"commit_author":  "Andr\xe9 \xff\xfe\x00",
	} {
		if err := mw.WriteField(k, v); err != nil {
			t.Fatal(err)
		}
	}
	h := textproto.MIMEHeader{}
	h.Set("Content-Disposition", `form-data; name="profile"; filename*=utf-8''c%00v%FF.out`)
	fw, err := mw.CreatePart(h)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(fw, testProfile); err != nil {
		t.Fatal(err)
	}
	if err := mw.Close(); err != nil {
		t.Fatal(err)
	}
	rec := postUpload(f, "secret-token", &buf, mw.FormDataContentType())
	wantStatus(t, rec, "upload", http.StatusCreated)

	up, err := f.store.Upload(t.Context(), decodeJSON[uploadResponse](t, rec).ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, field := range []struct{ name, got, want string }{
		{"uploader", up.Meta.Uploader, "gocov" + fffd + " v1.2.3"},
		{"commit subject", up.Meta.CommitMessage, "r" + fffd + "sum" + fffd + " of the caf" + fffd},
		{"commit author", up.Meta.CommitAuthor, "Andr" + fffd + " " + fffd + fffd},
		{"file name", up.Meta.ProfileName, "c" + fffd + "v" + fffd + ".out"},
	} {
		if field.got != field.want {
			t.Errorf("%s = %q, want %q", field.name, field.got, field.want)
		}
	}

	// Whatever field the form lets through is made text of before it is
	// kept: one that was not would fail at the store.
	for name := range displayFields {
		rec := doUpload(t, f, "secret-token", map[string]string{"commit": "c2", name: "a\x00b \xff"}, testProfile)
		wantStatus(t, rec, "an upload whose "+name+" is not text", http.StatusCreated)
	}
}

func TestClipMakesText(t *testing.T) {
	const fffd = string(utf8.RuneError)
	for _, tc := range []struct {
		in   string
		n    int
		want string
	}{
		{"  caf\xe9  ", 60, "caf" + fffd}, // made text of, then trimmed
		{"abc\xffdef", 4, "abc" + fffd},   // and the cap counts what is shown
	} {
		if got := clip(tc.in, tc.n); got != tc.want {
			t.Errorf("clip(%q, %d) = %q, want %q", tc.in, tc.n, got, tc.want)
		}
	}
}

// A posted file is named by the last element of the name its client gave
// it, made text of, and by no more of that than a file system lets a name
// be: the name is shown, logged and archived, and the client chose it.
func TestFileName(t *testing.T) {
	const fffd = string(utf8.RuneError)
	for _, tc := range []struct{ in, want string }{
		{"coverage.out", "coverage.out"},
		{"ci/tmp/coverage.out", "coverage.out"},
		{`C:\work\coverage.out`, "coverage.out"},
		{"  spaced.out ", "spaced.out"},
		{"c\x00v\xff.out", "c" + fffd + "v" + fffd + ".out"},
		{"sub/..", ".."},
		{"", ""},
		{strings.Repeat("é", maxFileNameLen), strings.Repeat("é", maxFileNameLen)},
		{strings.Repeat("é", maxFileNameLen) + ".xml", strings.Repeat("é", maxFileNameLen)},
		{"dir/" + strings.Repeat("a", 1<<20), strings.Repeat("a", maxFileNameLen)},
	} {
		if got := fileName(&multipart.FileHeader{Filename: tc.in}); got != tc.want {
			t.Errorf("fileName(%.40q) = %.40q (%d bytes), want %.40q", tc.in, got, len(got), tc.want)
		}
	}
}

// maxAnswerLen is the size no answer of the upload endpoints passes, and
// maxLogLen the size of what one request to them has the log take,
// whatever the request says. The longest answer there is repeats two
// stretches of a report, each as long as a path may be, quoted and then
// escaped again as JSON, after the name of the file they are in
// (TestUploadAnswersKeepWhatIsShortWhole).
const (
	maxAnswerLen = 16 << 10
	maxLogLen    = 16 << 10
)

// logTo has the fixture's server and its pipeline log to a buffer, which
// it returns.
func logTo(f *fixture) *bytes.Buffer {
	var buf bytes.Buffer
	log := slog.New(slog.NewJSONHandler(&buf, nil))
	f.srv.log, f.srv.pipeline.Log = log, log
	return &buf
}

// longRequest is a request to an upload endpoint with long text somewhere
// in it, and the answer it is to get: the status, and what the answer
// says, so that a request keeps reaching the place it was written for.
type longRequest struct {
	name string
	// cred is whose request it is: a repo's token (the default), a
	// workspace's ("workspace"), a fork's pull request with no token
	// ("tokenless") or a CI job's identity token ("oidc").
	cred   string
	fields map[string]string // on top of the fields the credential needs
	files  []postedFile      // nil: the endpoint's own file, well-formed,
	named  string            // and under this name, when there is one
	raw    string            // a body written by hand, in place of the form
	code   int
	msg    string
}

// post sends the request to the endpoint at path, whose own file is good,
// and returns the answer and what was logged for it.
func (lr longRequest) post(t *testing.T, path string, good postedFile) (*httptest.ResponseRecorder, *bytes.Buffer) {
	t.Helper()
	var (
		f      *fixture
		token  string
		fields = map[string]string{"commit": "abc123"}
	)
	switch lr.cred {
	case "":
		f, token = newFixture(t, nil), "secret-token"
	case "workspace":
		f, token = newFixture(t, map[string]string{}), "ws-secret"
		fields["repo"] = "acme/widgets"
	case "tokenless":
		f, _, _ = newTokenlessFixture(t)
		fields = tokenlessFields()
	case "oidc":
		var is *oidcIssuer
		f, is = newOIDCFixture(t)
		fields["repo"], fields["oidc_token"] = "acme/widgets", is.mint(t, githubClaims("https://gocov.example"))
	default:
		t.Fatalf("no credential %q", lr.cred)
	}
	maps.Copy(fields, lr.fields)
	log := logTo(f)
	if lr.raw != "" {
		return postMultipart(f, path, token, bytes.NewBufferString(lr.raw), "multipart/form-data; boundary=B"), log
	}
	files := lr.files
	if files == nil {
		if lr.named != "" {
			good.name = lr.named
		}
		files = []postedFile{good}
	}
	body, contentType := multipartFiles(t, fields, files...)
	return postMultipart(f, path, token, body, contentType), log
}

// check sends the request and holds its answer to the status and the
// words it is to have, and the answer and the log to their sizes. It
// returns what was logged.
func (lr longRequest) check(t *testing.T, path string, good postedFile) string {
	t.Helper()
	rec, log := lr.post(t, path, good)
	if rec.Code != lr.code || !strings.Contains(rec.Body.String(), lr.msg) {
		t.Errorf("status = %d, body = %.300s; want %d mentioning %q", rec.Code, rec.Body, lr.code, lr.msg)
	}
	if n := rec.Body.Len(); n > maxAnswerLen {
		t.Errorf("an answer of %d bytes, where the longest is %d: %.300s", n, maxAnswerLen, rec.Body)
	}
	if n := log.Len(); n > maxLogLen {
		t.Errorf("%d bytes logged, where the most is %d: %.300s", n, maxLogLen, log)
	}
	return log.String()
}

// unsignedOIDCToken is an identity token whose header names the signing
// algorithm and the key as given. Its claims are a GitHub Actions job's,
// and nothing signed it: it is refused for its header before that matters.
func unsignedOIDCToken(t *testing.T, alg, kid string) string {
	t.Helper()
	seg := func(v any) string {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return base64.RawURLEncoding.EncodeToString(b)
	}
	return seg(map[string]string{"alg": alg, "kid": kid}) + "." + seg(githubClaims("https://gocov.example")) + "." + seg("unsigned")
}

// uploadLongRequests are requests either upload endpoint answers alike,
// with long standing wherever a request names or describes something: in
// a field, a field's name, a file's name, a token's header, and in the
// form itself, where it is no form. Each is one place an answer or the log
// repeated the request from, or one that is to stay as short as it is.
func uploadLongRequests(t *testing.T, long string) []longRequest {
	t.Helper()
	created, bad := http.StatusCreated, http.StatusBadRequest
	malformedHeader := "--B\r\n" + long + "\r\n\r\nx\r\n--B--\r\n"
	return []longRequest{
		{name: "the repo, to a repo's token", fields: map[string]string{"repo": long}, code: http.StatusForbidden, msg: `token is for repo \"acme/widgets\", not \"aaa`},
		{name: "the repo, to a workspace's token", cred: "workspace", fields: map[string]string{"repo": long}, code: http.StatusForbidden, msg: `token is for workspace \"acme\", not \"aaa`},
		{name: "the repo's name under the workspace", cred: "workspace", fields: map[string]string{"repo": "acme/" + long}, code: bad, msg: `invalid repo name \"acme/aaa`},
		{name: "the repo, with no token", cred: "tokenless", fields: map[string]string{"repo": long}, code: http.StatusNotFound, msg: "is not tracked on this server"},
		{name: "the repo, beside an identity token", cred: "oidc", fields: map[string]string{"repo": long}, code: http.StatusForbidden, msg: "oidc_repo_mismatch"},
		{name: "an identity token's algorithm", cred: "oidc", fields: map[string]string{"oidc_token": unsignedOIDCToken(t, long, "k")}, code: http.StatusUnauthorized, msg: `unsupported signing algorithm \"aaa`},
		{name: "an identity token's key", cred: "oidc", fields: map[string]string{"oidc_token": unsignedOIDCToken(t, "RS256", long)}, code: http.StatusUnauthorized, msg: `unknown key id \"aaa`},
		{name: "an identity token", cred: "oidc", fields: map[string]string{"oidc_token": long}, code: http.StatusUnauthorized, msg: "oidc_invalid_token"},
		{name: "the commit", fields: map[string]string{"commit": long}, code: bad, msg: `invalid commit \"aaa`},
		{name: "the branch", fields: map[string]string{"branch": long}, code: bad, msg: "invalid branch: want at most"},
		{name: "the pull request", fields: map[string]string{"pr_id": long}, code: bad, msg: "invalid pr_id: want at most"},
		{name: "the part", fields: map[string]string{"part": long}, code: bad, msg: `invalid part \"aaa`},
		{name: "the part, with no token", cred: "tokenless", fields: map[string]string{"part": long}, code: bad, msg: `invalid part \"aaa`},
		{name: "the fork, with no token", cred: "tokenless", fields: map[string]string{"head_repo": long}, code: created},
		{name: "the name of a field that is not text", fields: map[string]string{long: "x\x00"}, code: bad, msg: `invalid field \"aaa`},
		{name: "the name of a field nothing reads", fields: map[string]string{long: "x"}, code: created},
		{name: "what is only shown", fields: map[string]string{"uploader": long, "commit_message": long, "commit_author": long, "ci_run_url": long}, code: created},
		{name: "the name of the file", named: long, code: created},
		{name: "the name of the file's field", files: []postedFile{{long, "f.txt", "x"}}, code: bad, msg: "missing file field: "},
		{name: "a line that is no header", raw: malformedHeader, code: bad, msg: "invalid multipart form: malformed MIME header"},
		{name: "a line that is no header, with no token", cred: "tokenless", raw: malformedHeader, code: bad, msg: "invalid multipart form: malformed MIME header"},
	}
}

// A megabyte where a request names or describes something is answered as
// the refusal or the upload it is, in an answer and a log line no longer
// than a short request gets. The answers used to repeat the megabyte, and
// some of them twice: a field or its name, a file's name, the line a
// multipart form could not be read past, before the request was known to
// be anyone's.
func TestUploadAnswersDoNotGrowWithTheRequest(t *testing.T) {
	long := strings.Repeat("a", 1<<20)
	type endpoint struct {
		name, path string
		good       postedFile // a file it takes
	}
	coverage := endpoint{"coverage", "/api/v1/upload", postedFile{"profile", "coverage.out", testProfile}}
	for _, ep := range []endpoint{coverage, {"test results", "/api/v1/test-results", report(junitReport)}} {
		for _, lr := range uploadLongRequests(t, long) {
			t.Run(ep.name+"/"+lr.name, func(t *testing.T) { lr.check(t, ep.path, ep.good) })
		}
	}

	// What only a coverage upload has: a format, a path prefix, patterns,
	// and several files, which are named when one of them is refused.
	two := func(first, second string) []postedFile {
		return []postedFile{{"profiles", long, first}, {"profiles", long + ".2", second}}
	}
	for _, lr := range []longRequest{
		{name: "the format", fields: map[string]string{"format": long}, code: http.StatusBadRequest, msg: `unsupported format \"aaa`},
		{name: "the path prefix", fields: map[string]string{"path_prefix": long}, code: http.StatusBadRequest, msg: "invalid path_prefix: want at most"},
		{name: "an ignore pattern", fields: map[string]string{"ignore": long}, code: http.StatusBadRequest, msg: "ignore pattern"},
		// Just under the longest line the Go parser reads.
		{name: "a line of the report", files: []postedFile{{"profile", "coverage.out", "mode: set\n" + long[:1_000_000] + "\n"}}, code: http.StatusUnprocessableEntity, msg: "parsing go profile: line 2: malformed line"},
		{name: "the name of a file that does not parse", files: two(profileA, "mode: set\nnonsense\n"), code: http.StatusUnprocessableEntity, msg: "parsing go profile aaa"},
		{name: "the names of files of two formats", files: two(profileA, lcovA), code: http.StatusBadRequest, msg: "the files of one upload must share a format, and aaa"},
		// These were a 500: the archive of an upload's files takes no name
		// past 65535 bytes.
		{name: "the names of two files", files: two(profileA, profileB), code: http.StatusCreated},
	} {
		t.Run("coverage/"+lr.name, func(t *testing.T) { lr.check(t, coverage.path, coverage.good) })
	}
}

// What is no longer than a name can be is still repeated whole, and the
// longest answers there are fit maxAnswerLen.
func TestUploadAnswersKeepWhatIsShortWhole(t *testing.T) {
	errorOf := func(rec *httptest.ResponseRecorder) string {
		t.Helper()
		if rec.Body.Len() > maxAnswerLen {
			t.Errorf("an answer of %d bytes, where the longest is %d", rec.Body.Len(), maxAnswerLen)
		}
		return decodeJSON[map[string]string](t, rec)["error"]
	}

	// A field: whole at the length a name may have, and only its start a
	// byte past it. Quotes take the most room, quoted and escaped again.
	whole := strings.Repeat(`"`, text.MaxWhole)
	rec := doUpload(t, newFixture(t, nil), "secret-token", map[string]string{"commit": "c1", "repo": whole}, testProfile)
	if got, want := errorOf(rec), fmt.Sprintf("token is for repo %q, not %q", "acme/widgets", whole); got != want {
		t.Errorf("a repo of %d bytes: %.80s, want it whole", len(whole), got)
	}
	rec = doUpload(t, newFixture(t, nil), "secret-token", map[string]string{"commit": "c1", "repo": whole + `"`}, testProfile)
	if got, want := errorOf(rec), fmt.Sprintf("token is for repo %q, not %q", "acme/widgets", strings.Repeat(`"`, 64)+"…"); got != want {
		t.Errorf("a repo a byte longer: %.80s, want %.80s", got, want)
	}

	// A file's name: whole at the length a file system lets one be, and
	// cut to it a character past.
	name := strings.Repeat("é", maxFileNameLen-len(".xml")) + ".xml"
	for posted, want := range map[string]string{name: name, "é" + name: "é" + strings.TrimSuffix(name, "l")} {
		rec := postTestResults(t, newFixture(t, nil), "secret-token", map[string]string{"commit": "c1"}, postedFile{"reports", posted, `<coverage/>`})
		if got := errorOf(rec); got != want+": not a JUnit XML report: the root element must be <testsuites> or <testsuite>" {
			t.Errorf("a file name of %d characters: %.80s…, want it under its first %d", utf8.RuneCountInString(posted), got, maxFileNameLen)
		}
	}

	// The longest answer: SimpleCov's error for a file names its suite too,
	// both whole at a path's length and of nothing but characters that take
	// the most room, under a file name that is as long as one gets.
	worst := strings.Repeat(`\u0001`, profile.MaxPathLen)
	rec = doUploadFiles(t, newFixture(t, nil), "secret-token", map[string]string{"commit": "c1", "format": "simplecov"},
		postedFile{"profiles", "a.json", `{"RSpec":{"coverage":{"a.rb":{"lines":[1,0]}}}}`},
		postedFile{"profiles", strings.Repeat("<", maxFileNameLen), `{"` + worst + `":{"coverage":{"` + worst + `":"x"}}}`})
	stretch := strconv.Quote(strings.Repeat("\x01", profile.MaxPathLen))
	if got := errorOf(rec); rec.Code != http.StatusUnprocessableEntity || strings.Count(got, stretch) != 2 || !strings.Contains(got, strings.Repeat("<", maxFileNameLen)+": ") {
		t.Errorf("status = %d, error = %.120s…; want 422 with the file's name, the suite and the path whole", rec.Code, got)
	}
	if rec.Body.Len() < maxAnswerLen/2 {
		t.Errorf("the longest answer is %d bytes: maxAnswerLen (%d) is no longer the size to hold answers to", rec.Body.Len(), maxAnswerLen)
	}
}

// The files of one upload are archived under their names, and an archive
// takes no name past 65535 bytes: two files with longer ones were a 500.
// They are archived under the names the server uses for them.
func TestUploadSeveralFilesOfLongNames(t *testing.T) {
	f := newFixture(t, nil)
	rec := doUploadFiles(t, f, "secret-token", map[string]string{"commit": "c1"},
		postedFile{"profiles", strings.Repeat("a", 70_000), profileA}, postedFile{"profiles", strings.Repeat("b", 70_000), profileB})
	wantStatus(t, rec, "an upload of two files with names of 70000 bytes", http.StatusCreated)
	u, err := f.store.Upload(t.Context(), decodeJSON[uploadResponse](t, rec).ID)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := f.blobs.Get(t.Context(), u.RawBlobKey)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{strings.Repeat("a", maxFileNameLen): profileA, strings.Repeat("b", maxFileNameLen): profileB}
	if entries := zipEntries(t, raw); !maps.Equal(entries, want) {
		t.Errorf("archive holds %d entries, want the two files under the first %d characters of their names", len(entries), maxFileNameLen)
	}
}
