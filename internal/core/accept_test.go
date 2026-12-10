package core

import (
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"

	blobmem "github.com/gocov/gocov/internal/blobstore/memory"
	"github.com/gocov/gocov/internal/forge/fake"
	"github.com/gocov/gocov/internal/ignore"
	"github.com/gocov/gocov/internal/profile"
	"github.com/gocov/gocov/internal/store"
)

// prof builds a one-file profile with covered of total statements.
func prof(path string, covered, total int) *profile.Profile {
	return &profile.Profile{Files: []profile.File{{
		Path: path,
		Blocks: []profile.Block{
			{StartLine: 1, EndLine: 2, NumStmts: covered, Count: 1},
			{StartLine: 3, EndLine: 4, NumStmts: total - covered, Count: 0},
		},
	}}}
}

func TestAcceptStoresMergesAndReports(t *testing.T) {
	p, st, repo := newPipeline(t, store.Gate{MinCoverage: new(70.0)})
	blobs := blobmem.New()
	p.Blobs = blobs
	ctx := t.Context()

	// No forge client at all: the upload must still land, with the forge
	// surfaces reporting that they were skipped rather than failing it.
	res, err := p.Accept(ctx, Submission{
		Repo: repo, Commit: "c1", Branch: "main", Part: "default", Format: "go",
		Raw: []byte("mode: set\n"), Profile: prof("a.go", 8, 10),
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Upload.ID == 0 {
		t.Error("upload was not stored")
	}
	if res.Upload.TotalPct != 80 || res.Merged.Upload.TotalPct != 80 {
		t.Errorf("upload %.1f%%, merged %.1f%%, want 80%%", res.Upload.TotalPct, res.Merged.Upload.TotalPct)
	}
	if res.Merged.Verdict.Failed() {
		t.Errorf("80%% failed a 70%% gate: %v", res.Merged.Verdict.Failures)
	}
	if res.Push.BuildStatus != "skipped" {
		t.Errorf("build status = %q, want %q with no forge", res.Push.BuildStatus, "skipped")
	}

	// The raw profile is kept under the key on the row, so the upload page
	// can hand back exactly what was posted.
	raw, err := blobs.Get(ctx, res.Upload.RawBlobKey)
	if err != nil {
		t.Fatalf("raw profile not stored: %v", err)
	}
	if string(raw) != "mode: set\n" {
		t.Errorf("stored profile = %q", raw)
	}

	// A second part of the same commit merges rather than replaces, and
	// the gate is re-evaluated on the total.
	res, err = p.Accept(ctx, Submission{
		Repo: repo, Commit: "c1", Branch: "main", Part: "frontend", Format: "go",
		Raw: []byte("mode: set\n"), Profile: prof("b.go", 2, 10),
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Merged.Upload.CoveredStmts != 10 || res.Merged.Upload.TotalStmts != 20 {
		t.Fatalf("merged %d/%d, want 10/20", res.Merged.Upload.CoveredStmts, res.Merged.Upload.TotalStmts)
	}
	if !res.Merged.Verdict.Failed() {
		t.Error("merged 50% passed a 70% gate")
	}
	// The part that was just accepted keeps its own single-part numbers.
	if res.Upload.TotalPct != 20 {
		t.Errorf("this part = %.1f%%, want 20%%", res.Upload.TotalPct)
	}
	parts, err := st.LatestUploadsPerPart(ctx, repo.ID, "c1")
	if err != nil {
		t.Fatal(err)
	}
	if len(parts) != 2 {
		t.Errorf("commit has %d parts, want 2", len(parts))
	}
}

// CircleCI hands the default branch's own build the URL of a pull request
// that branch is the head of. The build stays the default branch's, its
// commit in the trend and the baselines, where the same upload from a CI
// whose "main" may be a fork's namesake stays the pull request's.
func TestAcceptKeepsCircleCIDefaultBranchBuildsOffPullRequests(t *testing.T) {
	p, st, repo := newPipeline(t, store.Gate{})
	p.Blobs = blobmem.New()
	ctx := t.Context()

	for _, tc := range []struct {
		commit, branch, provider string
		wantPR                   string
	}{
		{"c1", "main", "circleci", ""},
		{"c2", "feature/x", "circleci", "9"},
		{"c3", "main", "github", "9"},
		{"c4", "main", "", "9"},
	} {
		res, err := p.Accept(ctx, Submission{
			Repo: repo, Commit: tc.commit, Branch: tc.branch, PRID: "9", Part: "default", Format: "go",
			Raw: []byte("mode: set\n"), Profile: prof("a.go", 8, 10),
			Meta: store.UploadMeta{CIProvider: tc.provider},
		})
		if err != nil {
			t.Fatal(err)
		}
		cr, err := st.CommitReport(ctx, repo.ID, tc.commit)
		if err != nil {
			t.Fatal(err)
		}
		if res.Upload.PRID != tc.wantPR || cr.PRID != tc.wantPR || cr.Branch != tc.branch {
			t.Errorf("%s on %s from %q: upload PR %q, report %s#%s, want PR %q on %s",
				tc.commit, tc.branch, tc.provider, res.Upload.PRID, cr.Branch, cr.PRID, tc.wantPR, tc.branch)
		}
	}

	// The repo with no default branch on record matches no branch, an
	// upload without one included.
	if got := buildPR(&store.Repo{}, "", "9", "circleci"); got != "9" {
		t.Errorf("buildPR with no default branch = %q, want the PR kept", got)
	}
}

// Ignore patterns — the repo's and the upload's together — drop files
// before anything measures the profile, so the stored rows, the totals
// and the merged report all agree, and the upload records how many went.
func TestAcceptAppliesIgnorePatterns(t *testing.T) {
	p, st, repo := newPipeline(t, store.Gate{})
	p.Blobs = blobmem.New()
	ctx := t.Context()
	repo.IgnorePaths = []string{"**/*.pb.go"}
	if err := st.UpdateRepo(ctx, repo); err != nil {
		t.Fatal(err)
	}

	files := func(paths ...string) *profile.Profile {
		var out profile.Profile
		for _, path := range paths {
			out.Files = append(out.Files, prof(path, 1, 2).Files...)
		}
		return &out
	}
	res, err := p.Accept(ctx, Submission{
		Repo: repo, Commit: "c1", Branch: "main", Part: "default", Format: "go",
		PathPrefix: "example.com/m",
		Raw:        []byte("mode: set\n"),
		Profile:    files("example.com/m/a.go", "example.com/m/api/types.pb.go", "example.com/m/cmd/preview/main.go"),
		Ignore:     []string{"cmd/preview/**"}, // matches through the path prefix
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Upload.Meta.IgnoredFiles != 2 {
		t.Errorf("ignored files = %d, want 2", res.Upload.Meta.IgnoredFiles)
	}
	if res.Upload.TotalStmts != 2 || res.Merged.Upload.TotalStmts != 2 {
		t.Errorf("upload %d, merged %d statements, want 2 (a.go only)", res.Upload.TotalStmts, res.Merged.Upload.TotalStmts)
	}
	rows, err := st.UploadFiles(ctx, res.Upload.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].Path != "example.com/m/a.go" {
		t.Errorf("stored files = %+v, want a.go alone", rows)
	}

	// No patterns anywhere: nothing is dropped and nothing is recorded.
	repo.IgnorePaths = nil
	res, err = p.Accept(ctx, Submission{
		Repo: repo, Commit: "c2", Branch: "main", Part: "default", Format: "go",
		Raw: []byte("mode: set\n"), Profile: files("example.com/m/a.go", "example.com/m/api/types.pb.go"),
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Upload.Meta.IgnoredFiles != 0 || res.Upload.TotalStmts != 4 {
		t.Errorf("without patterns: %d ignored, %d statements; want 0 and 4", res.Upload.Meta.IgnoredFiles, res.Upload.TotalStmts)
	}
}

// A pattern set that leaves nothing to measure is refused: a 0/0 report
// would fail the gate, paint the badge red and become the next baseline.
func TestAcceptRefusesAllIgnored(t *testing.T) {
	p, _, repo := newPipeline(t, store.Gate{})
	p.Blobs = blobmem.New()
	repo.IgnorePaths = []string{"**"}
	_, err := p.Accept(t.Context(), Submission{
		Repo: repo, Commit: "c1", Branch: "main", Part: "default", Format: "go",
		Raw: []byte("mode: set\n"), Profile: prof("example.com/m/a.go", 1, 2),
	})
	if !errors.Is(err, ErrAllIgnored) {
		t.Fatalf("err = %v, want ErrAllIgnored", err)
	}
	if uploads, _ := p.Store.ListUploads(t.Context(), repo.ID, 0, 10); len(uploads) != 0 {
		t.Errorf("refused upload was stored: %d rows", len(uploads))
	}
}

// Ignore patterns from an upload against long report paths cost the
// product of their lengths; Accept caps that work and refuses the upload
// with ignore.ErrTooCostly instead of spending it, and nothing lands.
func TestAcceptRefusesTooCostlyIgnorePatterns(t *testing.T) {
	old := maxIgnoreWork
	maxIgnoreWork = 1 << 22
	t.Cleanup(func() { maxIgnoreWork = old })
	p, st, repo := newPipeline(t, store.Gate{})
	p.Blobs = blobmem.New()

	pats := make([]string, ignore.MaxPatterns)
	for i := range pats {
		pats[i] = "*" + strings.Repeat("a", ignore.MaxPatternLength-2) + "b"
	}
	pr := &profile.Profile{}
	for i := range 64 {
		pr.Files = append(pr.Files, prof(strings.Repeat("a", 16<<10)+strconv.Itoa(i)+".go", 1, 2).Files...)
	}
	_, err := p.Accept(t.Context(), Submission{
		Repo: repo, Commit: "c1", Branch: "main", Part: "default", Format: "go",
		Raw: []byte("mode: set\n"), Profile: pr, Ignore: pats,
	})
	if !errors.Is(err, ignore.ErrTooCostly) {
		t.Fatalf("Accept err = %v, want ignore.ErrTooCostly", err)
	}
	if ups, _ := st.ListUploads(t.Context(), repo.ID, 0, 10); len(ups) != 0 {
		t.Errorf("%d uploads landed, want none", len(ups))
	}
}

// A changed file the report has no data for is flagged only when the
// report should have measured it: a source file of a language it measures.
// A frontend's LCOV answers for TypeScript, not for the Rust a second part
// covers, nor for docs, tests or ignored files.
func TestDiffCoverageFlagsOnlyExpectedFiles(t *testing.T) {
	newFile := func(path string) string {
		return "diff --git a/" + path + " b/" + path + "\n--- /dev/null\n+++ b/" + path + "\n@@ -0,0 +1 @@\n+x\n"
	}
	fg := &fake.Forge{DiffText: newFile("web/src/new.ts") + newFile("src/lib.rs") +
		newFile("README.md") + newFile("web/src/app.test.ts") + newFile("web/src/gen/api.ts")}
	rules, err := ignore.Compile([]string{"web/src/gen/**"})
	if err != nil {
		t.Fatal(err)
	}
	frontend := prof("web/src/app.ts", 1, 2)

	result, status := (&Pipeline{}).diffCoverage(t.Context(), fg,
		&Submission{Repo: &store.Repo{Slug: "acme/app"}, PRID: "7", Profile: frontend, Format: "lcov"}, rules)
	if status != "computed" {
		t.Fatalf("status = %q", status)
	}
	if want := []string{"web/src/new.ts"}; !slices.Equal(result.UnmatchedFiles, want) {
		t.Errorf("unmatched = %v, want %v", result.UnmatchedFiles, want)
	}
}
