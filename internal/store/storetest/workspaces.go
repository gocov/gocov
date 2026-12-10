package storetest

import (
	"errors"
	"reflect"
	"testing"

	"github.com/gocov/gocov/internal/store"
)

func workspaceLifecycle(t *testing.T, newStore func(*testing.T) store.Store) {
	st := newStore(t)
	ctx := t.Context()

	minDiff := 70.0
	w := &store.Workspace{
		Forge: "bitbucket", Prefix: "acme", Token: "ws-tok", DefaultBranch: "development",
		Gate:                 store.Gate{MinDiffCoverage: &minDiff},
		GitHubInstallationID: 42,
	}
	if err := st.CreateWorkspace(ctx, w); err != nil {
		t.Fatal(err)
	}
	if w.ID == 0 || w.CreatedAt.IsZero() {
		t.Fatalf("CreateWorkspace did not fill ID/CreatedAt: %+v", w)
	}

	for name, get := range map[string]func() (*store.Workspace, error){
		"by prefix": func() (*store.Workspace, error) { return st.WorkspaceByPrefix(ctx, "bitbucket", "acme") },
		"by token":  func() (*store.Workspace, error) { return st.WorkspaceByToken(ctx, "ws-tok") },
	} {
		got, err := get()
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got.Prefix != "acme" || got.DefaultBranch != "development" {
			t.Errorf("%s: %+v", name, got)
		}
		if got.Gate.MinDiffCoverage == nil || *got.Gate.MinDiffCoverage != 70 {
			t.Errorf("%s gate: %+v", name, got.Gate)
		}
		if got.GitHubInstallationID != 42 || got.GitHubAppBroken {
			t.Errorf("%s github app link: id = %d, broken = %v", name, got.GitHubInstallationID, got.GitHubAppBroken)
		}
	}

	// Unique constraints — per forge: the GitHub org "acme" is a tenant
	// of its own beside the Bitbucket workspace.
	if err := st.CreateWorkspace(ctx, &store.Workspace{Forge: "bitbucket", Prefix: "acme", Token: "other", DefaultBranch: "main"}); err == nil {
		t.Error("duplicate prefix must fail")
	}
	gh := &store.Workspace{Forge: "github", Prefix: "acme", Token: "gh-tok", DefaultBranch: "main"}
	if err := st.CreateWorkspace(ctx, gh); err != nil {
		t.Fatalf("same prefix on another forge: %v", err)
	}
	if got, err := st.WorkspaceByPrefix(ctx, "github", "acme"); err != nil || got.ID != gh.ID {
		t.Errorf("WorkspaceByPrefix(github) = %+v, %v; want the github row", got, err)
	}
	if err := st.DeleteWorkspace(ctx, gh.ID); err != nil {
		t.Fatal(err)
	}
	if err := st.CreateWorkspace(ctx, &store.Workspace{Forge: "bitbucket", Prefix: "beta", Token: "ws-tok", DefaultBranch: "main"}); err == nil {
		t.Error("duplicate token must fail")
	}

	// List is sorted by prefix.
	if err := st.CreateWorkspace(ctx, &store.Workspace{Forge: "bitbucket", Prefix: "aaa", Token: "tok-2", DefaultBranch: "main"}); err != nil {
		t.Fatal(err)
	}
	list, err := st.ListWorkspaces(ctx)
	if err != nil || len(list) != 2 || list[0].Prefix != "aaa" || list[1].Prefix != "acme" {
		t.Errorf("ListWorkspaces = %+v (err %v)", list, err)
	}

	// Update (rotation) and stale-token lookups.
	w.Token = "ws-tok-2"
	w.DefaultBranch = "trunk"
	w.GitHubAppBroken = true
	if err := st.UpdateWorkspace(ctx, w); err != nil {
		t.Fatal(err)
	}
	if _, err := st.WorkspaceByToken(ctx, "ws-tok"); !errors.Is(err, store.ErrNotFound) {
		t.Error("old token still resolves")
	}
	got, err := st.WorkspaceByPrefix(ctx, "bitbucket", "acme")
	if err != nil || got.Token != "ws-tok-2" || got.DefaultBranch != "trunk" {
		t.Errorf("after update: %+v (err %v)", got, err)
	}
	if !got.GitHubAppBroken {
		t.Error("broken flag not persisted")
	}

	// Delete; missing rows yield ErrNotFound.
	if err := st.DeleteWorkspace(ctx, w.ID); err != nil {
		t.Fatal(err)
	}
	if err := st.DeleteWorkspace(ctx, w.ID); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("second delete = %v", err)
	}
	if err := st.UpdateWorkspace(ctx, &store.Workspace{ID: 9999, Prefix: "x", Token: "y"}); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("update missing = %v", err)
	}
}

func deleteWorkspaceCascade(t *testing.T, newStore func(*testing.T) store.Store) {
	st := newStore(t)
	ctx := t.Context()

	ws := &store.Workspace{Forge: "github", Prefix: "acme", Token: "acme-tok", DefaultBranch: "main"}
	if err := st.CreateWorkspace(ctx, ws); err != nil {
		t.Fatal(err)
	}
	mkRepo := func(forge, slug string) *store.Repo {
		t.Helper()
		r := &store.Repo{Forge: forge, Slug: slug, Token: "t-" + forge + "-" + slug, DefaultBranch: "main"}
		if err := st.CreateRepo(ctx, r); err != nil {
			t.Fatal(err)
		}
		u := &store.Upload{RepoID: r.ID, CommitSHA: "c1", Branch: "main", Format: "go",
			TotalPct: 50, CoveredStmts: 1, TotalStmts: 2, RawBlobKey: "b/" + forge + "/" + slug}
		if err := st.CreateUpload(ctx, u, nil); err != nil {
			t.Fatal(err)
		}
		return r
	}
	inside := mkRepo("github", "acme/widgets")
	// "acme-labs/x" shares the "acme" text but is NOT under the "acme/"
	// prefix, so the cascade must spare it.
	outside := mkRepo("github", "acme-labs/x")
	// The same prefix on another forge is another tenant's repo, uploads
	// and all.
	elsewhere := mkRepo("gitlab", "acme/widgets")

	if err := st.DeleteWorkspace(ctx, ws.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := st.WorkspaceByPrefix(ctx, "bitbucket", "acme"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("workspace survived: %v", err)
	}
	if _, err := st.RepoByID(ctx, inside.ID); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("in-prefix repo survived the cascade: %v", err)
	}
	if _, err := st.RepoByID(ctx, outside.ID); err != nil {
		t.Errorf("out-of-prefix repo was wrongly deleted: %v", err)
	}
	if _, err := st.RepoByID(ctx, elsewhere.ID); err != nil {
		t.Errorf("same-prefix repo on another forge was cascaded away: %v", err)
	}
}

func registerWorkspace(t *testing.T, newStore func(*testing.T) store.Store) {
	st := newStore(t)
	ctx := t.Context()

	u := &store.User{Forge: "bitbucket", ForgeUUID: "{r1}", DisplayName: "Founder"}
	if err := st.UpsertUser(ctx, u); err != nil {
		t.Fatal(err)
	}

	// Registration creates the workspace and its first membership together.
	w := &store.Workspace{Forge: "bitbucket", Prefix: "startup", Token: "reg-tok", DefaultBranch: "main"}
	if err := st.RegisterWorkspace(ctx, w, u.ID); err != nil {
		t.Fatal(err)
	}
	if w.ID == 0 || w.CreatedAt.IsZero() {
		t.Fatalf("RegisterWorkspace did not fill ID/CreatedAt: %+v", w)
	}
	wss, err := st.ListWorkspacesForUser(ctx, u.ID)
	if err != nil || len(wss) != 1 || wss[0].Prefix != "startup" {
		t.Fatalf("memberships after registration = %v, %v", wss, err)
	}
	// ...and the founder is its owner.
	ms, err := st.ListMembershipsForUser(ctx, u.ID)
	if err != nil || !reflect.DeepEqual(ms, []store.Membership{{WorkspaceID: w.ID, Role: store.RoleOwner}}) {
		t.Fatalf("roles after registration = %+v, %v", ms, err)
	}

	// A losing duplicate claim fails atomically: no workspace row, no
	// membership row, and the winner's registration is untouched.
	other := &store.User{Forge: "bitbucket", ForgeUUID: "{r2}", DisplayName: "Latecomer"}
	if err := st.UpsertUser(ctx, other); err != nil {
		t.Fatal(err)
	}
	dup := &store.Workspace{Forge: "bitbucket", Prefix: "startup", Token: "other-tok", DefaultBranch: "main"}
	if err := st.RegisterWorkspace(ctx, dup, other.ID); err == nil {
		t.Fatal("duplicate registration must fail")
	}
	if wss, _ := st.ListWorkspacesForUser(ctx, other.ID); len(wss) != 0 {
		t.Errorf("failed registration left memberships: %v", wss)
	}
	if got, err := st.WorkspaceByPrefix(ctx, "bitbucket", "startup"); err != nil || got.Token != "reg-tok" {
		t.Errorf("winner's workspace disturbed: %+v (err %v)", got, err)
	}
}

// A grant write aimed at another forge's workspace finds
// nothing to update.
func workspaceGrantStaysOnItsForge(t *testing.T, newStore func(*testing.T) store.Store) {
	ctx := t.Context()
	s := newStore(t)
	w := &store.Workspace{Forge: "gitlab", Prefix: "acme"}
	if err := s.CreateWorkspace(ctx, w); err != nil {
		t.Fatal(err)
	}
	if err := s.SetWorkspaceGrant(ctx, w.ID, "gitlab", store.Grant{Account: "covbot"}); err != nil {
		t.Fatal(err)
	}
	for _, forge := range []string{"bitbucket", "github"} {
		if err := s.SetWorkspaceGrant(ctx, w.ID, forge, store.Grant{Account: "other"}); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("SetWorkspaceGrant(%s) on a gitlab workspace = %v, want ErrNotFound", forge, err)
		}
	}
	if got, _ := s.WorkspaceByPrefix(ctx, "gitlab", "acme"); got.Grant.Account != "covbot" {
		t.Errorf("grant = %+v, want covbot untouched", got.Grant)
	}
}

// The connection-upkeep flag writes change their flag and nothing else,
// and only while the connection they were decided on is still the stored
// one: a read made before a slow forge call must not undo a rotated upload
// token, nor bring back a disconnected grant.
func connectionFlagWritesAreNarrow(t *testing.T, newStore func(*testing.T) store.Store) {
	ctx := t.Context()
	s := newStore(t)
	gh := &store.Workspace{Forge: "github", Prefix: "acme", Token: "tok-1", GitHubInstallationID: 7}
	if err := s.CreateWorkspace(ctx, gh); err != nil {
		t.Fatal(err)
	}
	if err := s.SetGitHubAppBroken(ctx, gh.ID, 7, true); err != nil {
		t.Fatal(err)
	}
	got, _ := s.WorkspaceByPrefix(ctx, "github", "acme")
	if !got.GitHubAppBroken || got.Token != "tok-1" {
		t.Errorf("after SetGitHubAppBroken: %+v, want broken with the token untouched", got)
	}
	// Reconnected to another installation meanwhile: no effect.
	if err := s.SetGitHubAppBroken(ctx, gh.ID, 8, false); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.WorkspaceByPrefix(ctx, "github", "acme"); !got.GitHubAppBroken {
		t.Error("a flag write for another installation changed the workspace")
	}

	bb := &store.Workspace{Forge: "bitbucket", Prefix: "team", Token: "tok-2"}
	if err := s.CreateWorkspace(ctx, bb); err != nil {
		t.Fatal(err)
	}
	if err := s.SetWorkspaceGrant(ctx, bb.ID, "bitbucket", store.Grant{Account: "covbot", RefreshToken: "rt"}); err != nil {
		t.Fatal(err)
	}
	if err := s.MarkWorkspaceGrantBroken(ctx, bb.ID, "bitbucket", "someone-else"); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.WorkspaceByPrefix(ctx, "bitbucket", "team"); got.Grant.Broken {
		t.Error("marking another account's grant broken changed this one")
	}
	if err := s.MarkWorkspaceGrantBroken(ctx, bb.ID, "bitbucket", "covbot"); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.WorkspaceByPrefix(ctx, "bitbucket", "team"); !got.Grant.Broken || got.Grant.Account != "covbot" || got.Grant.RefreshToken != "rt" {
		t.Errorf("grant = %+v, want covbot's grant kept and marked broken", got.Grant)
	}
	// Disconnected meanwhile: marking does not bring anything back.
	if err := s.SetWorkspaceGrant(ctx, bb.ID, "bitbucket", store.Grant{}); err != nil {
		t.Fatal(err)
	}
	if err := s.MarkWorkspaceGrantBroken(ctx, bb.ID, "bitbucket", "covbot"); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.WorkspaceByPrefix(ctx, "bitbucket", "team"); got.Grant != (store.Grant{}) {
		t.Errorf("grant = %+v after marking a disconnected grant, want it empty", got.Grant)
	}
	if err := s.MarkWorkspaceGrantBroken(ctx, gh.ID, "github", "covbot"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("MarkWorkspaceGrantBroken(github) = %v, want ErrNotFound", err)
	}
}
