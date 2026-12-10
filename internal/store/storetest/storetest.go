// Package storetest is the contract suite every store.Store implementation
// runs: the same scenarios against postgres (production) and memory (the
// test double the handler tests stand on), so the two cannot drift apart
// unnoticed.
package storetest

import (
	"errors"
	"math/rand/v2"
	"reflect"
	"strings"
	"testing"
	"time"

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
	t.Run("UnstorableTextIsRefused", func(t *testing.T) { unstorableTextIsRefused(t, newStore) })
	t.Run("UploadOffsetOutOfRange", func(t *testing.T) { uploadOffsetOutOfRange(t, newStore) })
	t.Run("LongestBranchIsKept", func(t *testing.T) { longestBranchIsKept(t, newStore) })
	t.Run("LongestPathIsKept", func(t *testing.T) { longestPathIsKept(t, newStore) })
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

// randomText is n bytes of random letters and digits, the same ones on
// every run: text as long as a limit allows that Postgres cannot compress,
// so that it fills an index row as far as text of that length can.
func randomText(n int) string {
	const alphabet = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"
	rnd := rand.New(rand.NewPCG(1, 2))
	text := make([]byte, n)
	for i := range text {
		text[i] = alphabet[rnd.IntN(len(alphabet))]
	}
	return string(text)
}

// A branch of store.MaxBranchLen bytes is kept and found again wherever a
// branch is kept, which is what holds that limit inside what Postgres can
// index.
func longestBranchIsKept(t *testing.T, newStore func(*testing.T) store.Store) {
	st := newStore(t)
	ctx := t.Context()
	branch := randomText(store.MaxBranchLen)

	ws := &store.Workspace{Forge: "github", Prefix: "acme", Token: "ws-tok", DefaultBranch: branch}
	if err := st.CreateWorkspace(ctx, ws); err != nil {
		t.Fatalf("a workspace whose default branch is the longest: %v", err)
	}
	repo := &store.Repo{Forge: "github", Slug: "acme/widgets", Token: "tok", DefaultBranch: branch}
	if err := st.CreateRepo(ctx, repo); err != nil {
		t.Fatalf("a repo whose default branch is the longest: %v", err)
	}
	if got, err := st.RepoByID(ctx, repo.ID); err != nil || got.DefaultBranch != branch {
		t.Errorf("the repo's default branch did not round-trip (err %v)", err)
	}

	upload := &store.Upload{RepoID: repo.ID, CommitSHA: "c1", Branch: branch, Format: "go", Part: "default"}
	if err := st.CreateUpload(ctx, upload, nil); err != nil {
		t.Fatalf("an upload on the longest branch: %v", err)
	}
	if ups, err := st.ListBranchUploads(ctx, repo.ID, branch, 0, 0); err != nil || len(ups) != 1 || ups[0].Branch != branch {
		t.Errorf("ListBranchUploads on the longest branch = %d uploads (err %v), want the one", len(ups), err)
	}

	report := &store.CommitReport{RepoID: repo.ID, CommitSHA: "c1", Branch: branch, PartCount: 1}
	if err := st.UpsertCommitReport(ctx, report); err != nil {
		t.Fatalf("a commit report on the longest branch: %v", err)
	}
	if crs, err := st.ListBranchCommitReports(ctx, repo.ID, branch, 0); err != nil || len(crs) != 1 || crs[0].Branch != branch {
		t.Errorf("ListBranchCommitReports on the longest branch = %d reports (err %v), want the one", len(crs), err)
	}

	run := &store.TestRun{RepoID: repo.ID, CommitSHA: "c1", Branch: branch, Part: "default"}
	if err := st.ReplaceTestRun(ctx, run, []store.TestCase{{Suite: "a", Name: "x", Outcome: store.TestPassed}}); err != nil {
		t.Fatalf("a test run on the longest branch: %v", err)
	}
	if snap, err := st.SlowestTests(ctx, repo.ID, branch, 1); err != nil || snap.CommitSHA != "c1" {
		t.Errorf("SlowestTests on the longest branch = %+v (err %v), want c1's", snap, err)
	}
}

// A string with a NUL byte, or that is not UTF-8, is not text to Postgres:
// the statement fails, whether the value was to be kept or only compared.
// Every store refuses it the same way, so a handler that lets such a
// string through fails its tests as it would fail in production. A refused
// lookup is an error and not "not found", which a caller would take for an
// answer; a refused write keeps nothing. The error does not repeat the
// string: a handler logs it, and a bearer token is looked up as it was sent.
func unstorableTextIsRefused(t *testing.T, newStore func(*testing.T) store.Store) {
	st := newStore(t)
	ctx := t.Context()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	ws := &store.Workspace{Forge: "github", Prefix: "acme", Token: "ws-tok", DefaultBranch: "main"}
	must(st.CreateWorkspace(ctx, ws))
	repo := &store.Repo{Forge: "github", Slug: "acme/widgets", Token: "tok", DefaultBranch: "main"}
	must(st.CreateRepo(ctx, repo))
	user := &store.User{Forge: "github", ForgeUUID: "u-1", DisplayName: "Ada"}
	must(st.UpsertUser(ctx, user))
	upload := &store.Upload{RepoID: repo.ID, CommitSHA: "c1", Branch: "main", Format: "go", Part: "default"}
	must(st.CreateUpload(ctx, upload, []*store.UploadFile{{Path: "a.go"}}))
	must(st.UpsertCommitReport(ctx, &store.CommitReport{RepoID: repo.ID, CommitSHA: "c1", Branch: "main", PartCount: 1}))

	soon := time.Now().Add(time.Hour)
	newUpload := func() *store.Upload {
		return &store.Upload{RepoID: repo.ID, CommitSHA: "c2", Branch: "main", Format: "go", Part: "default"}
	}
	calls := []struct {
		name string
		call func(bad string) error
	}{
		// What a request names: looked up, never kept.
		{"RepoBySlug, the forge", func(bad string) error { _, err := st.RepoBySlug(ctx, bad, "acme/widgets"); return err }},
		{"RepoBySlug, the slug", func(bad string) error { _, err := st.RepoBySlug(ctx, "github", "acme/"+bad); return err }},
		{"RepoByToken", func(bad string) error { _, err := st.RepoByToken(ctx, bad); return err }},
		{"ListWorkspaceRepos", func(bad string) error { _, err := st.ListWorkspaceRepos(ctx, "github", bad); return err }},
		{"WorkspaceByPrefix", func(bad string) error { _, err := st.WorkspaceByPrefix(ctx, "github", bad); return err }},
		{"WorkspaceByToken", func(bad string) error { _, err := st.WorkspaceByToken(ctx, bad); return err }},
		{"UserBySession", func(bad string) error { _, err := st.UserBySession(ctx, bad); return err }},
		{"DeleteSession", func(bad string) error { return st.DeleteSession(ctx, bad) }},
		{"ConsumeOAuthCode", func(bad string) error { _, err := st.ConsumeOAuthCode(ctx, bad); return err }},
		{"UserByMCPToken", func(bad string) error { _, err := st.UserByMCPToken(ctx, bad); return err }},
		{"ListBranchUploads", func(bad string) error { _, err := st.ListBranchUploads(ctx, repo.ID, bad, 0, 10); return err }},
		{"LatestPassedUpload, the branch", func(bad string) error { _, err := st.LatestPassedUpload(ctx, repo.ID, bad, 0, ""); return err }},
		{"LatestPassedUpload, the commit", func(bad string) error { _, err := st.LatestPassedUpload(ctx, repo.ID, "main", 0, bad); return err }},
		{"UploadFile", func(bad string) error { _, err := st.UploadFile(ctx, upload.ID, bad); return err }},
		{"LatestUploadsPerPart", func(bad string) error { _, err := st.LatestUploadsPerPart(ctx, repo.ID, bad); return err }},
		{"ReportUploads", func(bad string) error { _, err := st.ReportUploads(ctx, repo.ID, bad); return err }},
		{"CommitParts", func(bad string) error { _, err := st.CommitParts(ctx, repo.ID, bad); return err }},
		{"CommitReport", func(bad string) error { _, err := st.CommitReport(ctx, repo.ID, bad); return err }},
		{"LatestPassedCommitReport", func(bad string) error {
			_, err := st.LatestPassedCommitReport(ctx, repo.ID, bad, 0, "")
			return err
		}},
		{"ListBranchCommitReports", func(bad string) error { _, err := st.ListBranchCommitReports(ctx, repo.ID, bad, 10); return err }},
		{"CarrySources, the branch", func(bad string) error {
			_, err := st.CarrySources(ctx, repo.ID, bad, "c1", []string{"default"}, 5)
			return err
		}},
		{"CarrySources, a part", func(bad string) error {
			_, err := st.CarrySources(ctx, repo.ID, "main", "c1", []string{bad}, 5)
			return err
		}},
		{"ClaimPush", func(bad string) error { _, _, err := st.ClaimPush(ctx, repo.ID, bad, 1, time.Minute); return err }},
		{"FinishPush", func(bad string) error { _, err := st.FinishPush(ctx, repo.ID, bad, 1, soon, false); return err }},
		{"CommitTestParts", func(bad string) error { _, err := st.CommitTestParts(ctx, repo.ID, bad); return err }},
		{"SlowestTests", func(bad string) error { _, err := st.SlowestTests(ctx, repo.ID, bad, 5); return err }},
		{"ReleaseTokenlessUpload", func(bad string) error {
			return st.ReleaseTokenlessUpload(ctx, repo.ID, store.ClaimCoverage, 1, 1, bad)
		}},

		// What a request asks to keep.
		{"CreateRepo, the slug", func(bad string) error {
			return st.CreateRepo(ctx, &store.Repo{Forge: "github", Slug: "acme/" + bad, Token: "tok-2", DefaultBranch: "main"})
		}},
		{"CreateRepo, an ignore pattern", func(bad string) error {
			return st.CreateRepo(ctx, &store.Repo{Forge: "github", Slug: "acme/new", Token: "tok-2", DefaultBranch: "main", IgnorePaths: []string{bad}})
		}},
		{"UpdateRepo, the default branch", func(bad string) error {
			r := *repo
			r.DefaultBranch = bad
			return st.UpdateRepo(ctx, &r)
		}},
		{"UpdateRepo, a carried part", func(bad string) error {
			r := *repo
			r.CarryforwardParts = []string{"backend", bad}
			return st.UpdateRepo(ctx, &r)
		}},
		{"SetRepoVisibility", func(bad string) error { return st.SetRepoVisibility(ctx, repo.ID, bad, time.Now()) }},
		{"CreateWorkspace", func(bad string) error {
			return st.CreateWorkspace(ctx, &store.Workspace{Forge: "github", Prefix: bad, Token: "ws-tok-2", DefaultBranch: "main"})
		}},
		{"RegisterWorkspace", func(bad string) error {
			return st.RegisterWorkspace(ctx, &store.Workspace{Forge: "github", Prefix: bad, Token: "ws-tok-2", DefaultBranch: "main"}, user.ID)
		}},
		{"UpdateWorkspace", func(bad string) error {
			w := *ws
			w.DefaultBranch = bad
			return st.UpdateWorkspace(ctx, &w)
		}},
		{"MarkWorkspaceGrantBroken", func(bad string) error { return st.MarkWorkspaceGrantBroken(ctx, ws.ID, "gitlab", bad) }},
		{"UpsertUser", func(bad string) error {
			return st.UpsertUser(ctx, &store.User{Forge: "github", ForgeUUID: "u-2", DisplayName: bad})
		}},
		{"CreateSession", func(bad string) error {
			return st.CreateSession(ctx, &store.Session{TokenHash: bad, UserID: user.ID, ExpiresAt: soon})
		}},
		{"CreateOAuthCode", func(bad string) error {
			return st.CreateOAuthCode(ctx, &store.OAuthCode{
				CodeHash: "code-hash", UserID: user.ID, ClientID: "client", RedirectURI: "https://client.example/cb",
				CodeChallenge: bad, ExpiresAt: soon,
			})
		}},
		{"CreateMCPToken", func(bad string) error {
			return st.CreateMCPToken(ctx, &store.MCPToken{TokenHash: "token-hash", UserID: user.ID, ClientName: bad, ExpiresAt: soon})
		}},
		{"CreateUpload, the branch", func(bad string) error {
			u := newUpload()
			u.Branch = bad
			return st.CreateUpload(ctx, u, nil)
		}},
		{"CreateUpload, the pull request", func(bad string) error {
			u := newUpload()
			u.PRID = bad
			return st.CreateUpload(ctx, u, nil)
		}},
		{"CreateUpload, the path prefix", func(bad string) error {
			u := newUpload()
			u.PathPrefix = bad
			return st.CreateUpload(ctx, u, nil)
		}},
		{"CreateUpload, a file's path", func(bad string) error {
			return st.CreateUpload(ctx, newUpload(), []*store.UploadFile{{Path: "ok.go"}, {Path: bad}})
		}},
		{"UpsertCommitReport", func(bad string) error {
			return st.UpsertCommitReport(ctx, &store.CommitReport{RepoID: repo.ID, CommitSHA: "c2", Branch: bad, PartCount: 1})
		}},
		{"ReplaceTestRun, the branch", func(bad string) error {
			run := &store.TestRun{RepoID: repo.ID, CommitSHA: "c1", Branch: bad, Part: "default"}
			return st.ReplaceTestRun(ctx, run, []store.TestCase{{Name: "TestA", Outcome: store.TestPassed}})
		}},
		{"ReplaceTestRun, a case's name", func(bad string) error {
			run := &store.TestRun{RepoID: repo.ID, CommitSHA: "c1", Branch: "main", Part: "default"}
			return st.ReplaceTestRun(ctx, run, []store.TestCase{{Name: "TestA", Outcome: store.TestPassed}, {Name: bad, Outcome: store.TestPassed}})
		}},
		{"ClaimTokenlessUpload", func(bad string) error {
			_, err := st.ClaimTokenlessUpload(ctx, repo.ID, store.ClaimCoverage, 1, 1, bad)
			return err
		}},
	}
	// marker is what an error that repeated the string would carry, quoted,
	// escaped or as it is, whichever side of the bad bytes it kept.
	const marker = "s3cret"
	for _, bad := range []string{marker + "\x00" + marker, marker + "\xff\xfe" + marker} {
		for _, c := range calls {
			err := c.call(bad)
			if err == nil || errors.Is(err, store.ErrNotFound) {
				t.Errorf("%s with %q: err = %v, want the call refused", c.name, bad, err)
			} else if strings.Contains(err.Error(), marker) {
				t.Errorf("%s with %q: the refusal repeats the string: %v", c.name, bad, err)
			}
		}
	}
	// An upload's provenance is kept as JSON, and JSON has no NUL either.
	withMeta := newUpload()
	withMeta.Meta.CommitAuthor = marker + "\x00" + marker
	if err := st.CreateUpload(ctx, withMeta, nil); err == nil {
		t.Error("an upload whose provenance carries a NUL byte was kept")
	} else if strings.Contains(err.Error(), marker) {
		t.Errorf("the refusal of an upload's provenance repeats the string: %v", err)
	}

	// Nothing of any of it was kept, and what was there is as it was.
	repos, err := st.ListRepos(ctx)
	must(err)
	if len(repos) != 1 || repos[0].DefaultBranch != "main" || len(repos[0].CarryforwardParts) != 0 || repos[0].Visibility != repo.Visibility {
		t.Errorf("repos after the refusals: %+v", repos)
	}
	workspaces, err := st.ListWorkspaces(ctx)
	must(err)
	if len(workspaces) != 1 || workspaces[0].DefaultBranch != "main" {
		t.Errorf("workspaces after the refusals: %+v", workspaces)
	}
	users, err := st.ListUsers(ctx)
	must(err)
	if len(users) != 1 || users[0].DisplayName != "Ada" {
		t.Errorf("users after the refusals: %+v", users)
	}
	uploads, err := st.ListUploads(ctx, repo.ID, 0, 0)
	must(err)
	if len(uploads) != 1 || uploads[0].ID != upload.ID {
		t.Errorf("uploads after the refusals: %+v", uploads)
	}
	reports, err := st.ListBranchCommitReports(ctx, repo.ID, "main", 0)
	must(err)
	if len(reports) != 1 || reports[0].CommitSHA != "c1" {
		t.Errorf("commit reports after the refusals: %+v", reports)
	}
	if parts, err := st.CommitTestParts(ctx, repo.ID, "c1"); err != nil || len(parts) != 0 {
		t.Errorf("test runs after the refusals: %v, %v", parts, err)
	}
	if won, err := st.ClaimTokenlessUpload(ctx, repo.ID, store.ClaimCoverage, 1, 1, "default"); err != nil || !won {
		t.Errorf("a claim after the refusals: won = %v, %v", won, err)
	}
}
