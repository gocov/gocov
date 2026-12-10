package server

import (
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gocov/gocov/internal/store"
)

// Paging past the branch selector's recent fetch still finds the older
// uploads: the history reads its own window, one row beyond the page.
func TestAPIRepoUploadsPaginationPastRecentFetch(t *testing.T) {
	f := newFixture(t, nil)

	page := 0
	for (page+1)*uploadsPageSize+1 <= recentUploads {
		page++
	}
	for i := range (page + 2) * uploadsPageSize {
		u := &store.Upload{
			RepoID:    f.repo.ID,
			CommitSHA: fmt.Sprintf("c%04d", i),
			Branch:    "main",
			Format:    "go",
			TotalPct:  80,
		}
		if err := f.store.CreateUpload(t.Context(), u, nil); err != nil {
			t.Fatal(err)
		}
	}

	got := decodeJSON[repoUploadsDTO](t, get(f, fmt.Sprintf("/api/ui/repo-uploads/bitbucket/acme/widgets?page=%d", page)))
	if !got.HasOlder || len(got.Uploads) != uploadsPageSize {
		t.Errorf("page %d = %d uploads, older=%v; want a full page with older uploads still to come", page, len(got.Uploads), got.HasOlder)
	}
}

// The trend is the branch's own commits: a PR build is not one of them,
// and a gate failure is flagged so the chart can mark it.
func TestAPIRepoTrendSkipsPRBuilds(t *testing.T) {
	f := newFixture(t, nil)
	doUpload(t, f, "secret-token", map[string]string{"commit": "c1", "branch": "main"},
		"mode: set\nexample.com/m/a.go:1.1,5.2 10 3\n") // 100%
	doUpload(t, f, "secret-token", map[string]string{"commit": "pr1", "branch": "main", "pr_id": "7"}, testProfile)
	f.repo.Gate = store.Gate{MinCoverage: new(float64(90))}
	if err := f.store.UpdateRepo(t.Context(), f.repo); err != nil {
		t.Fatal(err)
	}
	doUpload(t, f, "secret-token", map[string]string{"commit": "c2", "branch": "main"}, testProfile) // 80%, fails

	got := decodeJSON[repoPageDTO](t, get(f, "/api/ui/repos/bitbucket/acme/widgets"))
	if len(got.Trend) != 2 {
		t.Fatalf("trend = %+v, want the two branch commits without the PR build", got.Trend)
	}
	if got.Trend[0].SHA != "c1" || got.Trend[1].SHA != "c2" {
		t.Errorf("trend = %+v, want c1 then c2", got.Trend)
	}
	if got.Trend[0].GateFailed || !got.Trend[1].GateFailed {
		t.Errorf("gate flags = %v/%v, want only the 80%% point failing",
			got.Trend[0].GateFailed, got.Trend[1].GateFailed)
	}
	if got.Trend[1].UploadID == 0 {
		t.Error("a trend point carries no upload to link to")
	}
}

// On a feature branch the PR's builds are the branch's history: the trend
// plots them with the branch's own pushes, and the summary reads the newest
// of them. What it is measured against is still a build of the branch
// itself — never a PR build, as for the pipeline's own delta and the files
// card below it.
func TestAPIRepoFeatureBranchCarriesItsPRBuilds(t *testing.T) {
	f := newFixture(t, nil)
	doUpload(t, f, "secret-token", map[string]string{"commit": "f1", "branch": "feat"}, testProfile) // push build
	doUpload(t, f, "secret-token", map[string]string{"commit": "p1", "branch": "feat", "pr_id": "7"}, testProfile)
	doUpload(t, f, "secret-token", map[string]string{"commit": "p2", "branch": "feat", "pr_id": "7"},
		"mode: set\nexample.com/m/a.go:1.1,5.2 10 3\n") // 100%

	got := decodeJSON[repoPageDTO](t, get(f, "/api/ui/repos/bitbucket/acme/widgets?branch=feat"))
	var trend []string
	for _, p := range got.Trend {
		trend = append(trend, p.SHA)
	}
	if !slices.Equal(trend, []string{"f1", "p1", "p2"}) {
		t.Errorf("trend = %v, want the push and both PR builds oldest first", trend)
	}
	if got.Summary == nil || got.Summary.Commit.SHA != "p2" {
		t.Fatalf("summary = %+v, want the newest build p2", got.Summary)
	}
	if base := got.Summary.Verdict.Base; base == nil || base.SHA != "f1" {
		t.Errorf("compared to %+v, want the branch's own push build f1, not the PR build p1", base)
	}
	if got.Files == nil || !got.Files.HasBase {
		t.Errorf("files = %+v, want them compared against a baseline too", got.Files)
	}
}

// A branch with only PR builds falls back to the default branch as it
// stood before them — the same baseline its merged upload page and the
// source views behind its files card use — never to what main got later.
func TestAPIRepoPRBranchComparesAgainstEarlierMain(t *testing.T) {
	f := newFixture(t, nil)
	doUpload(t, f, "secret-token", map[string]string{"commit": "m1", "branch": "main"}, testProfile)
	pr := doUpload(t, f, "secret-token", map[string]string{"commit": "p1", "branch": "feat", "pr_id": "7"},
		"mode: set\nexample.com/m/a.go:1.1,5.2 10 3\n")
	doUpload(t, f, "secret-token", map[string]string{"commit": "m2", "branch": "main"}, testProfile)

	got := decodeJSON[repoPageDTO](t, get(f, "/api/ui/repos/bitbucket/acme/widgets?branch=feat"))
	if got.Summary == nil || got.Summary.Commit.SHA != "p1" {
		t.Fatalf("summary = %+v, want the PR build p1", got.Summary)
	}
	if base := got.Summary.Verdict.Base; base == nil || base.SHA != "m1" {
		t.Errorf("compared to %+v, want main's m1, not m2 after it", base)
	}
	if got.Files == nil || !got.Files.HasBase {
		t.Fatalf("files = %+v, want them compared against m1 too", got.Files)
	}
	var res uploadResponse
	if err := json.Unmarshal(pr.Body.Bytes(), &res); err != nil {
		t.Fatal(err)
	}
	page := decodeJSON[uploadPageDTO](t, get(f, fmt.Sprintf("/api/ui/uploads/%d", res.ID)))
	if page.Verdict.Base == nil || page.Verdict.Base.SHA != "m1" {
		t.Errorf("upload page compared to %+v, want the repo page's m1", page.Verdict.Base)
	}
}

func TestAPIRepoPage(t *testing.T) {
	f := newFixture(t, nil)
	f.repo.Gate = store.Gate{MinCoverage: new(float64(50))}
	if err := f.store.UpdateRepo(t.Context(), f.repo); err != nil {
		t.Fatal(err)
	}
	// c2 leaves a.go's lines 7-9 uncovered that c1 covered.
	doUpload(t, f, "secret-token", map[string]string{"commit": "c1", "branch": "main"},
		"mode: set\nexample.com/m/a.go:1.1,5.2 6 1\nexample.com/m/a.go:7.1,9.2 2 1\nexample.com/m/b.go:1.1,3.2 2 1\n") // 100%
	doUpload(t, f, "secret-token", map[string]string{"commit": "c2", "branch": "main"}, testProfile) // 80%
	doUpload(t, f, "secret-token", map[string]string{"commit": "f1", "branch": "feat"}, testProfile)

	got := decodeJSON[repoPageDTO](t, get(f, "/api/ui/repos/bitbucket/acme/widgets"))
	if got.Repo.Slug != "acme/widgets" || got.Repo.Forge != "bitbucket" {
		t.Errorf("repo = %+v", got.Repo)
	}
	if got.Repo.Gate.MinCoverage == nil || *got.Repo.Gate.MinCoverage != 50 {
		t.Errorf("gate = %+v, want the repo's minimum", got.Repo.Gate)
	}
	if !slices.Equal(got.Branches, []string{"feat", "main"}) {
		t.Errorf("branches = %v", got.Branches)
	}
	if got.TrendBranch != "main" {
		t.Errorf("trend branch = %q, want main for all branches", got.TrendBranch)
	}
	if got.Summary == nil {
		t.Fatal("no summary for a branch with reports")
	}
	if got.Summary.Verdict.State != "pass" || got.Summary.Verdict.Coverage != 80 {
		t.Errorf("verdict = %+v, want a passing 80%%", got.Summary.Verdict)
	}
	if got.Summary.Verdict.Delta == nil || *got.Summary.Verdict.Delta != -20 {
		t.Errorf("delta = %v, want -20", got.Summary.Verdict.Delta)
	}
	if got.Summary.Verdict.Base == nil || got.Summary.Verdict.Base.Coverage != 100 {
		t.Errorf("base = %+v, want the 100%% baseline", got.Summary.Verdict.Base)
	}
	if got.Summary.Verdict.Reason == "" {
		t.Error("verdict carries no reason")
	}
	if got.Summary.Commit.SHA != "c2" || !got.Summary.Commit.IsDefault {
		t.Errorf("commit = %+v", got.Summary.Commit)
	}
	if got.Summary.LastUpload == nil {
		t.Error("summary carries no last upload")
	}
	// The trend reads oldest first and follows the branch, not the history.
	if len(got.Trend) != 2 || got.Trend[0].Coverage != 100 || got.Trend[1].Coverage != 80 {
		t.Errorf("trend = %+v, want main's two points oldest first", got.Trend)
	}
	if got.Files == nil || len(got.Files.Files) == 0 || !got.Files.HasBase {
		t.Fatalf("files = %+v, want the latest upload's rows against a baseline", got.Files)
	}
	row := got.Files.Files[0]
	if row.Path != "example.com/m/a.go" || row.Before == nil || *row.Before != 100 {
		t.Errorf("first file row = %+v, want a.go against its 100%% baseline", row)
	}
	if row.Uncovered == "" || !row.CoverageChanged {
		t.Errorf("file row lost its uncovered ranges or its change flag: %+v", row)
	}
	// The branch filter moves the summary, trend and files with it.
	feat := decodeJSON[repoPageDTO](t, get(f, "/api/ui/repos/bitbucket/acme/widgets?branch=feat"))
	if feat.TrendBranch != "feat" {
		t.Errorf("branch-filtered page = %+v", feat)
	}
	if len(feat.Trend) != 1 {
		t.Errorf("feat trend = %+v, want its single point", feat.Trend)
	}
}

// A commit uploaded in parts shows every part's files, not only the last
// part in: the files card merges the commit's parts the way its totals were
// merged, compares them with the baseline commit's parts merged alike, and
// links each file to the upload that carried it.
func TestAPIRepoFilesMergeEveryPart(t *testing.T) {
	f := newFixture(t, nil)
	up := func(commit, part, profile string) int64 {
		t.Helper()
		var res uploadResponse
		rec := doUpload(t, f, "secret-token", map[string]string{"commit": commit, "branch": "main", "part": part}, profile)
		if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil {
			t.Fatal(err)
		}
		return res.ID
	}
	up("c1", "backend", "mode: set\nexample.com/m/back.go:1.1,5.2 8 1\n")
	up("c1", "frontend", "mode: set\nexample.com/m/front.go:1.1,5.2 2 0\n")
	// shared.go is covered by the older part only, so the newer part's own
	// view of it would read 0%.
	back := up("c2", "backend", "mode: set\nexample.com/m/back.go:1.1,5.2 8 0\nexample.com/m/shared.go:1.1,2.2 2 1\n")
	front := up("c2", "frontend", "mode: set\nexample.com/m/front.go:1.1,5.2 2 1\nexample.com/m/shared.go:1.1,2.2 2 0\n")

	got := decodeJSON[repoPageDTO](t, get(f, "/api/ui/repos/bitbucket/acme/widgets"))
	if got.Files == nil || !got.Files.HasBase || !got.Files.Merged {
		t.Fatalf("files = %+v, want the commit's merged files against a baseline", got.Files)
	}
	rows := map[string]fileRowDTO{}
	for _, r := range got.Files.Files {
		rows[r.Path] = r
	}
	if len(rows) != 3 {
		t.Fatalf("files = %+v, want back.go, front.go and shared.go from both parts", got.Files.Files)
	}
	want := []struct {
		path      string
		upload    int64
		coverage  float64
		before    *float64
		isNewFile bool
	}{
		{"example.com/m/back.go", back, 0, new(float64(100)), false},
		{"example.com/m/front.go", front, 100, new(float64(0)), false},
		// Both parts report shared.go; a line either part ran is covered.
		{"example.com/m/shared.go", front, 100, nil, true},
	}
	for _, w := range want {
		r := rows[w.path]
		if r.UploadID != w.upload || r.Coverage != w.coverage || r.NewFile != w.isNewFile {
			t.Errorf("%s = upload %d %.1f%% new=%v, want upload %d %.1f%% new=%v",
				w.path, r.UploadID, r.Coverage, r.NewFile, w.upload, w.coverage, w.isNewFile)
		}
		if (r.Before == nil) != (w.before == nil) || (r.Before != nil && *r.Before != *w.before) {
			t.Errorf("%s before = %v, want %v", w.path, r.Before, w.before)
		}
	}

	// The merged source view agrees with the row it opens from; the
	// upload's own view still reads that upload alone.
	src := fmt.Sprintf("/api/ui/uploads/%d/files/example.com/m/shared.go", front)
	if m := decodeJSON[sourcePageDTO](t, get(f, src+"?parts=merged")); m.File.Coverage != 100 {
		t.Errorf("merged source view = %.1f%%, want the row's 100%%", m.File.Coverage)
	}
	if own := decodeJSON[sourcePageDTO](t, get(f, src)); own.File.Coverage != 0 {
		t.Errorf("upload's own source view = %.1f%%, want its own 0%%", own.File.Coverage)
	}
	// A file only another part carries is found through the merge too.
	backSrc := fmt.Sprintf("/api/ui/uploads/%d/files/example.com/m/back.go?parts=merged", front)
	if m := decodeJSON[sourcePageDTO](t, get(f, backSrc)); m.File.TotalStmts != 8 {
		t.Errorf("merged source view of back.go = %+v, want the backend part's file", m.File)
	}
	// It compares against the card's baseline commit, so its delta is the
	// row's move: back.go from 100% at c1 to 0%.
	u, err := f.store.Upload(t.Context(), front)
	if err != nil {
		t.Fatal(err)
	}
	if b := f.srv.commitBaseFileFor(t.Context(), f.repo, u, "example.com/m/back.go"); b == nil || b.Pct != 100 {
		t.Errorf("merged baseline of back.go = %+v, want c1's 100%%", b)
	}
}

// A repo with no uploads at all still answers with a whole page.
func TestAPIRepoPageWithoutReports(t *testing.T) {
	f := newFixture(t, nil)
	rec := get(f, "/api/ui/repos/bitbucket/acme/widgets")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	for _, want := range []string{`"summary":null`, `"files":null`, `"trend":[]`, `"branches":[]`, `"tests":null`} {
		if !strings.Contains(rec.Body.String(), want) {
			t.Errorf("empty repo page missing %s:\n%s", want, rec.Body)
		}
	}
	rec = get(f, "/api/ui/repo-uploads/bitbucket/acme/widgets")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"uploads":[]`) {
		t.Errorf("empty history = %d %s, want an empty list", rec.Code, rec.Body)
	}
}

// The history is the unfiltered uploads newest first, or one branch's.
func TestAPIRepoUploads(t *testing.T) {
	f := newFixture(t, nil)
	for _, u := range []struct{ commit, branch string }{{"c1", "main"}, {"f1", "feat"}, {"c2", "main"}} {
		doUpload(t, f, "secret-token", map[string]string{"commit": u.commit, "branch": u.branch}, testProfile)
	}

	all := decodeJSON[repoUploadsDTO](t, get(f, "/api/ui/repo-uploads/bitbucket/acme/widgets"))
	if shas := uploadSHAs(all.Uploads); !slices.Equal(shas, []string{"c2", "f1", "c1"}) {
		t.Errorf("history = %v, want every upload newest first", shas)
	}
	if all.HasOlder {
		t.Error("three uploads report older ones")
	}
	feat := decodeJSON[repoUploadsDTO](t, get(f, "/api/ui/repo-uploads/bitbucket/acme/widgets?branch=feat"))
	if shas := uploadSHAs(feat.Uploads); !slices.Equal(shas, []string{"f1"}) {
		t.Errorf("feat history = %v, want its one upload", shas)
	}
	if rec := get(f, "/api/ui/repo-uploads/bitbucket/acme/nope"); rec.Code != http.StatusNotFound {
		t.Errorf("unknown repo = %d, want 404", rec.Code)
	}
}

// The page is whatever the URL says. One past the end is an empty page
// however large its number, and one that is not a page at all is the
// first. strconv.Atoi answers a number too large for an int with the
// largest int, and ten times a page near it wrapped: below zero, to an
// offset no store runs (Postgres: "OFFSET must not be negative"), which
// made the request a 500, or round to a small offset, which answered with
// rows from the middle of the history.
func TestAPIRepoUploadsPageOutOfRange(t *testing.T) {
	f := newFixture(t, nil)
	for i := range 5 {
		u := &store.Upload{RepoID: f.repo.ID, CommitSHA: fmt.Sprintf("c%d", i), Branch: "main", Format: "go"}
		if err := f.store.CreateUpload(t.Context(), u, nil); err != nil {
			t.Fatal(err)
		}
	}
	history := func(query string) repoUploadsDTO {
		t.Helper()
		rec := get(f, "/api/ui/repo-uploads/bitbucket/acme/widgets?"+query)
		if rec.Code != http.StatusOK {
			t.Fatalf("?%s: status = %d, body = %s", query, rec.Code, rec.Body)
		}
		return decodeJSON[repoUploadsDTO](t, rec)
	}

	lastPage := math.MaxInt / uploadsPageSize // the last whose offset is an int
	for _, page := range []string{
		"1",
		strconv.Itoa(lastPage),
		strconv.Itoa(lastPage + 1), // times ten, below zero
		strconv.Itoa(math.MaxInt),
		"1844674407370955162", // times ten, 4 where an int has 64 bits
		"99999999999999999999",
	} {
		for _, query := range []string{"page=" + page, "branch=main&page=" + page} {
			if got := history(query); len(got.Uploads) != 0 || got.HasOlder {
				t.Errorf("?%s = %v, older=%v; want an empty page with nothing older", query, uploadSHAs(got.Uploads), got.HasOlder)
			}
		}
	}
	for _, page := range []string{"", "0", "-1", "-99999999999999999999", "two", "1e3"} {
		if got := uploadSHAs(history("page=" + page).Uploads); !slices.Equal(got, []string{"c4", "c3", "c2", "c1", "c0"}) {
			t.Errorf("?page=%s = %v, want the first page", page, got)
		}
	}
}

func uploadSHAs(rows []uploadRowDTO) []string {
	shas := make([]string, len(rows))
	for i, u := range rows {
		shas[i] = u.SHA
	}
	return shas
}

// On an open instance the settings pages do not exist (signedIn), so no
// repo offers the button, tracked workspace or not.
func TestAPIRepoSettingsButtonOnOpenInstance(t *testing.T) {
	for _, tc := range []struct {
		name      string
		connected map[string]string
	}{
		{"untracked", nil},
		{"tracked", map[string]string{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t, tc.connected)
			got := decodeJSON[repoPageDTO](t, get(f, "/api/ui/repos/bitbucket/acme/widgets"))
			if got.Repo.CanSettings {
				t.Error("can_settings on an open instance, whose settings page is a 404")
			}
			if rec := get(f, "/api/ui/repo-settings/bitbucket/acme/widgets"); rec.Code != http.StatusNotFound {
				t.Errorf("repo settings = %d, want the open instance's 404", rec.Code)
			}
		})
	}
}

// The repo page lists the slowest tests of the selected branch's latest
// tested commit, every part together, whether or not it has coverage.
func TestAPIRepoSlowestTests(t *testing.T) {
	f := newFixture(t, nil)
	ctx := t.Context()
	replace := func(commit, branch, part string, cases ...store.TestCase) {
		t.Helper()
		run := &store.TestRun{RepoID: f.repo.ID, CommitSHA: commit, Branch: branch, Part: part}
		if err := f.store.ReplaceTestRun(ctx, run, cases); err != nil {
			t.Fatal(err)
		}
	}
	replace("c1", "main", "unit",
		store.TestCase{Suite: "store", Name: "TestQuick", Duration: 1500 * time.Microsecond, Outcome: store.TestPassed},
		store.TestCase{Suite: "store", Name: "TestBroken", Duration: 2 * time.Second, Outcome: store.TestFailed, Message: "boom"},
		store.TestCase{Suite: "store", Name: "TestLater", Outcome: store.TestSkipped},
	)
	replace("c1", "main", "e2e", store.TestCase{Suite: "checkout", Name: "pays", Duration: 9 * time.Second, Outcome: store.TestPassed})
	replace("f1", "feat", "unit", store.TestCase{Suite: "feat", Name: "TestNew", Duration: time.Second, Outcome: store.TestPassed})

	page := decodeJSON[repoPageDTO](t, get(f, "/api/ui/repos/bitbucket/acme/widgets"))
	if page.Tests == nil {
		t.Fatal("tests = null, want the main branch's")
	}
	got := *page.Tests
	got.At = time.Time{}
	want := testsDTO{SHA: "c1", Parts: 2, Total: 4, Failed: 1, Skipped: 1, Slowest: []testCaseDTO{
		{Suite: "checkout", Name: "pays", DurationMS: 9000, Outcome: "passed"},
		{Suite: "store", Name: "TestBroken", DurationMS: 2000, Outcome: "failed"},
		{Suite: "store", Name: "TestQuick", DurationMS: 1.5, Outcome: "passed"},
		{Suite: "store", Name: "TestLater", DurationMS: 0, Outcome: "skipped"},
	}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("tests =\n%+v\nwant\n%+v", got, want)
	}
	// A failure's message stays out of the page.
	if body := get(f, "/api/ui/repos/bitbucket/acme/widgets").Body.String(); strings.Contains(body, "boom") {
		t.Error("the repo page carries a failure message")
	}
	// The branch filter moves the section with the rest of the page.
	if page := decodeJSON[repoPageDTO](t, get(f, "/api/ui/repos/bitbucket/acme/widgets?branch=feat")); page.Tests == nil || page.Tests.SHA != "f1" {
		t.Errorf("feat tests = %+v, want f1's", page.Tests)
	}
	if page := decodeJSON[repoPageDTO](t, get(f, "/api/ui/repos/bitbucket/acme/widgets?branch=nope")); page.Tests != nil {
		t.Errorf("untested branch tests = %+v, want null", page.Tests)
	}
}
