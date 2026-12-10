package storetest

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/gocov/gocov/internal/diffcov"
	"github.com/gocov/gocov/internal/profile"
	"github.com/gocov/gocov/internal/store"
)

func commitReportLifecycle(t *testing.T, newStore func(*testing.T) store.Store) {
	st := newStore(t)
	ctx := t.Context()

	repo := &store.Repo{Forge: "bitbucket", Slug: "acme/widgets", Token: "tok", DefaultBranch: "main"}
	if err := st.CreateRepo(ctx, repo); err != nil {
		t.Fatal(err)
	}

	mkUpload := func(commit, part string, count int) *store.Upload {
		t.Helper()
		u := &store.Upload{RepoID: repo.ID, CommitSHA: commit, Branch: "main", Format: "go", Part: part}
		files := []*store.UploadFile{{Path: "a.go", Blocks: []profile.Block{
			{StartLine: 1, EndLine: 2, NumStmts: 1, Count: count},
		}}}
		if err := st.CreateUpload(ctx, u, files); err != nil {
			t.Fatal(err)
		}
		return u
	}

	// Two parts, plus a re-upload of one part that must supersede its
	// predecessor in LatestUploadsPerPart.
	mkUpload("c1", "backend", 0)
	be2 := mkUpload("c1", "backend", 1)
	fe := mkUpload("c1", "frontend", 1)
	parts, err := st.LatestUploadsPerPart(ctx, repo.ID, "c1")
	if err != nil {
		t.Fatal(err)
	}
	if len(parts) != 2 {
		t.Fatalf("latest per part = %d uploads, want 2 (backend superseded)", len(parts))
	}
	got := map[string]int64{}
	for _, p := range parts {
		got[p.Part] = p.ID
	}
	if got["backend"] != be2.ID || got["frontend"] != fe.ID {
		t.Errorf("latest per part = %v, want newest backend %d and frontend %d", got, be2.ID, fe.ID)
	}

	// Upsert creates, then replaces in place preserving id and created_at.
	dc := &diffcov.Result{Files: []diffcov.FileCoverage{{Path: "a.go", CoveredLines: 1, TotalLines: 2, UncoveredLines: []int{9}}}, CoveredLines: 1, TotalLines: 2}
	cr := &store.CommitReport{RepoID: repo.ID, CommitSHA: "c1", Branch: "main", PRID: "7",
		TotalPct: 50, CoveredStmts: 1, TotalStmts: 2, DiffCoverage: dc, PartCount: 2}
	if err := st.UpsertCommitReport(ctx, cr); err != nil {
		t.Fatal(err)
	}
	if cr.ID == 0 || cr.CreatedAt.IsZero() {
		t.Fatalf("upsert did not fill ID/CreatedAt: %+v", cr)
	}
	firstID, firstCreated := cr.ID, cr.CreatedAt
	cr2 := &store.CommitReport{RepoID: repo.ID, CommitSHA: "c1", Branch: "main",
		TotalPct: 80, CoveredStmts: 8, TotalStmts: 10, PartCount: 2}
	if err := st.UpsertCommitReport(ctx, cr2); err != nil {
		t.Fatal(err)
	}
	if cr2.ID != firstID || !cr2.CreatedAt.Equal(firstCreated) {
		t.Errorf("upsert changed id/created_at: id %d→%d", firstID, cr2.ID)
	}

	// Round trip: latest values win, diff_coverage cleared to nil.
	round, err := st.CommitReport(ctx, repo.ID, "c1")
	if err != nil {
		t.Fatal(err)
	}
	if round.TotalPct != 80 || round.CoveredStmts != 8 || round.DiffCoverage != nil {
		t.Errorf("round trip = %+v, want 80%% 8/10 nil diff", round)
	}

	// Baseline selection: a passing report on another commit, skipping the
	// excluded commit and gate-failing reports.
	if err := st.UpsertCommitReport(ctx, &store.CommitReport{RepoID: repo.ID, CommitSHA: "c2", Branch: "main", TotalPct: 90, PartCount: 1}); err != nil {
		t.Fatal(err)
	}
	if err := st.UpsertCommitReport(ctx, &store.CommitReport{RepoID: repo.ID, CommitSHA: "c3", Branch: "main", TotalPct: 10, GateFailed: true, PartCount: 1}); err != nil {
		t.Fatal(err)
	}
	if latest, err := latestReports(ctx, st, []int64{repo.ID}); err != nil || latest[repo.ID] == nil || latest[repo.ID].CommitSHA != "c3" {
		t.Errorf("latest report = %v, %v (want c3, the newest)", latest, err)
	}
	// Excluding c2 and skipping the failed c3 leaves c1 as the baseline.
	base, err := st.LatestPassedCommitReport(ctx, repo.ID, "main", 0, "c2")
	if err != nil || base.CommitSHA != "c1" {
		t.Errorf("passed baseline excluding c2 = %v, %v (want c1)", base, err)
	}
	// Bounded by c2's report, only c1 came before it: c3 came after.
	c2, err := st.CommitReport(ctx, repo.ID, "c2")
	if err != nil {
		t.Fatal(err)
	}
	if base, err := st.LatestPassedCommitReport(ctx, repo.ID, "main", c2.ID, ""); err != nil || base.CommitSHA != "c1" {
		t.Errorf("passed baseline before c2 = %v, %v (want c1)", base, err)
	}
	// The trend lists reports newest first.
	list, err := st.ListBranchCommitReports(ctx, repo.ID, "main", 0)
	if err != nil || len(list) != 3 || list[0].CommitSHA != "c3" {
		t.Errorf("branch reports = %+v (err %v)", list, err)
	}

	// DeleteRepo cascades to commit reports.
	if err := st.DeleteRepo(ctx, repo.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := st.CommitReport(ctx, repo.ID, "c1"); !errors.Is(err, store.ErrNotFound) {
		t.Error("commit report survived repo deletion")
	}
}

func pushLease(t *testing.T, newStore func(*testing.T) store.Store) {
	st := newStore(t)
	ctx := t.Context()
	repo := &store.Repo{Forge: "bitbucket", Slug: "acme/widgets", Token: "tok", DefaultBranch: "main"}
	if err := st.CreateRepo(ctx, repo); err != nil {
		t.Fatal(err)
	}
	report := func(sha string) {
		t.Helper()
		if err := st.UpsertCommitReport(ctx, &store.CommitReport{RepoID: repo.ID, CommitSHA: sha, Branch: "main", PartCount: 1}); err != nil {
			t.Fatal(err)
		}
	}
	// upload lands one upload of the commit; its id is the version a push
	// of it claims at.
	upload := func(sha string) int64 {
		t.Helper()
		u := &store.Upload{RepoID: repo.ID, CommitSHA: sha, Branch: "main", Part: "default", Format: "go"}
		if err := st.CreateUpload(ctx, u, nil); err != nil {
			t.Fatal(err)
		}
		return u.ID
	}
	claim := func(sha string, v int64, lease time.Duration, want store.PushClaim) time.Time {
		t.Helper()
		got, until, err := st.ClaimPush(ctx, repo.ID, sha, v, lease)
		if err != nil || got != want {
			t.Fatalf("claim %s v%d = %v, %v; want %v", sha, v, got, err, want)
		}
		if (got == store.PushClaimed) == until.IsZero() {
			t.Fatalf("claim %s v%d = %v with lease %v", sha, v, got, until)
		}
		return until
	}
	finish := func(sha string, v int64, lease time.Time, pushed, wantAgain bool) {
		t.Helper()
		again, err := st.FinishPush(ctx, repo.ID, sha, v, lease, pushed)
		if err != nil || again != wantAgain {
			t.Fatalf("finish %s v%d = %v, %v; want again=%v", sha, v, again, err, wantAgain)
		}
	}
	const long = time.Minute

	// Nothing to push before the report exists.
	claim("c1", 1, long, store.PushSuperseded)
	report("c1")

	// A version pushes only if it is at least the last one that landed.
	u1 := upload("c1")
	finish("c1", u1, claim("c1", u1, long, store.PushClaimed), true, false)
	finish("c1", u1, claim("c1", u1, long, store.PushClaimed), true, false) // a re-upload may re-push

	// A newer upload of the commit sends the push round again.
	u2 := upload("c1")
	finish("c1", u1, claim("c1", u1, long, store.PushClaimed), true, true)
	finish("c1", u2, claim("c1", u2, long, store.PushClaimed), true, false)
	claim("c1", u1, long, store.PushSuperseded) // an older push arriving late

	// An upload arriving while a push holds the lease queues behind it,
	// and the holder is told to go round again.
	l2 := claim("c1", u2, long, store.PushClaimed)
	u3 := upload("c1")
	claim("c1", u3, long, store.PushQueued)
	finish("c1", u2, l2, true, true)
	finish("c1", u3, claim("c1", u3, long, store.PushClaimed), true, false)

	// A failed push records nothing, so a later part retries.
	u4 := upload("c1")
	finish("c1", u4, claim("c1", u4, long, store.PushClaimed), false, false)
	finish("c1", u3, claim("c1", u3, long, store.PushClaimed), true, true)

	// A lapsed lease is free: a push whose task died blocks the commit for
	// its lease at most. The dead holder's late finish leaves the new
	// lease alone, is not told to go round, and its version still counts.
	report("c2")
	v1 := upload("c2")
	l1 := claim("c2", v1, 20*time.Millisecond, store.PushClaimed)
	time.Sleep(60 * time.Millisecond)
	v2 := upload("c2")
	lv2 := claim("c2", v2, long, store.PushClaimed)
	finish("c2", v1, l1, true, false)
	claim("c2", v2, long, store.PushQueued) // the new holder's lease survived
	finish("c2", v2, lv2, true, false)
	claim("c2", v1, long, store.PushSuperseded) // v2 landed

	// Concurrent claims: exactly one holds the lease, every other queues.
	report("c4")
	w := upload("c4")
	var mu sync.Mutex
	got := map[store.PushClaim]int{}
	var lease time.Time
	var wg sync.WaitGroup
	for range 5 {
		wg.Go(func() {
			c, until, err := st.ClaimPush(ctx, repo.ID, "c4", w, long)
			if err != nil {
				t.Error(err)
				return
			}
			mu.Lock()
			defer mu.Unlock()
			got[c]++
			if c == store.PushClaimed {
				lease = until
			}
		})
	}
	wg.Wait()
	if got[store.PushClaimed] != 1 || got[store.PushQueued] != 4 {
		t.Fatalf("concurrent claims = %v, want one claimed and four queued", got)
	}
	finish("c4", w, lease, true, false)
}

// The default branch's history leaves PR-build reports out — in
// the latest default-branch report (the badge, the dashboard) and
// ListBranchCommitReports (the trend, the repo page) — and
// LatestPassedCommitReport does the same for the delta/gate baseline: a
// fork PR whose head branch is named like the default branch must feed
// none of them. On a feature branch a PR's builds are its history.
func commitReportsExcludePRBuilds(t *testing.T, newStore func(*testing.T) store.Store) {
	st := newStore(t)
	ctx := t.Context()

	repo := &store.Repo{Forge: "github", Slug: "acme/widgets", Token: "tok", DefaultBranch: "main"}
	if err := st.CreateRepo(ctx, repo); err != nil {
		t.Fatal(err)
	}
	branchReport := &store.CommitReport{RepoID: repo.ID, CommitSHA: "c1", Branch: "main", TotalPct: 80}
	if err := st.UpsertCommitReport(ctx, branchReport); err != nil {
		t.Fatal(err)
	}
	prReport := &store.CommitReport{RepoID: repo.ID, CommitSHA: "c2", Branch: "main", PRID: "42", TotalPct: 10}
	if err := st.UpsertCommitReport(ctx, prReport); err != nil {
		t.Fatal(err)
	}

	latestMain, err := latestReports(ctx, st, []int64{repo.ID})
	if err != nil {
		t.Fatal(err)
	}
	if got := latestMain[repo.ID]; got == nil || got.CommitSHA != "c1" {
		t.Errorf("latest default-branch report = %+v, want c1", got)
	}
	featReport := &store.CommitReport{RepoID: repo.ID, CommitSHA: "f1", Branch: "feat", PRID: "7", TotalPct: 50}
	if err := st.UpsertCommitReport(ctx, featReport); err != nil {
		t.Fatal(err)
	}
	for branch, want := range map[string][]string{"main": {"c1"}, "feat": {"f1"}} {
		reports, err := st.ListBranchCommitReports(ctx, repo.ID, branch, 0)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, cr := range reports {
			got = append(got, cr.CommitSHA)
		}
		if !slices.Equal(got, want) {
			t.Errorf("ListBranchCommitReports(%s) = %v, want %v", branch, got, want)
		}
	}
	base, err := st.LatestPassedCommitReport(ctx, repo.ID, "main", 0, "c3")
	if err != nil {
		t.Fatal(err)
	}
	if base.CommitSHA != "c1" {
		t.Errorf("baseline = %s, want c1 (PR report must not be the baseline)", base.CommitSHA)
	}
}

// BranchBuild finds a branch's own build of a commit: its newest upload
// of the commit on that branch, PR builds — a fork's "main" among them —
// not counting. The recompute reads it to keep a default-branch commit on
// its branch (core.Pipeline.Recompute).
func branchBuild(t *testing.T, newStore func(*testing.T) store.Store) {
	st := newStore(t)
	ctx := t.Context()
	repo := &store.Repo{Forge: "bitbucket", Slug: "acme/widgets", Token: "tok", DefaultBranch: "main"}
	if err := st.CreateRepo(ctx, repo); err != nil {
		t.Fatal(err)
	}
	ids := map[string]int64{}
	for _, u := range []*store.Upload{
		{CommitSHA: "c1", Branch: "main", Part: "backend"},
		{CommitSHA: "c1", Branch: "main", Part: "frontend"},
		{CommitSHA: "c1", Branch: "feat", PRID: "7"},
		{CommitSHA: "f1", Branch: "feat", PRID: "7"},
		{CommitSHA: "k1", Branch: "main", PRID: "3"},
	} {
		u.RepoID, u.Format = repo.ID, "go"
		if err := st.CreateUpload(ctx, u, nil); err != nil {
			t.Fatal(err)
		}
		ids[u.CommitSHA+"@"+u.Branch+"#"+u.PRID] = u.ID
	}
	for _, tc := range []struct {
		commit, branch string
		want           int64
	}{
		{"c1", "main", ids["c1@main#"]}, // the newer of main's two
		{"c1", "feat", 0},               // only its PR built it there
		{"f1", "main", 0},
		{"k1", "main", 0}, // a PR build under main's name
		{"zz", "main", 0},
	} {
		err := st.WithCommitReportTx(ctx, repo.ID, tc.commit, func(ctx context.Context, tx store.CommitTx) error {
			got, err := tx.BranchBuild(ctx, repo.ID, tc.commit, tc.branch)
			if err == nil && got != tc.want {
				t.Errorf("BranchBuild(%s, %s) = %d, want %d", tc.commit, tc.branch, got, tc.want)
			}
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}

// ReportUploads is the commit's own latest upload of each part plus the
// uploads of earlier commits its report carries forward — read from the
// store and through the commit's transaction alike — and a carried part
// the commit then uploads itself is its own, never counted twice.
func reportUploadsCarried(t *testing.T, newStore func(*testing.T) store.Store) {
	st := newStore(t)
	ctx := t.Context()
	repo := &store.Repo{Forge: "github", Slug: "acme/widgets", Token: "tok", DefaultBranch: "main"}
	if err := st.CreateRepo(ctx, repo); err != nil {
		t.Fatal(err)
	}
	up := func(commit, part string) *store.Upload {
		t.Helper()
		u := &store.Upload{RepoID: repo.ID, CommitSHA: commit, Branch: "main", Format: "go", Part: part}
		if err := st.CreateUpload(ctx, u, nil); err != nil {
			t.Fatal(err)
		}
		return u
	}
	api1, web1 := up("c1", "api"), up("c1", "web")
	web2 := up("c2", "web")
	ids := func(ups []*store.Upload) []int64 {
		out := make([]int64, len(ups))
		for i, u := range ups {
			out[i] = u.ID
		}
		return out
	}
	read := func(commit string, want ...int64) {
		t.Helper()
		got, err := st.ReportUploads(ctx, repo.ID, commit)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(ids(got), want) {
			t.Errorf("ReportUploads(%s) = %v, want %v", commit, ids(got), want)
		}
		err = st.WithCommitReportTx(ctx, repo.ID, commit, func(ctx context.Context, tx store.CommitTx) error {
			got, err := tx.ReportUploads(ctx, repo.ID, commit)
			if err == nil && !slices.Equal(ids(got), want) {
				t.Errorf("tx ReportUploads(%s) = %v, want %v", commit, ids(got), want)
			}
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}

	// No report yet: the commit's own parts.
	read("c2", web2.ID)
	read("c1", api1.ID, web1.ID)

	cr := &store.CommitReport{RepoID: repo.ID, CommitSHA: "c2", Branch: "main", PartCount: 2, CarriedUploadIDs: []int64{api1.ID}}
	if err := st.UpsertCommitReport(ctx, cr); err != nil {
		t.Fatal(err)
	}
	got, err := st.CommitReport(ctx, repo.ID, "c2")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got.CarriedUploadIDs, []int64{api1.ID}) {
		t.Errorf("carried uploads round trip: %v", got.CarriedUploadIDs)
	}
	read("c2", api1.ID, web2.ID)

	// c2's own api upload supersedes the carried one before the recompute
	// rewrites the report.
	api2 := up("c2", "api")
	read("c2", web2.ID, api2.ID)

	cr.CarriedUploadIDs = nil
	if err := st.UpsertCommitReport(ctx, cr); err != nil {
		t.Fatal(err)
	}
	if got, err = st.CommitReport(ctx, repo.ID, "c2"); err != nil || got.CarriedUploadIDs != nil {
		t.Errorf("carried uploads not cleared: %v, %v", got, err)
	}
}

// CarrySources finds each part in the newest reports on a branch first
// seen before the commit's, whatever their verdict: a report's own latest
// upload of the part, or the one it carried, its own first. PR-build
// reports are a feature branch's own history but never the default
// branch's.
func carrySources(t *testing.T, newStore func(*testing.T) store.Store) {
	st := newStore(t)
	ctx := t.Context()
	repo := &store.Repo{Forge: "github", Slug: "acme/widgets", Token: "tok", DefaultBranch: "main"}
	if err := st.CreateRepo(ctx, repo); err != nil {
		t.Fatal(err)
	}
	ids := map[string]int64{}
	commit := func(sha, branch, prID string, failed bool, carried []string, parts ...string) {
		t.Helper()
		for _, part := range parts {
			u := &store.Upload{RepoID: repo.ID, CommitSHA: sha, Branch: branch, PRID: prID, Format: "go", Part: part}
			if err := st.CreateUpload(ctx, u, nil); err != nil {
				t.Fatal(err)
			}
			ids[sha+"/"+part] = u.ID // a part uploaded twice keeps its latest
		}
		cr := &store.CommitReport{RepoID: repo.ID, CommitSHA: sha, Branch: branch, PRID: prID, GateFailed: failed}
		for _, c := range carried {
			cr.CarriedUploadIDs = append(cr.CarriedUploadIDs, ids[c])
		}
		if err := st.UpsertCommitReport(ctx, cr); err != nil {
			t.Fatal(err)
		}
	}
	commit("m1", "main", "", false, nil, "api", "web")
	commit("m2", "main", "", true, []string{"m1/api"}, "web")
	commit("m3", "main", "", false, nil, "api", "api")
	commit("fork", "main", "9", false, nil, "api", "web", "e2e")
	commit("f1", "feat", "7", false, nil, "e2e")
	commit("f2", "feat", "", false, nil, "web")
	commit("both", "dual", "", false, []string{"m1/api"}, "api")

	for _, tc := range []struct {
		name, branch, commit string
		parts                []string
		depth                int
		want                 []string
	}{
		{"newest report with each part, never the fork's", "main", "new", []string{"api", "web", "e2e"}, 10, []string{"m3/api", "m2/web"}},
		{"depth bounds the walk", "main", "new", []string{"api", "web"}, 1, []string{"m3/api"}},
		{"only what came before the commit's report; carried and failing count", "main", "m3", []string{"api", "web"}, 10, []string{"m1/api", "m2/web"}},
		{"a feature branch's PR builds count", "feat", "new", []string{"e2e", "web"}, 10, []string{"f1/e2e", "f2/web"}},
		{"the commit itself is not its history", "feat", "f2", []string{"web"}, 10, nil},
		{"a report's own upload beats the one it carried", "dual", "new", []string{"api"}, 10, []string{"both/api"}},
		{"a branch with no reports", "other", "new", []string{"api"}, 10, nil},
	} {
		var want []int64
		for _, w := range tc.want {
			want = append(want, ids[w])
		}
		slices.Sort(want)
		check := func(via string, got []*store.Upload, err error) {
			t.Helper()
			if err != nil {
				t.Fatalf("%s: %s: %v", tc.name, via, err)
			}
			var gotIDs []int64
			for _, u := range got {
				gotIDs = append(gotIDs, u.ID)
			}
			slices.Sort(gotIDs)
			if !slices.Equal(gotIDs, want) {
				t.Errorf("%s: %s CarrySources = %v, want %v (%v)", tc.name, via, gotIDs, want, tc.want)
			}
		}
		got, err := st.CarrySources(ctx, repo.ID, tc.branch, tc.commit, tc.parts, tc.depth)
		check("store", got, err)
		err = st.WithCommitReportTx(ctx, repo.ID, tc.commit, func(ctx context.Context, tx store.CommitTx) error {
			got, err := tx.CarrySources(ctx, repo.ID, tc.branch, tc.commit, tc.parts, tc.depth)
			check("tx", got, err)
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}

// DefaultBranchReports at limit 1 reads each repo's newest report on its own
// default branch; a repo without one is simply absent.
func defaultBranchReportsLatest(t *testing.T, newStore func(*testing.T) store.Store) {
	st := newStore(t)
	ctx := t.Context()
	a := &store.Repo{Forge: "github", Slug: "acme/a", Token: "ta", DefaultBranch: "main"}
	b := &store.Repo{Forge: "github", Slug: "acme/b", Token: "tb", DefaultBranch: "trunk"}
	c := &store.Repo{Forge: "github", Slug: "acme/c", Token: "tc", DefaultBranch: "main"}
	for _, r := range []*store.Repo{a, b, c} {
		if err := st.CreateRepo(ctx, r); err != nil {
			t.Fatal(err)
		}
	}
	for _, cr := range []*store.CommitReport{
		{RepoID: a.ID, CommitSHA: "a1", Branch: "main", TotalPct: 10},
		{RepoID: a.ID, CommitSHA: "a2", Branch: "main", TotalPct: 20},
		{RepoID: a.ID, CommitSHA: "a3", Branch: "feat", TotalPct: 30},
		{RepoID: b.ID, CommitSHA: "b1", Branch: "trunk", TotalPct: 40},
		{RepoID: b.ID, CommitSHA: "b2", Branch: "main", TotalPct: 50},
		{RepoID: c.ID, CommitSHA: "c1", Branch: "feat", TotalPct: 60},
	} {
		cr.PartCount = 1
		if err := st.UpsertCommitReport(ctx, cr); err != nil {
			t.Fatal(err)
		}
	}
	got, err := latestReports(ctx, st, []int64{a.ID, b.ID, c.ID, 999})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[a.ID] == nil || got[a.ID].CommitSHA != "a2" || got[b.ID] == nil || got[b.ID].CommitSHA != "b1" {
		t.Errorf("latest default-branch reports = %v, want a2 for acme/a and b1 for acme/b only", got)
	}
}

// DefaultBranchReports reads each repo's default-branch history — no other
// branch, no PR builds, newest first, capped per repo — in one call, and
// leaves diff coverage unloaded.
func defaultBranchReports(t *testing.T, newStore func(*testing.T) store.Store) {
	st := newStore(t)
	ctx := t.Context()
	a := &store.Repo{Forge: "github", Slug: "acme/a", Token: "ta", DefaultBranch: "main"}
	b := &store.Repo{Forge: "github", Slug: "acme/b", Token: "tb", DefaultBranch: "trunk"}
	c := &store.Repo{Forge: "github", Slug: "acme/c", Token: "tc", DefaultBranch: "main"}
	for _, r := range []*store.Repo{a, b, c} {
		if err := st.CreateRepo(ctx, r); err != nil {
			t.Fatal(err)
		}
	}
	dc := &diffcov.Result{CoveredLines: 1, TotalLines: 2}
	for _, cr := range []*store.CommitReport{
		{RepoID: a.ID, CommitSHA: "a1", Branch: "main", DiffCoverage: dc},
		{RepoID: a.ID, CommitSHA: "a2", Branch: "main"},
		{RepoID: a.ID, CommitSHA: "a3", Branch: "main"},
		{RepoID: a.ID, CommitSHA: "ap", Branch: "main", PRID: "7"},
		{RepoID: a.ID, CommitSHA: "af", Branch: "feat"},
		{RepoID: b.ID, CommitSHA: "b1", Branch: "trunk"},
		{RepoID: c.ID, CommitSHA: "c1", Branch: "feat"},
	} {
		cr.PartCount = 1
		if err := st.UpsertCommitReport(ctx, cr); err != nil {
			t.Fatal(err)
		}
	}
	shas := func(reports []*store.CommitReport) []string {
		var out []string
		for _, cr := range reports {
			out = append(out, cr.CommitSHA)
		}
		return out
	}
	got, err := st.DefaultBranchReports(ctx, []int64{a.ID, b.ID, c.ID, 999}, 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || !slices.Equal(shas(got[a.ID]), []string{"a3", "a2"}) || !slices.Equal(shas(got[b.ID]), []string{"b1"}) {
		t.Errorf("DefaultBranchReports = a:%v b:%v (%d repos), want a3,a2 and b1 only", shas(got[a.ID]), shas(got[b.ID]), len(got))
	}
	all, err := st.DefaultBranchReports(ctx, []int64{a.ID}, 0)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(shas(all[a.ID]), []string{"a3", "a2", "a1"}) {
		t.Errorf("uncapped = %v, want a3,a2,a1", shas(all[a.ID]))
	}
	for _, cr := range all[a.ID] {
		if cr.DiffCoverage != nil {
			t.Errorf("%s carries diff coverage; it is not loaded", cr.CommitSHA)
		}
	}
}

// DefaultBranchStandings reads each repo's standing at each moment: the
// newest default-branch report first seen by then — never a later one, a PR
// build or another branch's — nothing for a repo that had none yet, and the
// one before when nothing landed in between. The moments are the reports'
// own created_at as UpsertCommitReport set them, so the test holds whichever
// clock stamped them.
func defaultBranchStandings(t *testing.T, newStore func(*testing.T) store.Store) {
	st := newStore(t)
	ctx := t.Context()
	a := &store.Repo{Forge: "github", Slug: "acme/a", Token: "ta", DefaultBranch: "main"}
	b := &store.Repo{Forge: "github", Slug: "acme/b", Token: "tb", DefaultBranch: "trunk"}
	for _, r := range []*store.Repo{a, b} {
		if err := st.CreateRepo(ctx, r); err != nil {
			t.Fatal(err)
		}
	}
	seen := map[string]time.Time{}
	for _, cr := range []*store.CommitReport{
		{RepoID: a.ID, CommitSHA: "a1", Branch: "main", DiffCoverage: &diffcov.Result{CoveredLines: 1, TotalLines: 2}},
		{RepoID: a.ID, CommitSHA: "a2", Branch: "main"},
		{RepoID: b.ID, CommitSHA: "b1", Branch: "trunk"},
		{RepoID: a.ID, CommitSHA: "a3", Branch: "main"},
		// Newer than every report above, and never anyone's standing.
		{RepoID: a.ID, CommitSHA: "ap", Branch: "main", PRID: "7"},
		{RepoID: a.ID, CommitSHA: "af", Branch: "feat"},
	} {
		cr.PartCount = 1
		if err := st.UpsertCommitReport(ctx, cr); err != nil {
			t.Fatal(err)
		}
		seen[cr.CommitSHA] = cr.CreatedAt
		// Apart by more than a timestamp's resolution, so "by then" is
		// never a tie and a moment fits between any two.
		time.Sleep(2 * time.Millisecond)
	}
	before := seen["a1"].Add(-time.Millisecond)
	later := time.Now().Add(time.Hour)
	for _, tc := range []struct {
		name string
		at   []time.Time
		want map[int64][]string // "" where a repo had no report yet
	}{
		{"no moments", nil, map[int64][]string{}},
		{"before any report", []time.Time{before}, map[int64][]string{}},
		{"one report at a time", []time.Time{before, seen["a1"], seen["b1"], seen["b1"].Add(time.Millisecond), later},
			map[int64][]string{a.ID: {"", "a1", "a2", "a2", "a3"}, b.ID: {"", "", "b1", "b1", "b1"}}},
		{"two in one step", []time.Time{before, seen["b1"], later},
			map[int64][]string{a.ID: {"", "a2", "a3"}, b.ID: {"", "b1", "b1"}}},
		{"a standing at the first", []time.Time{seen["a2"], later},
			map[int64][]string{a.ID: {"a2", "a3"}, b.ID: {"", "b1"}}},
	} {
		got, err := st.DefaultBranchStandings(ctx, []int64{a.ID, b.ID, 999}, tc.at)
		if err != nil {
			t.Fatal(err)
		}
		shas := map[int64][]string{}
		for id, standings := range got {
			for _, cr := range standings {
				sha := ""
				if cr != nil {
					sha = cr.CommitSHA
					if cr.DiffCoverage != nil {
						t.Errorf("%s carries diff coverage; it is not loaded", cr.CommitSHA)
					}
				}
				shas[id] = append(shas[id], sha)
			}
		}
		if !maps.EqualFunc(shas, tc.want, slices.Equal[[]string]) {
			t.Errorf("%s: standings = %v, want %v", tc.name, shas, tc.want)
		}
	}
}

// latestReports is DefaultBranchReports at limit 1, keyed to the one
// report each repo has: the read the badge and the dashboard previews make.
func latestReports(ctx context.Context, st store.Store, repoIDs []int64) (map[int64]*store.CommitReport, error) {
	reports, err := st.DefaultBranchReports(ctx, repoIDs, 1)
	if err != nil {
		return nil, err
	}
	latest := map[int64]*store.CommitReport{}
	for id, rs := range reports {
		if len(rs) != 1 {
			return nil, fmt.Errorf("repo %d: %d reports at limit 1", id, len(rs))
		}
		latest[id] = rs[0]
	}
	return latest, nil
}
