package storetest

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"testing"

	"github.com/gocov/gocov/internal/diffcov"
	"github.com/gocov/gocov/internal/profile"
	"github.com/gocov/gocov/internal/store"
)

func uploadLifecycle(t *testing.T, newStore func(*testing.T) store.Store) {
	st := newStore(t)
	ctx := t.Context()

	repo := &store.Repo{Forge: "bitbucket", Slug: "acme/widgets", Token: "tok", DefaultBranch: "main"}
	if err := st.CreateRepo(ctx, repo); err != nil {
		t.Fatal(err)
	}

	blocks := []profile.Block{
		{StartLine: 1, StartCol: 1, EndLine: 5, EndCol: 2, NumStmts: 3, Count: 1},
		{StartLine: 7, StartCol: 1, EndLine: 9, EndCol: 2, NumStmts: 2, Count: 0},
	}
	mkUpload := func(commit, branch string, pct float64, dc *diffcov.Result) *store.Upload {
		t.Helper()
		u := &store.Upload{
			RepoID: repo.ID, CommitSHA: commit, Branch: branch, Format: "go",
			TotalPct: pct, CoveredStmts: 3, TotalStmts: 5,
			RawBlobKey: "profiles/" + commit, DiffCoverage: dc,
		}
		files := []*store.UploadFile{
			{Path: "example.com/m/b.go", Pct: 100, CoveredStmts: 2, TotalStmts: 2, Blocks: blocks[:1]},
			{Path: "example.com/m/a.go", Pct: 60, CoveredStmts: 3, TotalStmts: 5, Blocks: blocks},
		}
		if err := st.CreateUpload(ctx, u, files); err != nil {
			t.Fatal(err)
		}
		return u
	}

	u1 := mkUpload("c1", "main", 60, nil)
	u2 := mkUpload("c2", "main", 65, nil)
	dc := &diffcov.Result{
		Files: []diffcov.FileCoverage{
			{Path: "m/a.go", CoveredLines: 2, TotalLines: 3, UncoveredLines: []int{9}},
		},
		CoveredLines: 2, TotalLines: 3,
		UnmatchedFiles: []string{"m/new.go"},
	}
	u3 := mkUpload("c3", "feature/x", 70, dc)

	// Full round trip of a stored upload.
	got, err := st.Upload(ctx, u1.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.CommitSHA != "c1" || got.Branch != "main" || got.TotalPct != 60 ||
		got.RawBlobKey != "profiles/c1" || got.DiffCoverage != nil {
		t.Errorf("upload round trip: %+v", got)
	}

	// Per-file rows are sorted and preserve block data exactly.
	files, err := st.UploadFiles(ctx, u1.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 2 || files[0].Path != "example.com/m/a.go" {
		t.Fatalf("files = %+v", files)
	}
	if !reflect.DeepEqual(files[0].Blocks, blocks) {
		t.Errorf("blocks round trip: %+v", files[0].Blocks)
	}

	// Diff coverage round-trips through JSONB.
	got3, err := st.Upload(ctx, u3.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got3.DiffCoverage, dc) {
		t.Errorf("diff coverage round trip:\n got %+v\nwant %+v", got3.DiffCoverage, dc)
	}

	// ListUploads: newest first, limited and unlimited.
	ups, err := st.ListUploads(ctx, repo.ID, 0, 2)
	if err != nil || len(ups) != 2 || ups[0].ID != u3.ID || ups[1].ID != u2.ID {
		t.Errorf("limited list = %v (err %v)", ups, err)
	}
	ups, err = st.ListUploads(ctx, repo.ID, 0, 0)
	if err != nil || len(ups) != 3 {
		t.Errorf("unlimited list = %d uploads (err %v)", len(ups), err)
	}
	ups, err = st.ListUploads(ctx, repo.ID, 1, 1)
	if err != nil || len(ups) != 1 || ups[0].ID != u2.ID {
		t.Errorf("list from offset 1 = %v (err %v), want u2", ups, err)
	}
	if ups, err = st.ListUploads(ctx, repo.ID, 3, 0); err != nil || len(ups) != 0 {
		t.Errorf("list past the end = %v (err %v), want none", ups, err)
	}

	// The gate_failed flag round-trips (the per-upload web views read it).
	failed := &store.Upload{
		RepoID: repo.ID, CommitSHA: "c4", Branch: "main", Format: "go",
		TotalPct: 10, CoveredStmts: 1, TotalStmts: 10, GateFailed: true,
	}
	if err := st.CreateUpload(ctx, failed, nil); err != nil {
		t.Fatal(err)
	}
	if got, err := st.Upload(ctx, failed.ID); err != nil || !got.GateFailed {
		t.Errorf("gate_failed round trip: %+v (err %v)", got, err)
	}

	// DeleteRepo cascades to uploads and files.
	if err := st.DeleteRepo(ctx, repo.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Upload(ctx, u1.ID); !errors.Is(err, store.ErrNotFound) {
		t.Error("upload survived repo deletion")
	}
	if _, err := st.RepoByID(ctx, repo.ID); !errors.Is(err, store.ErrNotFound) {
		t.Error("repo survived deletion")
	}
	if err := st.DeleteRepo(ctx, repo.ID); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("second delete = %v, want ErrNotFound", err)
	}
}

func tokenlessClaims(t *testing.T, newStore func(*testing.T) store.Store) {
	st := newStore(t)
	ctx := t.Context()

	repo := &store.Repo{Forge: "github", Slug: "acme/widgets", Token: "tok", DefaultBranch: "main"}
	if err := st.CreateRepo(ctx, repo); err != nil {
		t.Fatal(err)
	}

	cov := store.ClaimCoverage
	won, err := st.ClaimTokenlessUpload(ctx, repo.ID, cov, 9001, 2, "default")
	if err != nil || !won {
		t.Fatalf("first claim = (%v, %v), want won", won, err)
	}
	won, err = st.ClaimTokenlessUpload(ctx, repo.ID, cov, 9001, 2, "default")
	if err != nil || won {
		t.Fatalf("replayed claim = (%v, %v), want refused", won, err)
	}
	// Another part and another attempt are distinct triples.
	if won, err = st.ClaimTokenlessUpload(ctx, repo.ID, cov, 9001, 2, "frontend"); err != nil || !won {
		t.Fatalf("other-part claim = (%v, %v), want won", won, err)
	}
	if won, err = st.ClaimTokenlessUpload(ctx, repo.ID, cov, 9001, 3, "default"); err != nil || !won {
		t.Fatalf("next-attempt claim = (%v, %v), want won", won, err)
	}
	// The same run's test results are claimed apart from its coverage, and
	// replays of them are refused the same way.
	if won, err = st.ClaimTokenlessUpload(ctx, repo.ID, store.ClaimTests, 9001, 2, "default"); err != nil || !won {
		t.Fatalf("test-results claim = (%v, %v), want won", won, err)
	}
	if won, err = st.ClaimTokenlessUpload(ctx, repo.ID, store.ClaimTests, 9001, 2, "default"); err != nil || won {
		t.Fatalf("replayed test-results claim = (%v, %v), want refused", won, err)
	}
	// Releasing reopens the triple for the CI retry, for its kind only.
	if err := st.ReleaseTokenlessUpload(ctx, repo.ID, cov, 9001, 2, "default"); err != nil {
		t.Fatal(err)
	}
	if won, err = st.ClaimTokenlessUpload(ctx, repo.ID, cov, 9001, 2, "default"); err != nil || !won {
		t.Fatalf("claim after release = (%v, %v), want won", won, err)
	}
	if won, err = st.ClaimTokenlessUpload(ctx, repo.ID, store.ClaimTests, 9001, 2, "default"); err != nil || won {
		t.Fatalf("test-results claim after a coverage release = (%v, %v), want still refused", won, err)
	}
	// Deleting the repo sweeps its claims away.
	if err := st.DeleteRepo(ctx, repo.ID); err != nil {
		t.Fatal(err)
	}
}

func gateBasePctRoundTrip(t *testing.T, newStore func(*testing.T) store.Store) {
	st := newStore(t)
	ctx := t.Context()
	repo := &store.Repo{Forge: "bitbucket", Slug: "acme/widgets", Token: "tok", DefaultBranch: "main"}
	if err := st.CreateRepo(ctx, repo); err != nil {
		t.Fatal(err)
	}

	withBase := &store.Upload{RepoID: repo.ID, CommitSHA: "c1", Branch: "feat", Format: "go", GateBasePct: new(72.5)}
	without := &store.Upload{RepoID: repo.ID, CommitSHA: "c2", Branch: "feat", Format: "go"}
	for _, u := range []*store.Upload{withBase, without} {
		if err := st.CreateUpload(ctx, u, nil); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := st.Upload(ctx, withBase.ID); err != nil || got.GateBasePct == nil || *got.GateBasePct != 72.5 {
		t.Errorf("upload GateBasePct = %v (err %v), want 72.5", got.GateBasePct, err)
	}
	if got, err := st.Upload(ctx, without.ID); err != nil || got.GateBasePct != nil {
		t.Errorf("upload GateBasePct = %v (err %v), want nil", got.GateBasePct, err)
	}

	// The recompute's latest judgement wins, including a base appearing.
	cr := &store.CommitReport{RepoID: repo.ID, CommitSHA: "c1", Branch: "feat", PartCount: 1}
	if err := st.UpsertCommitReport(ctx, cr); err != nil {
		t.Fatal(err)
	}
	cr.GateBasePct = new(72.5)
	if err := st.UpsertCommitReport(ctx, cr); err != nil {
		t.Fatal(err)
	}
	if got, err := st.CommitReport(ctx, repo.ID, "c1"); err != nil || got.GateBasePct == nil || *got.GateBasePct != 72.5 {
		t.Errorf("report GateBasePct = %v (err %v), want 72.5", got.GateBasePct, err)
	}
}

func partFilesReadsEveryPartAtOnce(t *testing.T, newStore func(*testing.T) store.Store) {
	st := newStore(t)
	ctx := t.Context()
	repo := &store.Repo{Forge: "bitbucket", Slug: "acme/widgets", Token: "tok", DefaultBranch: "main"}
	if err := st.CreateRepo(ctx, repo); err != nil {
		t.Fatal(err)
	}
	block := []profile.Block{{StartLine: 1, EndLine: 2, NumStmts: 1, Count: 1}}
	var ids []int64
	for _, part := range []string{"backend", "frontend", "empty"} {
		u := &store.Upload{RepoID: repo.ID, CommitSHA: "c1", Branch: "main", Format: "go", Part: part}
		var files []*store.UploadFile
		if part != "empty" {
			files = []*store.UploadFile{
				{Path: part + "/b.go", Blocks: block},
				{Path: part + "/a.go", Blocks: block},
			}
		}
		if err := st.CreateUpload(ctx, u, files); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, u.ID)
	}

	var got []string
	err := st.WithCommitReportTx(ctx, repo.ID, "c1", func(ctx context.Context, tx store.CommitTx) error {
		files, err := tx.PartFiles(ctx, ids)
		for _, f := range files {
			if len(f.Blocks) != 1 {
				t.Errorf("%s: %d blocks, want 1", f.Path, len(f.Blocks))
			}
			got = append(got, fmt.Sprintf("%d:%s", f.UploadID, f.Path))
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		fmt.Sprintf("%d:backend/a.go", ids[0]), fmt.Sprintf("%d:backend/b.go", ids[0]),
		fmt.Sprintf("%d:frontend/a.go", ids[1]), fmt.Sprintf("%d:frontend/b.go", ids[1]),
	}
	// The order is unspecified: the merge needs none.
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("PartFiles = %v, want %v", got, want)
	}
}

func uploadFileReadsOneFile(t *testing.T, newStore func(*testing.T) store.Store) {
	st := newStore(t)
	ctx := t.Context()
	repo := &store.Repo{Forge: "bitbucket", Slug: "acme/widgets", Token: "tok", DefaultBranch: "main"}
	if err := st.CreateRepo(ctx, repo); err != nil {
		t.Fatal(err)
	}
	u := &store.Upload{RepoID: repo.ID, CommitSHA: "c1", Branch: "main", Format: "go"}
	blocks := []profile.Block{{StartLine: 1, EndLine: 2, NumStmts: 3, Count: 1}}
	files := []*store.UploadFile{
		{Path: "a.go", Pct: 50, CoveredStmts: 1, TotalStmts: 2, Blocks: blocks},
		{Path: "b.go", Pct: 100, CoveredStmts: 3, TotalStmts: 3, Blocks: blocks},
	}
	if err := st.CreateUpload(ctx, u, files); err != nil {
		t.Fatal(err)
	}
	got, err := st.UploadFile(ctx, u.ID, "b.go")
	if err != nil {
		t.Fatal(err)
	}
	if got.UploadID != u.ID || got.Path != "b.go" || got.Pct != 100 || got.CoveredStmts != 3 || !reflect.DeepEqual(got.Blocks, blocks) {
		t.Errorf("UploadFile(b.go) = %+v", got)
	}
	got.Pct = 0 // a caller's copy never reaches the stored row
	if again, _ := st.UploadFile(ctx, u.ID, "b.go"); again.Pct != 100 {
		t.Errorf("stored file changed through a returned copy: %+v", again)
	}
	for _, tc := range []struct {
		id   int64
		path string
	}{{u.ID, "c.go"}, {u.ID + 1, "a.go"}} {
		if _, err := st.UploadFile(ctx, tc.id, tc.path); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("UploadFile(%d, %s) = %v, want ErrNotFound", tc.id, tc.path, err)
		}
	}
}

// The judged gate round-trips on uploads and commit reports: rules set and
// unset, an empty gate distinct from none recorded.
func judgedGateRoundTrip(t *testing.T, newStore func(*testing.T) store.Store) {
	st := newStore(t)
	ctx := t.Context()
	repo := &store.Repo{Forge: "bitbucket", Slug: "acme/widgets", Token: "tok", DefaultBranch: "main"}
	if err := st.CreateRepo(ctx, repo); err != nil {
		t.Fatal(err)
	}
	judged := &store.Gate{MinCoverage: new(80.0), MaxCoverageDrop: new(0.0)}
	for _, tc := range []struct {
		commit string
		gate   *store.Gate
	}{{"c1", judged}, {"c2", &store.Gate{}}, {"c3", nil}} {
		u := &store.Upload{RepoID: repo.ID, CommitSHA: tc.commit, Branch: "main", Format: "go", Gate: tc.gate}
		if err := st.CreateUpload(ctx, u, nil); err != nil {
			t.Fatal(err)
		}
		cr := &store.CommitReport{RepoID: repo.ID, CommitSHA: tc.commit, Branch: "main", PartCount: 1, Gate: tc.gate}
		if err := st.UpsertCommitReport(ctx, cr); err != nil {
			t.Fatal(err)
		}
		gotUpload, err := st.Upload(ctx, u.ID)
		if err != nil {
			t.Fatal(err)
		}
		gotReport, err := st.CommitReport(ctx, repo.ID, tc.commit)
		if err != nil {
			t.Fatal(err)
		}
		for name, got := range map[string]*store.Gate{"upload": gotUpload.Gate, "report": gotReport.Gate} {
			if !reflect.DeepEqual(got, tc.gate) {
				t.Errorf("%s %s gate = %+v, want %+v", tc.commit, name, got, tc.gate)
			}
		}
	}
}

// LatestPassedUpload is the upload baseline as a query: the newest
// non-PR, gate-passing upload on the branch, older than beforeID when set
// and off excludeCommit when set. RecentBranches names the branches of the
// newest uploads, sorted byte-wise.
func latestPassedUploadAndRecentBranches(t *testing.T, newStore func(*testing.T) store.Store) {
	st := newStore(t)
	ctx := t.Context()
	repo := &store.Repo{Forge: "github", Slug: "acme/widgets", Token: "tok", DefaultBranch: "main"}
	if err := st.CreateRepo(ctx, repo); err != nil {
		t.Fatal(err)
	}
	ids := map[string]int64{}
	for _, u := range []*store.Upload{
		{CommitSHA: "m1", Branch: "main"},
		{CommitSHA: "m2", Branch: "main", GateFailed: true},
		{CommitSHA: "p1", Branch: "main", PRID: "7"},
		{CommitSHA: "f1", Branch: "feat"},
		{CommitSHA: "m3", Branch: "main"},
		{CommitSHA: "z1", Branch: "Zeta"},
	} {
		u.RepoID, u.Format = repo.ID, "go"
		if err := st.CreateUpload(ctx, u, nil); err != nil {
			t.Fatal(err)
		}
		ids[u.CommitSHA] = u.ID
	}
	for _, tc := range []struct {
		name, branch  string
		beforeID      int64
		excludeCommit string
		want          string // "" for ErrNotFound
	}{
		{"newest passing", "main", 0, "", "m3"},
		{"older than m3 skips the PR build and the failure", "main", ids["m3"], "", "m1"},
		{"excluding m3's commit", "main", 0, "m3", "m1"},
		{"nothing older", "main", ids["m1"], "", ""},
		{"another branch", "feat", 0, "", "f1"},
		{"unknown branch", "nope", 0, "", ""},
	} {
		got, err := st.LatestPassedUpload(ctx, repo.ID, tc.branch, tc.beforeID, tc.excludeCommit)
		switch {
		case tc.want == "" && !errors.Is(err, store.ErrNotFound):
			t.Errorf("%s: got %v, %v; want ErrNotFound", tc.name, got, err)
		case tc.want != "" && (err != nil || got.CommitSHA != tc.want):
			t.Errorf("%s: got %v, %v; want %s", tc.name, got, err, tc.want)
		}
	}

	branches, err := st.RecentBranches(ctx, repo.ID, 100)
	if err != nil || !slices.Equal(branches, []string{"Zeta", "feat", "main"}) {
		t.Errorf("recent branches = %v, %v; want Zeta, feat, main", branches, err)
	}
	// Only the newest scan uploads count: z1 and m3.
	if branches, err = st.RecentBranches(ctx, repo.ID, 2); err != nil || !slices.Equal(branches, []string{"Zeta", "main"}) {
		t.Errorf("branches of the newest two = %v, %v; want Zeta, main", branches, err)
	}
}
