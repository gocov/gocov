// Package memory provides an in-memory store.Store for tests and the
// gocov-preview harness.
package memory

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/gocov/gocov/internal/store"
)

// Store is an in-memory implementation of store.Store. Safe for concurrent use.
type Store struct {
	mu         sync.Mutex
	repoSeq    int64
	upSeq      int64
	wsSeq      int64
	userSeq    int64
	crSeq      int64
	testSeq    int64
	repos      map[int64]*store.Repo
	uploads    map[int64]*store.Upload
	files      map[int64][]*store.UploadFile // keyed by upload ID
	reports    map[int64]*store.CommitReport // merged reports, keyed by report ID
	crLocks    map[string]*sync.Mutex        // per-commit recompute locks
	grantLocks map[int64]*sync.Mutex         // per-workspace grant-refresh locks
	crLease    map[string]time.Time          // per-commit push lease expiry, keyed by commitKey
	crStatus   map[string]int64              // last pushed status version, keyed by commitKey
	workspaces map[int64]*store.Workspace
	users      map[int64]*store.User
	sessions   map[string]*store.Session      // keyed by token hash
	oauthCodes map[string]*store.OAuthCode    // keyed by code hash
	mcpTokens  map[string]*store.MCPToken     // keyed by token hash
	members    map[int64]map[int64]store.Role // userID -> workspace ID -> role
	tokenless  map[string]bool                // accepted tokenless (repo, kind, run, attempt, part) claims
	testRuns   map[int64]*store.TestRun       // keyed by run ID
	testCases  map[int64][]store.TestCase     // keyed by run ID
}

// New returns an empty in-memory store.
func New() *Store {
	return &Store{
		repos:      map[int64]*store.Repo{},
		uploads:    map[int64]*store.Upload{},
		files:      map[int64][]*store.UploadFile{},
		reports:    map[int64]*store.CommitReport{},
		crLocks:    map[string]*sync.Mutex{},
		grantLocks: map[int64]*sync.Mutex{},
		crLease:    map[string]time.Time{},
		crStatus:   map[string]int64{},
		workspaces: map[int64]*store.Workspace{},
		users:      map[int64]*store.User{},
		sessions:   map[string]*store.Session{},
		oauthCodes: map[string]*store.OAuthCode{},
		mcpTokens:  map[string]*store.MCPToken{},
		members:    map[int64]map[int64]store.Role{},
		tokenless:  map[string]bool{},
		testRuns:   map[int64]*store.TestRun{},
		testCases:  map[int64][]store.TestCase{},
	}
}

// find returns a value of m that keep admits, or nil. Every lookup here is
// by a column Postgres keeps unique, so at most one value can match and
// the map's iteration order does not matter. Callers hold s.mu.
func find[K comparable, V any](m map[K]*V, keep func(*V) bool) *V {
	for _, v := range m {
		if keep(v) {
			return v
		}
	}
	return nil
}

// atMost applies the limit convention of every list query: a positive limit
// caps the result and anything else means all of it.
func atMost[S ~[]E, E any](s S, limit int) S {
	if limit > 0 {
		return s[:min(len(s), limit)]
	}
	return s
}

// mutexFor hands out the mutex under key, creating it on first use so a
// commit or workspace that has never been locked needs no registration.
func (s *Store) mutexFor[K comparable](locks map[K]*sync.Mutex, key K) *sync.Mutex {
	s.mu.Lock()
	defer s.mu.Unlock()
	m := locks[key]
	if m == nil {
		m = new(sync.Mutex)
		locks[key] = m
	}
	return m
}

func (s *Store) CreateRepo(_ context.Context, r *store.Repo) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	// Mirror the Postgres UNIQUE constraints; autoCreateRepo's concurrent
	// registration fallback relies on duplicate slugs failing.
	if find(s.repos, func(x *store.Repo) bool {
		return (x.Forge == r.Forge && x.Slug == r.Slug) || x.Token == r.Token
	}) != nil {
		return fmt.Errorf("memory: repo slug or token already exists")
	}
	s.repoSeq++
	r.ID = s.repoSeq
	if r.CreatedAt.IsZero() {
		r.CreatedAt = time.Now()
	}
	cp := copyRepo(r)
	// Only SetRepoVisibility writes the stamp (see the Store contract); a
	// fresh row starts as "never asked", mirroring Postgres's NULL default.
	cp.VisibilityCheckedAt = time.Time{}
	s.repos[r.ID] = cp
	return nil
}

// copyRepo deep-copies a repo so callers and the store never alias: the
// slice field would otherwise be shared, and Postgres hands back a fresh
// one on every read.
func copyRepo(r *store.Repo) *store.Repo {
	cp := new(*r)
	cp.IgnorePaths = slices.Clone(r.IgnorePaths)
	cp.CarryforwardParts = slices.Clone(r.CarryforwardParts)
	return cp
}

func (s *Store) UpdateRepo(_ context.Context, r *store.Repo) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	existing, ok := s.repos[r.ID]
	if !ok {
		return store.ErrNotFound
	}
	cp := copyRepo(r)
	if cp.CreatedAt.IsZero() {
		cp.CreatedAt = existing.CreatedAt
	}
	// Visibility and its checked-at stamp are SetRepoVisibility's alone
	// (see the Store contract): a full-row save must not revert a
	// concurrent refresh.
	cp.Visibility = existing.Visibility
	cp.VisibilityCheckedAt = existing.VisibilityCheckedAt
	s.repos[r.ID] = cp
	return nil
}

// The listing orders, matching postgres's ORDER BY forge, slug|prefix.
func byForgeSlug(a, b *store.Repo) int {
	return cmp.Or(cmp.Compare(a.Forge, b.Forge), cmp.Compare(a.Slug, b.Slug))
}

func byForgePrefix(a, b *store.Workspace) int {
	return cmp.Or(cmp.Compare(a.Forge, b.Forge), cmp.Compare(a.Prefix, b.Prefix))
}

func (s *Store) PublicRepoRefs(_ context.Context, limit int) ([]store.RepoRef, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var public []*store.Repo
	for _, r := range s.repos {
		if r.ReportsPublic() {
			public = append(public, r)
		}
	}
	slices.SortFunc(public, byForgeSlug)
	out := make([]store.RepoRef, 0, len(public))
	for _, r := range public {
		out = append(out, store.RepoRef{Forge: r.Forge, Slug: r.Slug})
	}
	return atMost(out, limit), nil
}

func (s *Store) SetRepoVisibility(_ context.Context, repoID int64, visibility string, checkedAt time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.repos[repoID]
	if !ok {
		return store.ErrNotFound
	}
	// A fresher answer already landed: skip, per the Store contract.
	if !r.VisibilityCheckedAt.IsZero() && !r.VisibilityCheckedAt.Before(checkedAt) {
		return nil
	}
	r.Visibility = visibility
	r.VisibilityCheckedAt = checkedAt
	return nil
}

func (s *Store) DeleteRepo(_ context.Context, id int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.repos[id]; !ok {
		return store.ErrNotFound
	}
	s.deleteRepoLocked(id)
	return nil
}

// deleteRepoLocked drops a repo with its uploads, upload files and commit
// reports — the ON DELETE CASCADE chain hanging off repos(id) in postgres.
// Callers hold s.mu.
func (s *Store) deleteRepoLocked(id int64) {
	for uid, u := range s.uploads {
		if u.RepoID == id {
			delete(s.uploads, uid)
			delete(s.files, uid)
		}
	}
	maps.DeleteFunc(s.reports, func(_ int64, cr *store.CommitReport) bool { return cr.RepoID == id })
	for rid, run := range s.testRuns {
		if run.RepoID == id {
			delete(s.testRuns, rid)
			delete(s.testCases, rid)
		}
	}
	delete(s.repos, id)
}

func (s *Store) RepoByID(_ context.Context, id int64) (*store.Repo, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.repos[id]
	if !ok {
		return nil, store.ErrNotFound
	}
	return copyRepo(r), nil
}

func (s *Store) RepoBySlug(_ context.Context, forge, slug string) (*store.Repo, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := find(s.repos, func(r *store.Repo) bool { return r.Forge == forge && r.Slug == slug })
	if r == nil {
		return nil, store.ErrNotFound
	}
	return copyRepo(r), nil
}

func (s *Store) RepoByToken(_ context.Context, token string) (*store.Repo, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := find(s.repos, func(r *store.Repo) bool { return r.Token == token })
	if r == nil {
		return nil, store.ErrNotFound
	}
	return copyRepo(r), nil
}

func (s *Store) ListRepos(_ context.Context) ([]*store.Repo, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]*store.Repo, 0, len(s.repos))
	for _, r := range s.repos {
		out = append(out, copyRepo(r))
	}
	slices.SortFunc(out, byForgeSlug)
	return out, nil
}

func (s *Store) ListWorkspaceRepos(_ context.Context, forge, prefix string) ([]*store.Repo, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	ws := &store.Workspace{Forge: forge, Prefix: prefix}
	var out []*store.Repo
	for _, r := range s.repos {
		if ws.Owns(r) {
			out = append(out, copyRepo(r))
		}
	}
	slices.SortFunc(out, byForgeSlug)
	return out, nil
}

func (s *Store) CreateWorkspace(_ context.Context, w *store.Workspace) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.createWorkspaceLocked(w)
}

func (s *Store) createWorkspaceLocked(w *store.Workspace) error {
	if find(s.workspaces, func(x *store.Workspace) bool {
		return (x.Forge == w.Forge && x.Prefix == w.Prefix) || x.Token == w.Token
	}) != nil {
		return fmt.Errorf("memory: workspace prefix or token already exists")
	}
	s.wsSeq++
	w.ID = s.wsSeq
	if w.CreatedAt.IsZero() {
		w.CreatedAt = time.Now()
	}
	s.workspaces[w.ID] = new(*w)
	return nil
}

func (s *Store) RegisterWorkspace(_ context.Context, w *store.Workspace, userID int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.users[userID]; !ok {
		return fmt.Errorf("memory: user %d does not exist", userID)
	}
	if err := s.createWorkspaceLocked(w); err != nil {
		return err
	}
	if s.members[userID] == nil {
		s.members[userID] = map[int64]store.Role{}
	}
	s.members[userID][w.ID] = store.RoleOwner
	return nil
}

func (s *Store) UpdateWorkspace(_ context.Context, w *store.Workspace) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	existing, ok := s.workspaces[w.ID]
	if !ok {
		return store.ErrNotFound
	}
	cp := new(*w)
	if cp.CreatedAt.IsZero() {
		cp.CreatedAt = existing.CreatedAt
	}
	// Mirror postgres: the grant columns belong exclusively to their
	// SetWorkspaceGrant — the tokens rotate on every use, and a full-row
	// write from an earlier read would resurrect a dead one.
	cp.Grant = existing.Grant
	s.workspaces[w.ID] = cp
	return nil
}

func (s *Store) SetWorkspaceGrant(_ context.Context, workspaceID int64, forge string, g store.Grant) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	w, ok := s.workspaces[workspaceID]
	// Mirror postgres: only Bitbucket and GitLab have grant columns, and
	// only on a workspace of that forge.
	if !ok || w.Forge != forge || (forge != "bitbucket" && forge != "gitlab") {
		return store.ErrNotFound
	}
	w.Grant = g
	return nil
}

func (s *Store) SetGitHubAppBroken(_ context.Context, workspaceID, installationID int64, broken bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if w, ok := s.workspaces[workspaceID]; ok && w.Forge == "github" && installationID != 0 && w.GitHubInstallationID == installationID {
		w.GitHubAppBroken = broken
	}
	return nil
}

func (s *Store) MarkWorkspaceGrantBroken(_ context.Context, workspaceID int64, forge, account string) error {
	if forge != "bitbucket" && forge != "gitlab" {
		return store.ErrNotFound
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if w, ok := s.workspaces[workspaceID]; ok && w.Forge == forge && account != "" &&
		w.Grant.Account == account && w.Grant.RefreshToken != "" {
		w.Grant.Broken = true
	}
	return nil
}

func (s *Store) DeleteWorkspace(_ context.Context, id int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	ws, ok := s.workspaces[id]
	if !ok {
		return store.ErrNotFound
	}
	// Cascade repos under the prefix along with their uploads, upload
	// files and reports — mirroring the postgres ON DELETE CASCADE chain.
	for rid, r := range s.repos {
		if ws.Owns(r) {
			s.deleteRepoLocked(rid)
		}
	}
	delete(s.workspaces, id)
	for _, m := range s.members {
		delete(m, id)
	}
	return nil
}

func (s *Store) WorkspaceByPrefix(_ context.Context, forge, prefix string) (*store.Workspace, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	w := find(s.workspaces, func(w *store.Workspace) bool { return w.Forge == forge && w.Prefix == prefix })
	if w == nil {
		return nil, store.ErrNotFound
	}
	return new(*w), nil
}

func (s *Store) WorkspaceByToken(_ context.Context, token string) (*store.Workspace, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	w := find(s.workspaces, func(w *store.Workspace) bool { return w.Token == token })
	if w == nil {
		return nil, store.ErrNotFound
	}
	return new(*w), nil
}

func (s *Store) ListWorkspaces(_ context.Context) ([]*store.Workspace, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]*store.Workspace, 0, len(s.workspaces))
	for _, w := range s.workspaces {
		out = append(out, new(*w))
	}
	slices.SortFunc(out, byForgePrefix)
	return out, nil
}

func (s *Store) SetUserMemberships(_ context.Context, userID int64, memberships []store.Membership) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(memberships) == 0 {
		delete(s.members, userID)
		return nil
	}
	set := make(map[int64]store.Role, len(memberships))
	for _, m := range memberships {
		// Mirror postgres: the membership row references the workspace.
		if _, ok := s.workspaces[m.WorkspaceID]; !ok {
			return fmt.Errorf("memory: membership in unknown workspace %d", m.WorkspaceID)
		}
		// Mirror postgres: the role column admits only the two roles.
		if m.Role != store.RoleOwner && m.Role != store.RoleMember {
			return fmt.Errorf("memory: unknown membership role %q", m.Role)
		}
		set[m.WorkspaceID] = m.Role
	}
	s.members[userID] = set
	return nil
}

func (s *Store) ListMembershipsForUser(_ context.Context, userID int64) ([]store.Membership, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]store.Membership, 0, len(s.members[userID]))
	for wsID, role := range s.members[userID] {
		if _, ok := s.workspaces[wsID]; ok {
			out = append(out, store.Membership{WorkspaceID: wsID, Role: role})
		}
	}
	slices.SortFunc(out, func(a, b store.Membership) int { return cmp.Compare(a.WorkspaceID, b.WorkspaceID) })
	return out, nil
}

func (s *Store) ListWorkspacesForUser(_ context.Context, userID int64) ([]*store.Workspace, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]*store.Workspace, 0, len(s.members[userID]))
	for wsID := range s.members[userID] {
		if w, ok := s.workspaces[wsID]; ok {
			out = append(out, new(*w))
		}
	}
	slices.SortFunc(out, byForgePrefix)
	return out, nil
}

func (s *Store) UpsertUser(_ context.Context, u *store.User) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	if existing := find(s.users, func(x *store.User) bool { return x.Forge == u.Forge && x.ForgeUUID == u.ForgeUUID }); existing != nil {
		existing.Email = u.Email
		existing.DisplayName = u.DisplayName
		existing.ForgeWorkspaces = slices.Clone(u.ForgeWorkspaces)
		existing.ForgeOwnedWorkspaces = slices.Clone(u.ForgeOwnedWorkspaces)
		existing.LastLoginAt = now
		*u = *copyUser(existing)
		return nil
	}
	s.userSeq++
	u.ID = s.userSeq
	u.CreatedAt = now
	u.LastLoginAt = now
	s.users[u.ID] = copyUser(u)
	return nil
}

// copyUser deep-copies a user so callers and the store never alias the
// forge-workspace snapshots, matching the postgres JSON round-trip.
func copyUser(u *store.User) *store.User {
	cp := new(*u)
	cp.ForgeWorkspaces = slices.Clone(u.ForgeWorkspaces)
	cp.ForgeOwnedWorkspaces = slices.Clone(u.ForgeOwnedWorkspaces)
	return cp
}

func (s *Store) UserByID(_ context.Context, id int64) (*store.User, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	u, ok := s.users[id]
	if !ok {
		return nil, store.ErrNotFound
	}
	return copyUser(u), nil
}

func (s *Store) ListUsers(_ context.Context) ([]*store.User, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]*store.User, 0, len(s.users))
	for _, u := range s.users {
		out = append(out, copyUser(u))
	}
	slices.SortFunc(out, func(a, b *store.User) int { return cmp.Compare(a.ID, b.ID) })
	return out, nil
}

func (s *Store) DeleteUser(_ context.Context, id int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.users[id]; !ok {
		return store.ErrNotFound
	}
	delete(s.users, id)
	delete(s.members, id)
	maps.DeleteFunc(s.sessions, func(_ string, sess *store.Session) bool { return sess.UserID == id })
	maps.DeleteFunc(s.oauthCodes, func(_ string, c *store.OAuthCode) bool { return c.UserID == id })
	maps.DeleteFunc(s.mcpTokens, func(_ string, t *store.MCPToken) bool { return t.UserID == id })
	return nil
}

func (s *Store) CreateSession(_ context.Context, sess *store.Session) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.users[sess.UserID]; !ok {
		return fmt.Errorf("memory: session user %d does not exist", sess.UserID)
	}
	if sess.CreatedAt.IsZero() {
		sess.CreatedAt = time.Now()
	}
	s.sessions[sess.TokenHash] = new(*sess)
	return nil
}

func (s *Store) UserBySession(_ context.Context, tokenHash string) (*store.User, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sess, ok := s.sessions[tokenHash]
	if !ok {
		return nil, store.ErrNotFound
	}
	if !sess.ExpiresAt.After(time.Now()) {
		delete(s.sessions, tokenHash) // lazy cleanup, matching postgres
		return nil, store.ErrNotFound
	}
	u, ok := s.users[sess.UserID]
	if !ok {
		return nil, store.ErrNotFound
	}
	return copyUser(u), nil
}

func (s *Store) DeleteSession(_ context.Context, tokenHash string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.sessions[tokenHash]; !ok {
		return store.ErrNotFound
	}
	delete(s.sessions, tokenHash)
	return nil
}

func (s *Store) CreateOAuthCode(_ context.Context, c *store.OAuthCode) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.users[c.UserID]; !ok {
		return fmt.Errorf("memory: code user %d does not exist", c.UserID)
	}
	s.oauthCodes[c.CodeHash] = new(*c)
	return nil
}

func (s *Store) ConsumeOAuthCode(_ context.Context, codeHash string) (*store.OAuthCode, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.oauthCodes[codeHash]
	if !ok {
		return nil, store.ErrNotFound
	}
	delete(s.oauthCodes, codeHash)
	if !c.ExpiresAt.After(time.Now()) {
		return nil, store.ErrNotFound
	}
	return new(*c), nil
}

func (s *Store) CreateMCPToken(_ context.Context, t *store.MCPToken) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.users[t.UserID]; !ok {
		return fmt.Errorf("memory: token user %d does not exist", t.UserID)
	}
	if t.CreatedAt.IsZero() {
		t.CreatedAt = time.Now()
	}
	s.mcpTokens[t.TokenHash] = new(*t)
	return nil
}

func (s *Store) UserByMCPToken(_ context.Context, tokenHash string) (*store.User, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.mcpTokens[tokenHash]
	if !ok {
		return nil, store.ErrNotFound
	}
	if !t.ExpiresAt.After(time.Now()) {
		delete(s.mcpTokens, tokenHash) // lazy cleanup, matching postgres
		return nil, store.ErrNotFound
	}
	u, ok := s.users[t.UserID]
	if !ok {
		return nil, store.ErrNotFound
	}
	return copyUser(u), nil
}

func (s *Store) CreateUpload(_ context.Context, u *store.Upload, files []*store.UploadFile) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.upSeq++
	u.ID = s.upSeq
	if u.CreatedAt.IsZero() {
		u.CreatedAt = time.Now()
	}
	s.uploads[u.ID] = copyUpload(u)
	fs := make([]*store.UploadFile, 0, len(files))
	for _, f := range files {
		fcp := new(*f)
		fcp.UploadID = u.ID
		fs = append(fs, fcp)
	}
	slices.SortFunc(fs, func(a, b *store.UploadFile) int { return cmp.Compare(a.Path, b.Path) })
	s.files[u.ID] = fs
	return nil
}

func (s *Store) Upload(_ context.Context, id int64) (*store.Upload, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	u, ok := s.uploads[id]
	if !ok {
		return nil, store.ErrNotFound
	}
	return copyUpload(u), nil
}

// copyUpload deep-copies an upload so callers and the store never alias the
// same DiffCoverage, matching the postgres JSON round-trip semantics.
func copyUpload(u *store.Upload) *store.Upload {
	cp := new(*u)
	cp.DiffCoverage = u.DiffCoverage.Clone()
	if u.GateBasePct != nil {
		cp.GateBasePct = new(*u.GateBasePct)
	}
	cp.Gate = copyGate(u.Gate)
	return cp
}

func (s *Store) ListUploads(_ context.Context, repoID int64, offset, limit int) ([]*store.Upload, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.newestUploads(offset, limit, func(u *store.Upload) bool { return u.RepoID == repoID }), nil
}

func (s *Store) ListBranchUploads(_ context.Context, repoID int64, branch string, offset, limit int) ([]*store.Upload, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.newestUploads(offset, limit, func(u *store.Upload) bool { return u.RepoID == repoID && u.Branch == branch }), nil
}

func (s *Store) RecentBranches(_ context.Context, repoID int64, scan int) ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	seen := map[string]bool{}
	for _, u := range s.newestUploads(0, scan, func(u *store.Upload) bool { return u.RepoID == repoID }) {
		seen[u.Branch] = true
	}
	return slices.Sorted(maps.Keys(seen)), nil
}

func (s *Store) LatestPassedUpload(_ context.Context, repoID int64, branch string, beforeID int64, excludeCommit string) (*store.Upload, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	passed := s.newestUploads(0, 1, func(u *store.Upload) bool {
		return u.RepoID == repoID && u.Branch == branch && u.PRID == "" && !u.GateFailed &&
			(beforeID == 0 || u.ID < beforeID) && u.CommitSHA != excludeCommit
	})
	if len(passed) == 0 {
		return nil, store.ErrNotFound
	}
	return passed[0], nil
}

// newestUploads returns copies of the uploads keep admits, newest first,
// past the newest offset and capped at limit — the shape of every upload
// listing, since Postgres pages them by descending ID. Callers hold s.mu.
func (s *Store) newestUploads(offset, limit int, keep func(*store.Upload) bool) []*store.Upload {
	var out []*store.Upload
	for _, u := range s.uploads {
		if keep(u) {
			out = append(out, copyUpload(u))
		}
	}
	slices.SortFunc(out, func(a, b *store.Upload) int { return cmp.Compare(b.ID, a.ID) })
	return atMost(out[min(offset, len(out)):], limit)
}

func (s *Store) UploadFiles(_ context.Context, uploadID int64) ([]*store.UploadFile, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	// Mirror postgres: an upload without files — or no such upload —
	// reads as an empty list, ordered by path like every file listing.
	out := make([]*store.UploadFile, 0, len(s.files[uploadID]))
	for _, f := range s.files[uploadID] {
		out = append(out, new(*f))
	}
	slices.SortFunc(out, func(a, b *store.UploadFile) int { return cmp.Compare(a.Path, b.Path) })
	return out, nil
}

func (s *Store) UploadFile(_ context.Context, uploadID int64, path string) (*store.UploadFile, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, f := range s.files[uploadID] {
		if f.Path == path {
			return new(*f), nil
		}
	}
	return nil, store.ErrNotFound
}

// PartFiles reads every given upload's files at once, for the recompute
// (CommitTx) and the repo page alike.
// Uploads without files contribute nothing.
func (s *Store) PartFiles(_ context.Context, uploadIDs []int64) ([]*store.UploadFile, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []*store.UploadFile
	for _, id := range uploadIDs {
		for _, f := range s.files[id] {
			out = append(out, new(*f))
		}
	}
	return out, nil
}

func (s *Store) LatestUploadsPerPart(_ context.Context, repoID int64, commitSHA string) ([]*store.Upload, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.latestUploadsPerPartLocked(repoID, commitSHA), nil
}

// ReportUploads mirrors postgres: the commit's own latest upload of each
// part, then the carried ones whose part it has not uploaded itself.
func (s *Store) ReportUploads(_ context.Context, repoID int64, commitSHA string) ([]*store.Upload, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	own := s.latestUploadsPerPartLocked(repoID, commitSHA)
	out := slices.Concat(own, s.carriedLocked(repoID, commitSHA, own))
	slices.SortFunc(out, func(a, b *store.Upload) int { return cmp.Compare(a.ID, b.ID) })
	return out, nil
}

// carriedLocked is the uploads commitSHA's report carries forward whose
// part is not among own, its own latest uploads. Callers hold s.mu.
func (s *Store) carriedLocked(repoID int64, commitSHA string, own []*store.Upload) []*store.Upload {
	cr := s.commitReportLocked(repoID, commitSHA)
	if cr == nil {
		return nil
	}
	var out []*store.Upload
	for _, id := range cr.CarriedUploadIDs {
		if u, ok := s.uploads[id]; ok && u.RepoID == repoID && !slices.ContainsFunc(own, func(o *store.Upload) bool { return o.Part == u.Part }) {
			out = append(out, copyUpload(u))
		}
	}
	return out
}

// isDefaultBranchLocked reports whether branch is the repo's default one,
// whose history — mirroring postgres — has no PR builds. Callers hold s.mu.
func (s *Store) isDefaultBranchLocked(repoID int64, branch string) bool {
	repo, ok := s.repos[repoID]
	return ok && branch == repo.DefaultBranch
}

// CarrySources mirrors postgres: the newest depth reports on branch first
// seen before commitSHA's, and per part the first that has it, its own
// latest upload before a carried one.
func (s *Store) CarrySources(_ context.Context, repoID int64, branch, commitSHA string, parts []string, depth int) ([]*store.Upload, error) {
	if depth <= 0 {
		return nil, nil // as postgres's LIMIT 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var beforeID int64
	if cr := s.commitReportLocked(repoID, commitSHA); cr != nil {
		beforeID = cr.ID
	}
	defaultBranch := s.isDefaultBranchLocked(repoID, branch)
	var recent []*store.CommitReport
	for _, cr := range s.reports {
		if cr.RepoID == repoID && cr.Branch == branch && cr.CommitSHA != commitSHA &&
			(beforeID == 0 || cr.ID < beforeID) && !(defaultBranch && cr.PRID != "") {
			recent = append(recent, cr)
		}
	}
	slices.SortFunc(recent, func(a, b *store.CommitReport) int { return cmp.Compare(b.ID, a.ID) })

	missing := slices.Clone(parts)
	var out []*store.Upload
	for _, cr := range atMost(recent, depth) {
		own := s.latestUploadsPerPartLocked(repoID, cr.CommitSHA)
		candidates := slices.Concat(own, s.carriedLocked(repoID, cr.CommitSHA, own))
		missing = slices.DeleteFunc(missing, func(name string) bool {
			i := slices.IndexFunc(candidates, func(u *store.Upload) bool { return u.Part == name })
			if i >= 0 {
				out = append(out, candidates[i])
			}
			return i >= 0
		})
	}
	return out, nil
}

// latestUploadsPerPartLocked is LatestUploadsPerPart for callers holding
// s.mu.
func (s *Store) latestUploadsPerPartLocked(repoID int64, commitSHA string) []*store.Upload {
	latest := map[string]*store.Upload{}
	for _, u := range s.uploads {
		if u.RepoID != repoID || u.CommitSHA != commitSHA {
			continue
		}
		if cur, ok := latest[u.Part]; !ok || u.ID > cur.ID {
			latest[u.Part] = u
		}
	}
	out := make([]*store.Upload, 0, len(latest))
	for _, u := range latest {
		out = append(out, copyUpload(u))
	}
	slices.SortFunc(out, func(a, b *store.Upload) int { return cmp.Compare(a.ID, b.ID) })
	return out
}

func (s *Store) WithCommitReportTx(ctx context.Context, repoID int64, commitSHA string, fn func(context.Context, store.CommitTx) error) error {
	m := s.mutexFor(s.crLocks, commitKey(repoID, commitSHA))
	m.Lock()
	defer m.Unlock()
	// The store's own methods satisfy store.CommitTx; the per-commit mutex
	// gives the same serialization the Postgres advisory lock does.
	return fn(ctx, s)
}

// WithGrantLock serializes fn per workspace with a mutex — within one
// process that is exactly the guarantee the Postgres advisory lock gives
// across many. The store's own methods satisfy store.GrantTx.
func (s *Store) WithGrantLock(ctx context.Context, workspaceID int64, fn func(context.Context, store.GrantTx) error) error {
	m := s.mutexFor(s.grantLocks, workspaceID)
	m.Lock()
	defer m.Unlock()
	return fn(ctx, s)
}

func (s *Store) BranchBuild(_ context.Context, repoID int64, commitSHA, branch string) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var id int64
	for _, u := range s.uploads {
		if u.RepoID == repoID && u.CommitSHA == commitSHA && u.Branch == branch && u.PRID == "" {
			id = max(id, u.ID)
		}
	}
	return id, nil
}

func (s *Store) UpsertCommitReport(_ context.Context, cr *store.CommitReport) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	if existing := s.commitReportLocked(cr.RepoID, cr.CommitSHA); existing != nil {
		// Preserve id and first-seen created_at across recomputes.
		cr.ID = existing.ID
		cr.CreatedAt = existing.CreatedAt
		cr.UpdatedAt = now
		s.reports[cr.ID] = copyCommitReport(cr)
		return nil
	}
	s.crSeq++
	cr.ID = s.crSeq
	if cr.CreatedAt.IsZero() {
		cr.CreatedAt = now
	}
	if cr.UpdatedAt.IsZero() {
		cr.UpdatedAt = cr.CreatedAt
	}
	s.reports[cr.ID] = copyCommitReport(cr)
	return nil
}

func (s *Store) CommitReport(_ context.Context, repoID int64, commitSHA string) (*store.CommitReport, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cr := s.commitReportLocked(repoID, commitSHA)
	if cr == nil {
		return nil, store.ErrNotFound
	}
	return copyCommitReport(cr), nil
}

// commitReportLocked returns the stored report for a commit, or nil; there
// is at most one, as (repo_id, commit_sha) is unique. Callers hold s.mu.
func (s *Store) commitReportLocked(repoID int64, commitSHA string) *store.CommitReport {
	return find(s.reports, func(cr *store.CommitReport) bool { return cr.RepoID == repoID && cr.CommitSHA == commitSHA })
}

func (s *Store) LatestPassedCommitReport(_ context.Context, repoID int64, branch string, beforeID int64, excludeCommit string) (*store.CommitReport, error) {
	return s.latestCommitReport(repoID, branch, beforeID, excludeCommit, true, true)
}

func (s *Store) latestCommitReport(repoID int64, branch string, beforeID int64, excludeCommit string, passedOnly, nonPROnly bool) (*store.CommitReport, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var latest *store.CommitReport
	for _, cr := range s.reports {
		if cr.RepoID != repoID || cr.Branch != branch {
			continue
		}
		if passedOnly && cr.GateFailed {
			continue
		}
		if nonPROnly && cr.PRID != "" {
			continue
		}
		if excludeCommit != "" && cr.CommitSHA == excludeCommit {
			continue
		}
		if beforeID > 0 && cr.ID >= beforeID {
			continue
		}
		if latest == nil || cr.ID > latest.ID {
			latest = cr
		}
	}
	if latest == nil {
		return nil, store.ErrNotFound
	}
	return copyCommitReport(latest), nil
}

func (s *Store) ClaimPush(_ context.Context, repoID int64, commitSHA string, version int64, lease time.Duration) (store.PushClaim, time.Time, error) {
	key := commitKey(repoID, commitSHA)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.commitReportLocked(repoID, commitSHA) == nil || version < s.crStatus[key] {
		return store.PushSuperseded, time.Time{}, nil
	}
	now := time.Now()
	if s.crLease[key].After(now) {
		return store.PushQueued, time.Time{}, nil
	}
	s.crLease[key] = now.Add(lease)
	return store.PushClaimed, s.crLease[key], nil
}

func (s *Store) FinishPush(_ context.Context, repoID int64, commitSHA string, version int64, lease time.Time, pushed bool) (bool, error) {
	key := commitKey(repoID, commitSHA)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.commitReportLocked(repoID, commitSHA) == nil {
		return false, nil
	}
	if pushed && version > s.crStatus[key] {
		s.crStatus[key] = version
	}
	if !s.crLease[key].Equal(lease) {
		return false, nil // lapsed and taken by another push
	}
	delete(s.crLease, key)
	for _, u := range s.uploads {
		if u.RepoID == repoID && u.CommitSHA == commitSHA && u.ID > version {
			return true, nil
		}
	}
	return false, nil
}

func (s *Store) CommitParts(_ context.Context, repoID int64, commitSHA string) ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	seen := map[string]bool{}
	var out []string
	for _, u := range s.uploads {
		if u.RepoID == repoID && u.CommitSHA == commitSHA && !seen[u.Part] {
			seen[u.Part] = true
			out = append(out, u.Part)
		}
	}
	return out, nil
}

func (s *Store) ListBranchCommitReports(_ context.Context, repoID int64, branch string, limit int) ([]*store.CommitReport, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	defaultBranch := s.isDefaultBranchLocked(repoID, branch)
	var out []*store.CommitReport
	for _, cr := range s.reports {
		if cr.RepoID == repoID && cr.Branch == branch && !(defaultBranch && cr.PRID != "") {
			out = append(out, copyCommitReport(cr))
		}
	}
	slices.SortFunc(out, func(a, b *store.CommitReport) int { return cmp.Compare(b.ID, a.ID) })
	return atMost(out, limit), nil
}

func (s *Store) DefaultBranchReports(ctx context.Context, repoIDs []int64, limit int) (map[int64][]*store.CommitReport, error) {
	out := map[int64][]*store.CommitReport{}
	for _, id := range repoIDs {
		s.mu.Lock()
		repo, ok := s.repos[id]
		s.mu.Unlock()
		if !ok {
			continue
		}
		reports, err := s.ListBranchCommitReports(ctx, id, repo.DefaultBranch, limit)
		if err != nil {
			return nil, err
		}
		if len(reports) == 0 {
			continue
		}
		for _, cr := range reports {
			cr.DiffCoverage = nil // mirror postgres: not loaded
		}
		out[id] = reports
	}
	return out, nil
}

func (s *Store) DefaultBranchStandings(ctx context.Context, repoIDs []int64, at []time.Time) (map[int64][]*store.CommitReport, error) {
	out := map[int64][]*store.CommitReport{}
	if len(at) == 0 {
		return out, nil
	}
	history, err := s.DefaultBranchReports(ctx, repoIDs, 0)
	if err != nil {
		return nil, err
	}
	for id, reports := range history {
		standings := make([]*store.CommitReport, len(at))
		for i, moment := range at {
			// Newest first, as postgres walks them: the first one seen by
			// the moment is the standing at it.
			if j := slices.IndexFunc(reports, func(cr *store.CommitReport) bool { return !cr.CreatedAt.After(moment) }); j >= 0 {
				standings[i] = reports[j]
			}
		}
		if standings[len(at)-1] != nil {
			out[id] = standings
		}
	}
	return out, nil
}

func (s *Store) ClaimTokenlessUpload(_ context.Context, repoID int64, kind store.ClaimKind, runID, runAttempt int64, part string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	key := tokenlessKey(repoID, kind, runID, runAttempt, part)
	if s.tokenless[key] {
		return false, nil
	}
	s.tokenless[key] = true
	return true, nil
}

func (s *Store) ReleaseTokenlessUpload(_ context.Context, repoID int64, kind store.ClaimKind, runID, runAttempt int64, part string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.tokenless, tokenlessKey(repoID, kind, runID, runAttempt, part))
	return nil
}

func (s *Store) ReplaceTestRun(_ context.Context, run *store.TestRun, cases []store.TestCase) error {
	run.Count(cases)
	stored := *run
	// Postgres keeps durations in whole microseconds.
	kept := slices.Clone(cases)
	for i := range kept {
		kept[i].Duration = kept[i].Duration.Truncate(time.Microsecond)
	}
	now := time.Now()

	s.mu.Lock()
	defer s.mu.Unlock()
	prev := find(s.testRuns, func(r *store.TestRun) bool {
		return r.RepoID == run.RepoID && r.CommitSHA == run.CommitSHA && r.Part == run.Part
	})
	if prev == nil {
		s.testSeq++
		stored.ID = s.testSeq
	} else {
		stored.ID = prev.ID
		if prev.PRID == "" && s.isDefaultBranchLocked(run.RepoID, prev.Branch) {
			stored.Branch, stored.PRID = prev.Branch, prev.PRID
		}
	}
	stored.UpdatedAt = now
	s.testRuns[stored.ID] = &stored
	s.testCases[stored.ID] = kept
	*run = stored
	return nil
}

func (s *Store) CommitTestParts(_ context.Context, repoID int64, commitSHA string) ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []string
	for _, r := range s.testRuns {
		if r.RepoID == repoID && r.CommitSHA == commitSHA {
			out = append(out, r.Part)
		}
	}
	return out, nil
}

func (s *Store) SlowestTests(_ context.Context, repoID int64, branch string, limit int) (*store.TestSnapshot, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	isDefault := s.isDefaultBranchLocked(repoID, branch)
	var latest *store.TestRun
	for _, r := range s.testRuns {
		if r.RepoID == repoID && r.Branch == branch && (r.PRID == "" || !isDefault) &&
			(latest == nil || r.ID > latest.ID) {
			latest = r
		}
	}
	if latest == nil {
		return nil, store.ErrNotFound
	}
	snap := &store.TestSnapshot{CommitSHA: latest.CommitSHA}
	var cases []store.TestCase
	for _, r := range s.testRuns {
		if r.RepoID != repoID || r.CommitSHA != latest.CommitSHA {
			continue
		}
		snap.Add(r)
		cases = append(cases, s.testCases[r.ID]...)
	}
	slices.SortFunc(cases, func(a, b store.TestCase) int {
		return cmp.Or(cmp.Compare(b.Duration, a.Duration), cmp.Compare(a.Suite, b.Suite), cmp.Compare(a.Name, b.Name))
	})
	snap.Slowest = atMost(cases, limit)
	return snap, nil
}

// commitKey keys the per-commit maps (recompute locks, push leases, pushed
// versions) the same way.
func commitKey(repoID int64, commitSHA string) string {
	return fmt.Sprintf("%d:%s", repoID, commitSHA)
}

func tokenlessKey(repoID int64, kind store.ClaimKind, runID, runAttempt int64, part string) string {
	return fmt.Sprintf("%d:%s:%d:%d:%s", repoID, kind, runID, runAttempt, part)
}

// copyCommitReport deep-copies a report so callers never alias the stored
// DiffCoverage, matching the Postgres JSON round-trip.
func copyCommitReport(cr *store.CommitReport) *store.CommitReport {
	cp := new(*cr)
	cp.DiffCoverage = cr.DiffCoverage.Clone()
	if cr.GateBasePct != nil {
		cp.GateBasePct = new(*cr.GateBasePct)
	}
	cp.Gate = copyGate(cr.Gate)
	cp.CarriedUploadIDs = nil // an empty list reads back as the zero value, as on postgres
	if len(cr.CarriedUploadIDs) > 0 {
		cp.CarriedUploadIDs = slices.Clone(cr.CarriedUploadIDs)
	}
	return cp
}

// copyGate deep-copies a judged gate, so a stored row never shares its
// thresholds with the caller's.
func copyGate(g *store.Gate) *store.Gate {
	if g == nil {
		return nil
	}
	cp := store.Gate{}
	for _, f := range []struct {
		dst **float64
		src *float64
	}{
		{&cp.MinCoverage, g.MinCoverage}, {&cp.MinDiffCoverage, g.MinDiffCoverage}, {&cp.MaxCoverageDrop, g.MaxCoverageDrop},
	} {
		if f.src != nil {
			*f.dst = new(*f.src)
		}
	}
	return &cp
}
