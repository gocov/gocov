package storetest

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/gocov/gocov/internal/store"
)

func repoLifecycle(t *testing.T, newStore func(*testing.T) store.Store) {
	st := newStore(t)
	ctx := t.Context()

	repo := &store.Repo{
		Forge:         "bitbucket",
		Slug:          "acme/widgets",
		Token:         "tok-1",
		DefaultBranch: "main",
	}
	if err := st.CreateRepo(ctx, repo); err != nil {
		t.Fatal(err)
	}
	if repo.ID == 0 || repo.CreatedAt.IsZero() {
		t.Fatalf("CreateRepo did not fill ID/CreatedAt: %+v", repo)
	}

	// All lookups return the same row.
	for name, get := range map[string]func() (*store.Repo, error){
		"by id":    func() (*store.Repo, error) { return st.RepoByID(ctx, repo.ID) },
		"by slug":  func() (*store.Repo, error) { return st.RepoBySlug(ctx, "bitbucket", "acme/widgets") },
		"by token": func() (*store.Repo, error) { return st.RepoByToken(ctx, "tok-1") },
	} {
		got, err := get()
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got.Slug != repo.Slug || got.Token != repo.Token || got.DefaultBranch != "main" {
			t.Errorf("%s: got %+v", name, got)
		}
	}

	// Unique constraints hold — per forge: the same slug on another forge
	// is another repo (github.com/acme/widgets beside bitbucket's).
	dup := &store.Repo{Forge: "bitbucket", Slug: "acme/widgets", Token: "other", DefaultBranch: "main"}
	if err := st.CreateRepo(ctx, dup); err == nil {
		t.Error("duplicate slug must fail")
	}
	gh := &store.Repo{Forge: "github", Slug: "acme/widgets", Token: "tok-gh", DefaultBranch: "main"}
	if err := st.CreateRepo(ctx, gh); err != nil {
		t.Fatalf("same slug on another forge: %v", err)
	}
	if got, err := st.RepoBySlug(ctx, "github", "acme/widgets"); err != nil || got.ID != gh.ID {
		t.Errorf("RepoBySlug(github) = %+v, %v; want the github row", got, err)
	}
	if got, err := st.RepoBySlug(ctx, "bitbucket", "acme/widgets"); err != nil || got.ID != repo.ID {
		t.Errorf("RepoBySlug(bitbucket) = %+v, %v; want the bitbucket row", got, err)
	}
	if err := st.DeleteRepo(ctx, gh.ID); err != nil {
		t.Fatal(err)
	}

	// ListRepos is sorted by slug.
	second := &store.Repo{Forge: "bitbucket", Slug: "aaa/first", Token: "tok-2", DefaultBranch: "main"}
	if err := st.CreateRepo(ctx, second); err != nil {
		t.Fatal(err)
	}
	repos, err := st.ListRepos(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(repos) != 2 || repos[0].Slug != "aaa/first" || repos[1].Slug != "acme/widgets" {
		t.Errorf("ListRepos = %v, %v", repos[0].Slug, repos[1].Slug)
	}

	// Update: branch change round-trips, and nullable gate fields survive
	// set/clear cycles.
	minCov, maxDrop := 82.5, 0.0
	repo.DefaultBranch = "develop"
	repo.Token = "tok-rotated"
	repo.Gate = store.Gate{MinCoverage: &minCov, MaxCoverageDrop: &maxDrop}
	if err := st.UpdateRepo(ctx, repo); err != nil {
		t.Fatal(err)
	}
	got, err := st.RepoByID(ctx, repo.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.DefaultBranch != "develop" || got.Token != "tok-rotated" {
		t.Errorf("after update: %+v", got)
	}
	if got.Gate.MinCoverage == nil || *got.Gate.MinCoverage != 82.5 ||
		got.Gate.MaxCoverageDrop == nil || *got.Gate.MaxCoverageDrop != 0 ||
		got.Gate.MinDiffCoverage != nil {
		t.Errorf("gate round trip: %+v", got.Gate)
	}
	repo.Gate = store.Gate{}
	if err := st.UpdateRepo(ctx, repo); err != nil {
		t.Fatal(err)
	}
	if got, _ = st.RepoByID(ctx, repo.ID); got.Gate.Configured() {
		t.Errorf("gate not cleared: %+v", got.Gate)
	}

	// Ignore patterns round-trip as a text[] and clear back to nil, so a
	// repo that never had any and one that had them removed compare equal.
	if got.IgnorePaths != nil {
		t.Errorf("fresh repo has ignore paths: %q", got.IgnorePaths)
	}
	repo.IgnorePaths = []string{"cmd/preview/**", "*_mock.go"}
	if err := st.UpdateRepo(ctx, repo); err != nil {
		t.Fatal(err)
	}
	if got, _ = st.RepoByID(ctx, repo.ID); !slices.Equal(got.IgnorePaths, repo.IgnorePaths) {
		t.Errorf("ignore paths round trip: %q", got.IgnorePaths)
	}
	repo.IgnorePaths = nil
	if err := st.UpdateRepo(ctx, repo); err != nil {
		t.Fatal(err)
	}
	if got, _ = st.RepoByID(ctx, repo.ID); got.IgnorePaths != nil {
		t.Errorf("ignore paths not cleared: %q", got.IgnorePaths)
	}
	// Carryforward parts round-trip the same way.
	if got.CarryforwardParts != nil {
		t.Errorf("fresh repo carries parts: %q", got.CarryforwardParts)
	}
	repo.CarryforwardParts = []string{"api", "web"}
	if err := st.UpdateRepo(ctx, repo); err != nil {
		t.Fatal(err)
	}
	if got, _ = st.RepoByID(ctx, repo.ID); !slices.Equal(got.CarryforwardParts, repo.CarryforwardParts) {
		t.Errorf("carryforward parts round trip: %q", got.CarryforwardParts)
	}
	repo.CarryforwardParts = nil
	if err := st.UpdateRepo(ctx, repo); err != nil {
		t.Fatal(err)
	}
	if got, _ = st.RepoByID(ctx, repo.ID); got.CarryforwardParts != nil {
		t.Errorf("carryforward parts not cleared: %q", got.CarryforwardParts)
	}
	withIgnore := &store.Repo{Forge: "bitbucket", Slug: "acme/ignored", Token: "tok-3", DefaultBranch: "main",
		IgnorePaths: []string{"gen/**"}, CarryforwardParts: []string{"e2e"}}
	if err := st.CreateRepo(ctx, withIgnore); err != nil {
		t.Fatal(err)
	}
	got, _ = st.RepoByID(ctx, withIgnore.ID)
	if !slices.Equal(got.IgnorePaths, []string{"gen/**"}) {
		t.Errorf("ignore paths not stored at create: %q", got.IgnorePaths)
	}
	if !slices.Equal(got.CarryforwardParts, []string{"e2e"}) {
		t.Errorf("carryforward parts not stored at create: %q", got.CarryforwardParts)
	}
	if _, err := st.RepoByToken(ctx, "tok-1"); !errors.Is(err, store.ErrNotFound) {
		t.Error("old token still resolves after rotation")
	}

	// Until the forge has ever answered, the checked-at stamp reads back
	// as the zero value (NULL), not year one.
	if got, _ = st.RepoByID(ctx, repo.ID); !got.VisibilityCheckedAt.IsZero() {
		t.Errorf("VisibilityCheckedAt before any answer = %v, want zero", got.VisibilityCheckedAt)
	}

	// The public-reports switch rides UpdateRepo; visibility and its
	// checked-at stamp do not — only SetRepoVisibility writes them, so a
	// full-row save carrying stale values cannot revert a concurrent
	// refresh.
	flippedAt := time.Now()
	if err := st.SetRepoVisibility(ctx, repo.ID, store.VisibilityPrivate, flippedAt); err != nil {
		t.Fatal(err)
	}
	repo.Visibility = store.VisibilityPublic // stale in-memory values
	repo.VisibilityCheckedAt = time.Time{}
	repo.PublicReportsDisabled = true
	if err := st.UpdateRepo(ctx, repo); err != nil {
		t.Fatal(err)
	}
	if got, _ = st.RepoByID(ctx, repo.ID); got.Visibility != store.VisibilityPrivate || !got.PublicReportsDisabled ||
		got.DefaultBranch != "develop" {
		t.Errorf("after stale-visibility UpdateRepo: %+v", got)
	}
	if got.VisibilityCheckedAt.IsZero() {
		t.Error("SetRepoVisibility did not stamp VisibilityCheckedAt (or UpdateRepo cleared it)")
	}

	// An answer whose ask predates the stored stamp lost the race and is
	// skipped without error; a later ask wins.
	if err := st.SetRepoVisibility(ctx, repo.ID, store.VisibilityPublic, flippedAt.Add(-time.Second)); err != nil {
		t.Fatal(err)
	}
	if got, _ = st.RepoByID(ctx, repo.ID); got.Visibility != store.VisibilityPrivate {
		t.Errorf("a stale answer overwrote a fresher one: %q", got.Visibility)
	}
	if err := st.SetRepoVisibility(ctx, repo.ID, store.VisibilityPublic, flippedAt.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if got, _ = st.RepoByID(ctx, repo.ID); got.Visibility != store.VisibilityPublic {
		t.Errorf("a fresher answer was refused: %q", got.Visibility)
	}

	// Missing rows yield ErrNotFound.
	if err := st.UpdateRepo(ctx, &store.Repo{ID: 9999, Slug: "x/y", Token: "t"}); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("UpdateRepo missing = %v", err)
	}
	if _, err := st.RepoBySlug(ctx, "bitbucket", "no/such"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("RepoBySlug missing = %v", err)
	}
	if err := st.SetRepoVisibility(ctx, 9999, store.VisibilityPublic, time.Now()); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("SetRepoVisibility missing = %v", err)
	}
}

// TestDeleteWorkspaceCascade proves the settings-page delete removes the
// workspace's repos (and their uploads, via ON DELETE CASCADE) by slug
// prefix, while leaving repos of a different workspace that merely shares
// a name-prefix substring untouched.
// publicRepoRefs drives the sitemap listing: only forge-public repos
// with public reports on, ordered by forge then slug, capped by limit.
func publicRepoRefs(t *testing.T, newStore func(*testing.T) store.Store) {
	st := newStore(t)
	ctx := t.Context()
	mk := func(forge, slug, visibility string, disabled bool) {
		t.Helper()
		r := &store.Repo{Forge: forge, Slug: slug, Token: forge + "-" + slug, DefaultBranch: "main", PublicReportsDisabled: disabled}
		if err := st.CreateRepo(ctx, r); err != nil {
			t.Fatal(err)
		}
		if err := st.SetRepoVisibility(ctx, r.ID, visibility, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	mk("gitlab", "acme/widgets", store.VisibilityPublic, false)
	mk("bitbucket", "zeta/tools", store.VisibilityPublic, false)
	mk("bitbucket", "acme/widgets", store.VisibilityPublic, false)
	mk("github", "acme/widgets", store.VisibilityPrivate, false)
	mk("github", "acme/hidden", store.VisibilityPublic, true)

	got, err := st.PublicRepoRefs(ctx, 0)
	if err != nil {
		t.Fatal(err)
	}
	want := []store.RepoRef{
		{Forge: "bitbucket", Slug: "acme/widgets"},
		{Forge: "bitbucket", Slug: "zeta/tools"},
		{Forge: "gitlab", Slug: "acme/widgets"},
	}
	if !slices.Equal(got, want) {
		t.Errorf("PublicRepoRefs = %v, want %v", got, want)
	}
	if got, _ := st.PublicRepoRefs(ctx, 2); !slices.Equal(got, want[:2]) {
		t.Errorf("PublicRepoRefs(limit 2) = %v, want %v", got, want[:2])
	}
}

// ListWorkspaceRepos is Workspace.Owns as a query: the forge must match,
// nested projects count, and a prefix is compared byte for byte — no
// pattern characters, no case folding, and no neighbour whose name only
// starts the same ("acme-x", "acme0"). Deleting the workspace takes the
// same repos with it.
func listWorkspaceRepos(t *testing.T, newStore func(*testing.T) store.Store) {
	st := newStore(t)
	ctx := t.Context()
	for _, r := range []struct{ forge, slug string }{
		{"gitlab", "acme/api"}, {"gitlab", "acme/team/web"}, {"gitlab", "acmeco/api"},
		{"github", "acme/api"}, {"gitlab", "a_b/x"}, {"gitlab", "axb/x"},
		{"gitlab", "acme-x/api"}, {"gitlab", "acme0/api"}, {"gitlab", "Acme/api"}, {"gitlab", "émile/x"},
	} {
		if err := st.CreateRepo(ctx, &store.Repo{Forge: r.forge, Slug: r.slug, Token: r.forge + r.slug, DefaultBranch: "main"}); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		forge, prefix string
		want          []string
	}{
		{"gitlab", "acme", []string{"acme/api", "acme/team/web"}},
		{"gitlab", "acme/team", []string{"acme/team/web"}},
		{"github", "acme", []string{"acme/api"}},
		{"gitlab", "a_b", []string{"a_b/x"}},
		{"gitlab", "Acme", []string{"Acme/api"}},
		{"gitlab", "émile", []string{"émile/x"}},
		{"gitlab", "acme-", nil},
		{"gitlab", "nobody", nil},
	} {
		repos, err := st.ListWorkspaceRepos(ctx, tc.forge, tc.prefix)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, r := range repos {
			got = append(got, r.Slug)
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("ListWorkspaceRepos(%s, %s) = %v, want %v", tc.forge, tc.prefix, got, tc.want)
		}
	}

	ws := &store.Workspace{Forge: "gitlab", Prefix: "acme", Token: "ws-acme", DefaultBranch: "main"}
	if err := st.CreateWorkspace(ctx, ws); err != nil {
		t.Fatal(err)
	}
	if err := st.DeleteWorkspace(ctx, ws.ID); err != nil {
		t.Fatal(err)
	}
	all, err := st.ListRepos(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var left []string
	for _, r := range all {
		left = append(left, r.Forge+":"+r.Slug)
	}
	slices.Sort(left)
	want := []string{"github:acme/api", "gitlab:Acme/api", "gitlab:a_b/x", "gitlab:acme-x/api", "gitlab:acme0/api",
		"gitlab:acmeco/api", "gitlab:axb/x", "gitlab:émile/x"}
	slices.Sort(want)
	if !slices.Equal(left, want) {
		t.Errorf("repos after deleting gitlab:acme = %v, want %v", left, want)
	}
}
