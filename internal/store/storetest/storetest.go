// Package storetest is the contract suite every store.Store implementation
// runs: the same scenarios against postgres (production) and memory (the
// test double the handler tests stand on), so the two cannot drift apart
// unnoticed.
package storetest

import (
	"reflect"
	"testing"

	"github.com/gocov/gocov/internal/store"
)

// Run runs the contract suite. newStore returns a fresh, empty store for
// each subtest.
func Run(t *testing.T, newStore func(*testing.T) store.Store) {
	t.Run("RepoLifecycle", func(t *testing.T) { repoLifecycle(t, newStore) })
	t.Run("WorkspaceLifecycle", func(t *testing.T) { workspaceLifecycle(t, newStore) })
	t.Run("UploadLifecycle", func(t *testing.T) { uploadLifecycle(t, newStore) })
	t.Run("PublicRepoRefs", func(t *testing.T) { publicRepoRefs(t, newStore) })
	t.Run("DeleteWorkspaceCascade", func(t *testing.T) { deleteWorkspaceCascade(t, newStore) })
	t.Run("CommitReportLifecycle", func(t *testing.T) { commitReportLifecycle(t, newStore) })
	t.Run("PushLease", func(t *testing.T) { pushLease(t, newStore) })
	t.Run("UserLifecycle", func(t *testing.T) { userLifecycle(t, newStore) })
	t.Run("SessionLifecycle", func(t *testing.T) { sessionLifecycle(t, newStore) })
	t.Run("MCPAuthLifecycle", func(t *testing.T) { mcpAuthLifecycle(t, newStore) })
	t.Run("WorkspaceMembership", func(t *testing.T) { workspaceMembership(t, newStore) })
	t.Run("RegisterWorkspace", func(t *testing.T) { registerWorkspace(t, newStore) })
	t.Run("TokenlessClaims", func(t *testing.T) { tokenlessClaims(t, newStore) })
	t.Run("TestResults", func(t *testing.T) { testResults(t, newStore) })
	t.Run("CommitReportsExcludePRBuilds", func(t *testing.T) { commitReportsExcludePRBuilds(t, newStore) })
	t.Run("BranchBuild", func(t *testing.T) { branchBuild(t, newStore) })
	t.Run("ReportUploadsCarried", func(t *testing.T) { reportUploadsCarried(t, newStore) })
	t.Run("CarrySources", func(t *testing.T) { carrySources(t, newStore) })
	t.Run("GateBasePctRoundTrip", func(t *testing.T) { gateBasePctRoundTrip(t, newStore) })
	t.Run("PartFilesReadsEveryPartAtOnce", func(t *testing.T) { partFilesReadsEveryPartAtOnce(t, newStore) })
	t.Run("UploadFileReadsOneFile", func(t *testing.T) { uploadFileReadsOneFile(t, newStore) })
	t.Run("ListWorkspaceRepos", func(t *testing.T) { listWorkspaceRepos(t, newStore) })
	t.Run("DefaultBranchReportsLatest", func(t *testing.T) { defaultBranchReportsLatest(t, newStore) })
	t.Run("DefaultBranchReports", func(t *testing.T) { defaultBranchReports(t, newStore) })
	t.Run("DefaultBranchStandings", func(t *testing.T) { defaultBranchStandings(t, newStore) })
	t.Run("JudgedGateRoundTrip", func(t *testing.T) { judgedGateRoundTrip(t, newStore) })
	t.Run("LatestPassedUploadAndRecentBranches", func(t *testing.T) { latestPassedUploadAndRecentBranches(t, newStore) })
	t.Run("StoreContractEdges", func(t *testing.T) { storeContractEdges(t, newStore) })
	t.Run("UsersNeverAliasForgeWorkspaces", func(t *testing.T) { usersNeverAliasForgeWorkspaces(t, newStore) })
	t.Run("NamesAreScopedPerForge", func(t *testing.T) { namesAreScopedPerForge(t, newStore) })
	t.Run("WorkspaceGrantStaysOnItsForge", func(t *testing.T) { workspaceGrantStaysOnItsForge(t, newStore) })
	t.Run("ConnectionFlagWritesAreNarrow", func(t *testing.T) { connectionFlagWritesAreNarrow(t, newStore) })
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

// The two stores agree on the edges: an upload without files — or no
// upload at all — lists no files rather than failing, files come back
// ordered by path, and a membership needs its workspace to exist.
func storeContractEdges(t *testing.T, newStore func(*testing.T) store.Store) {
	st := newStore(t)
	ctx := t.Context()
	repo := &store.Repo{Forge: "github", Slug: "acme/edges", Token: "tok-edges", DefaultBranch: "main"}
	if err := st.CreateRepo(ctx, repo); err != nil {
		t.Fatal(err)
	}
	bare := &store.Upload{RepoID: repo.ID, CommitSHA: "c1", Branch: "main", Format: "go"}
	if err := st.CreateUpload(ctx, bare, nil); err != nil {
		t.Fatal(err)
	}
	withFiles := &store.Upload{RepoID: repo.ID, CommitSHA: "c2", Branch: "main", Format: "go"}
	if err := st.CreateUpload(ctx, withFiles, []*store.UploadFile{{Path: "b.go"}, {Path: "a.go"}}); err != nil {
		t.Fatal(err)
	}
	for _, id := range []int64{bare.ID, 999999} {
		if files, err := st.UploadFiles(ctx, id); err != nil || len(files) != 0 {
			t.Errorf("UploadFiles(%d) = %v, %v; want no files and no error", id, files, err)
		}
	}
	files, err := st.UploadFiles(ctx, withFiles.ID)
	if err != nil || len(files) != 2 || files[0].Path != "a.go" || files[1].Path != "b.go" {
		t.Errorf("UploadFiles = %v, %v; want a.go then b.go", files, err)
	}

	u := &store.User{Forge: "github", ForgeUUID: "edge-user", DisplayName: "Edge"}
	if err := st.UpsertUser(ctx, u); err != nil {
		t.Fatal(err)
	}
	if err := st.SetUserMemberships(ctx, u.ID, []store.Membership{{WorkspaceID: 999999, Role: store.RoleMember}}); err == nil {
		t.Error("a membership in a workspace that does not exist was accepted")
	}
}

// Names are scoped per forge: the same slug or prefix on
// another forge is a different row, and a workspace delete only cascades
// over its own forge's repos.
func namesAreScopedPerForge(t *testing.T, newStore func(*testing.T) store.Store) {
	ctx := t.Context()
	s := newStore(t)
	bb := &store.Workspace{Forge: "bitbucket", Prefix: "acme", Token: "bb-ws", DefaultBranch: "main"}
	gh := &store.Workspace{Forge: "github", Prefix: "acme", Token: "gh-ws", DefaultBranch: "main"}
	for _, ws := range []*store.Workspace{bb, gh} {
		if err := s.CreateWorkspace(ctx, ws); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.CreateWorkspace(ctx, &store.Workspace{Forge: "github", Prefix: "acme", Token: "other", DefaultBranch: "main"}); err == nil {
		t.Error("duplicate prefix on the same forge must fail")
	}
	bbRepo := &store.Repo{Forge: "bitbucket", Slug: "acme/widgets", Token: "bb-repo", DefaultBranch: "main"}
	ghRepo := &store.Repo{Forge: "github", Slug: "acme/widgets", Token: "gh-repo", DefaultBranch: "main"}
	for _, r := range []*store.Repo{bbRepo, ghRepo} {
		if err := s.CreateRepo(ctx, r); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.CreateRepo(ctx, &store.Repo{Forge: "github", Slug: "acme/widgets", Token: "other", DefaultBranch: "main"}); err == nil {
		t.Error("duplicate slug on the same forge must fail")
	}
	if got, err := s.RepoBySlug(ctx, "github", "acme/widgets"); err != nil || got.ID != ghRepo.ID {
		t.Errorf("RepoBySlug(github) = %+v, %v", got, err)
	}
	if got, err := s.WorkspaceByPrefix(ctx, "bitbucket", "acme"); err != nil || got.ID != bb.ID {
		t.Errorf("WorkspaceByPrefix(bitbucket) = %+v, %v", got, err)
	}

	if err := s.DeleteWorkspace(ctx, gh.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RepoByID(ctx, ghRepo.ID); err == nil {
		t.Error("the github repo survived its workspace")
	}
	if _, err := s.RepoByID(ctx, bbRepo.ID); err != nil {
		t.Errorf("the bitbucket namesake was cascaded away: %v", err)
	}
}
