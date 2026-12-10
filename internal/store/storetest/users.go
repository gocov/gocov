package storetest

import (
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/gocov/gocov/internal/store"
)

func userLifecycle(t *testing.T, newStore func(*testing.T) store.Store) {
	st := newStore(t)
	ctx := t.Context()

	u := &store.User{Forge: "bitbucket", ForgeUUID: "{u1}", Email: "jane@example.com", DisplayName: "Jane Dev",
		ForgeWorkspaces: []string{"acme", "personal"}, ForgeOwnedWorkspaces: []string{"personal"}}
	if err := st.UpsertUser(ctx, u); err != nil {
		t.Fatal(err)
	}
	if u.ID == 0 || u.CreatedAt.IsZero() || u.LastLoginAt.IsZero() {
		t.Fatalf("UpsertUser did not fill ID/CreatedAt/LastLoginAt: %+v", u)
	}

	// A second login by the same forge account refreshes the same row,
	// including the forge workspace snapshot.
	again := &store.User{Forge: "bitbucket", ForgeUUID: "{u1}", Email: "jane@new.example", DisplayName: "Jane Renamed",
		ForgeWorkspaces: []string{"acme", "newco"}, ForgeOwnedWorkspaces: []string{"acme", "newco"}}
	if err := st.UpsertUser(ctx, again); err != nil {
		t.Fatal(err)
	}
	if again.ID != u.ID {
		t.Errorf("second login created a new row: %d != %d", again.ID, u.ID)
	}
	got, err := st.UserByID(ctx, u.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Email != "jane@new.example" || got.DisplayName != "Jane Renamed" {
		t.Errorf("fields not refreshed: %+v", got)
	}
	if !reflect.DeepEqual(got.ForgeWorkspaces, []string{"acme", "newco"}) {
		t.Errorf("forge workspaces not refreshed: %v", got.ForgeWorkspaces)
	}
	if !reflect.DeepEqual(got.ForgeOwnedWorkspaces, []string{"acme", "newco"}) {
		t.Errorf("owned forge workspaces not refreshed: %v", got.ForgeOwnedWorkspaces)
	}
	if got.LastLoginAt.Before(u.LastLoginAt) {
		t.Errorf("last_login_at went backwards: %v < %v", got.LastLoginAt, u.LastLoginAt)
	}

	// Same UUID under another forge must not collide.
	other := &store.User{Forge: "github", ForgeUUID: "{u1}", Email: "x@example.com", DisplayName: "X"}
	if err := st.UpsertUser(ctx, other); err != nil {
		t.Fatal(err)
	}
	if other.ID == u.ID {
		t.Error("uniqueness must be per forge+UUID, not per UUID")
	}

	users, err := st.ListUsers(ctx)
	if err != nil || len(users) != 2 {
		t.Fatalf("ListUsers = %d users, %v", len(users), err)
	}

	if err := st.DeleteUser(ctx, u.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := st.UserByID(ctx, u.ID); !errors.Is(err, store.ErrNotFound) {
		t.Error("user survived deletion")
	}
	if err := st.DeleteUser(ctx, u.ID); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("second delete = %v, want ErrNotFound", err)
	}
}

func mcpAuthLifecycle(t *testing.T, newStore func(*testing.T) store.Store) {
	st := newStore(t)
	ctx := t.Context()

	u := &store.User{Forge: "github", ForgeUUID: "m1", Email: "m@example.com", DisplayName: "M"}
	if err := st.UpsertUser(ctx, u); err != nil {
		t.Fatal(err)
	}

	// A code is good for exactly one exchange.
	code := &store.OAuthCode{CodeHash: "code-live", UserID: u.ID, ClientID: "client",
		RedirectURI: "https://client.example/cb", CodeChallenge: "challenge", ExpiresAt: time.Now().Add(time.Minute)}
	if err := st.CreateOAuthCode(ctx, code); err != nil {
		t.Fatal(err)
	}
	got, err := st.ConsumeOAuthCode(ctx, "code-live")
	if err != nil || got.UserID != u.ID || got.ClientID != "client" || got.RedirectURI != code.RedirectURI || got.CodeChallenge != "challenge" {
		t.Fatalf("ConsumeOAuthCode = %+v, %v", got, err)
	}
	if _, err := st.ConsumeOAuthCode(ctx, "code-live"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("second exchange = %v, want ErrNotFound", err)
	}
	expiredCode := &store.OAuthCode{CodeHash: "code-expired", UserID: u.ID, ExpiresAt: time.Now().Add(-time.Second)}
	if err := st.CreateOAuthCode(ctx, expiredCode); err != nil {
		t.Fatal(err)
	}
	if _, err := st.ConsumeOAuthCode(ctx, "code-expired"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("expired code exchanged: %v", err)
	}

	tok := &store.MCPToken{TokenHash: "token-live", UserID: u.ID, ClientName: "Claude", ExpiresAt: time.Now().Add(time.Hour)}
	if err := st.CreateMCPToken(ctx, tok); err != nil {
		t.Fatal(err)
	}
	if tok.CreatedAt.IsZero() {
		t.Error("CreateMCPToken did not fill CreatedAt")
	}
	if got, err := st.UserByMCPToken(ctx, "token-live"); err != nil || got.ID != u.ID {
		t.Fatalf("UserByMCPToken = %v, %v", got, err)
	}
	expired := &store.MCPToken{TokenHash: "token-expired", UserID: u.ID, ExpiresAt: time.Now().Add(-time.Minute)}
	if err := st.CreateMCPToken(ctx, expired); err != nil {
		t.Fatal(err)
	}
	if _, err := st.UserByMCPToken(ctx, "token-expired"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("expired token authenticated: %v", err)
	}
	// An MCP token is no session, and a session no MCP token.
	if _, err := st.UserBySession(ctx, "token-live"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("MCP token opened a session: %v", err)
	}

	// Both go with their user.
	pending := &store.OAuthCode{CodeHash: "code-cascade", UserID: u.ID, ExpiresAt: time.Now().Add(time.Minute)}
	if err := st.CreateOAuthCode(ctx, pending); err != nil {
		t.Fatal(err)
	}
	if err := st.DeleteUser(ctx, u.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := st.UserByMCPToken(ctx, "token-live"); !errors.Is(err, store.ErrNotFound) {
		t.Error("MCP token survived user deletion")
	}
	if _, err := st.ConsumeOAuthCode(ctx, "code-cascade"); !errors.Is(err, store.ErrNotFound) {
		t.Error("authorization code survived user deletion")
	}
}

func sessionLifecycle(t *testing.T, newStore func(*testing.T) store.Store) {
	st := newStore(t)
	ctx := t.Context()

	u := &store.User{Forge: "bitbucket", ForgeUUID: "{s1}", Email: "s@example.com", DisplayName: "S"}
	if err := st.UpsertUser(ctx, u); err != nil {
		t.Fatal(err)
	}

	sess := &store.Session{TokenHash: "hash-live", UserID: u.ID, ExpiresAt: time.Now().Add(time.Hour)}
	if err := st.CreateSession(ctx, sess); err != nil {
		t.Fatal(err)
	}
	if sess.CreatedAt.IsZero() {
		t.Error("CreateSession did not fill CreatedAt")
	}
	got, err := st.UserBySession(ctx, "hash-live")
	if err != nil || got.ID != u.ID {
		t.Fatalf("UserBySession = %v, %v", got, err)
	}

	// A session past expiry never authenticates.
	expired := &store.Session{TokenHash: "hash-expired", UserID: u.ID, ExpiresAt: time.Now().Add(-time.Minute)}
	if err := st.CreateSession(ctx, expired); err != nil {
		t.Fatal(err)
	}
	if _, err := st.UserBySession(ctx, "hash-expired"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("expired session authenticated: %v", err)
	}

	// Logout invalidates server-side immediately.
	if err := st.DeleteSession(ctx, "hash-live"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.UserBySession(ctx, "hash-live"); !errors.Is(err, store.ErrNotFound) {
		t.Error("deleted session still authenticates")
	}
	if err := st.DeleteSession(ctx, "hash-live"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("second delete = %v, want ErrNotFound", err)
	}

	// Deleting a user deletes their sessions.
	sess2 := &store.Session{TokenHash: "hash-cascade", UserID: u.ID, ExpiresAt: time.Now().Add(time.Hour)}
	if err := st.CreateSession(ctx, sess2); err != nil {
		t.Fatal(err)
	}
	if err := st.DeleteUser(ctx, u.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := st.UserBySession(ctx, "hash-cascade"); !errors.Is(err, store.ErrNotFound) {
		t.Error("session survived user deletion")
	}
}

func workspaceMembership(t *testing.T, newStore func(*testing.T) store.Store) {
	st := newStore(t)
	ctx := t.Context()

	u := &store.User{Forge: "bitbucket", ForgeUUID: "{m1}", DisplayName: "Member"}
	if err := st.UpsertUser(ctx, u); err != nil {
		t.Fatal(err)
	}
	acme := &store.Workspace{Forge: "bitbucket", Prefix: "acme", Token: "tok-acme"}
	beta := &store.Workspace{Forge: "bitbucket", Prefix: "beta", Token: "tok-beta"}
	for _, w := range []*store.Workspace{acme, beta} {
		if err := st.CreateWorkspace(ctx, w); err != nil {
			t.Fatal(err)
		}
	}

	prefixes := func() []string {
		t.Helper()
		wss, err := st.ListWorkspacesForUser(ctx, u.ID)
		if err != nil {
			t.Fatal(err)
		}
		out := make([]string, len(wss))
		for i, w := range wss {
			out[i] = w.Prefix
		}
		return out
	}
	roles := func() []store.Membership {
		t.Helper()
		ms, err := st.ListMembershipsForUser(ctx, u.ID)
		if err != nil {
			t.Fatal(err)
		}
		return ms
	}
	owner := func(ws *store.Workspace) store.Membership {
		return store.Membership{WorkspaceID: ws.ID, Role: store.RoleOwner}
	}
	member := func(ws *store.Workspace) store.Membership {
		return store.Membership{WorkspaceID: ws.ID, Role: store.RoleMember}
	}

	// Initial sync attaches both, ordered by prefix, each in its role.
	if err := st.SetUserMemberships(ctx, u.ID, []store.Membership{member(beta), owner(acme)}); err != nil {
		t.Fatal(err)
	}
	if got := prefixes(); !reflect.DeepEqual(got, []string{"acme", "beta"}) {
		t.Fatalf("after sync: %v, want [acme beta]", got)
	}
	if got := roles(); !reflect.DeepEqual(got, []store.Membership{owner(acme), member(beta)}) {
		t.Fatalf("roles after sync: %+v", got)
	}

	// Re-running with the same set is idempotent (no duplicate rows).
	if err := st.SetUserMemberships(ctx, u.ID, []store.Membership{owner(acme), member(beta)}); err != nil {
		t.Fatal(err)
	}
	if n := len(roles()); n != 2 {
		t.Fatalf("idempotent re-sync produced %d rows, want 2", n)
	}

	// A role change on the forge lands on the existing row: demoted in
	// acme, promoted in beta.
	if err := st.SetUserMemberships(ctx, u.ID, []store.Membership{member(acme), owner(beta)}); err != nil {
		t.Fatal(err)
	}
	if got := roles(); !reflect.DeepEqual(got, []store.Membership{member(acme), owner(beta)}) {
		t.Fatalf("roles after role change: %+v", got)
	}
	if n := len(roles()); n != 2 {
		t.Fatalf("role change produced %d rows, want 2", n)
	}

	// A membership admits nothing but the two roles.
	if err := st.SetUserMemberships(ctx, u.ID, []store.Membership{{WorkspaceID: acme.ID, Role: "admin"}}); err == nil {
		t.Fatal("an unknown role must be rejected")
	}

	// Dropping beta on the forge removes only that membership.
	if err := st.SetUserMemberships(ctx, u.ID, []store.Membership{owner(acme)}); err != nil {
		t.Fatal(err)
	}
	if got := prefixes(); !reflect.DeepEqual(got, []string{"acme"}) {
		t.Fatalf("after drop: %v, want [acme]", got)
	}

	// Deleting the workspace cascades the membership away.
	if err := st.DeleteWorkspace(ctx, acme.ID); err != nil {
		t.Fatal(err)
	}
	if got := prefixes(); len(got) != 0 {
		t.Fatalf("membership survived workspace deletion: %v", got)
	}

	// Re-attach, then delete the user: memberships cascade on that side too.
	if err := st.SetUserMemberships(ctx, u.ID, []store.Membership{member(beta)}); err != nil {
		t.Fatal(err)
	}
	if err := st.DeleteUser(ctx, u.ID); err != nil {
		t.Fatal(err)
	}
	if n := len(roles()); n != 0 {
		t.Fatalf("membership survived user deletion: %d rows", n)
	}

	// An empty sync clears everything and is safe on a user with no rows.
	other := &store.User{Forge: "bitbucket", ForgeUUID: "{m2}", DisplayName: "Other"}
	if err := st.UpsertUser(ctx, other); err != nil {
		t.Fatal(err)
	}
	if err := st.SetUserMemberships(ctx, other.ID, nil); err != nil {
		t.Fatalf("empty sync on fresh user: %v", err)
	}
	if got, err := st.ListMembershipsForUser(ctx, other.ID); err != nil || len(got) != 0 {
		t.Fatalf("memberships of a fresh user = %v, %v", got, err)
	}
}

// A caller that mutates the slices it passed in or got back never reaches
// the stored row: postgres hands back fresh slices on every read, and the
// memory store must too, since handler tests stand on it.
func usersNeverAliasForgeWorkspaces(t *testing.T, newStore func(*testing.T) store.Store) {
	ctx := t.Context()
	s := newStore(t)
	u := &store.User{Forge: "github", ForgeUUID: "1", ForgeWorkspaces: []string{"acme"}, ForgeOwnedWorkspaces: []string{"acme"}}
	if err := s.UpsertUser(ctx, u); err != nil {
		t.Fatal(err)
	}
	u.ForgeWorkspaces[0] = "mutated-after-upsert"

	got, err := s.UserByID(ctx, u.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got.ForgeWorkspaces, []string{"acme"}) {
		t.Fatalf("stored workspaces follow the caller's slice: %v", got.ForgeWorkspaces)
	}
	got.ForgeWorkspaces[0] = "mutated-after-read"
	got.ForgeOwnedWorkspaces[0] = "mutated-after-read"

	again, err := s.UserByID(ctx, u.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(again.ForgeWorkspaces, []string{"acme"}) || !reflect.DeepEqual(again.ForgeOwnedWorkspaces, []string{"acme"}) {
		t.Fatalf("read result aliases the store: %v %v", again.ForgeWorkspaces, again.ForgeOwnedWorkspaces)
	}

	// Re-login replaces the snapshot; the caller's new slice must not be
	// adopted either.
	relogin := &store.User{Forge: "github", ForgeUUID: "1", ForgeWorkspaces: []string{"acme", "newco"}}
	if err := s.UpsertUser(ctx, relogin); err != nil {
		t.Fatal(err)
	}
	relogin.ForgeWorkspaces[1] = "mutated"
	final, _ := s.UserByID(ctx, u.ID)
	if !reflect.DeepEqual(final.ForgeWorkspaces, []string{"acme", "newco"}) {
		t.Fatalf("re-login snapshot aliased: %v", final.ForgeWorkspaces)
	}
}
