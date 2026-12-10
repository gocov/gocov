package memory

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/gocov/gocov/internal/store"
)

func (s *Store) SetUserMemberships(_ context.Context, userID int64, memberships []store.Membership) error {
	if err := refuse(memberships); err != nil {
		return err
	}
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
	if err := refuse(u); err != nil {
		return err
	}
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
	if err := refuse(sess); err != nil {
		return err
	}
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
	if err := refuse(tokenHash); err != nil {
		return nil, err
	}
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
	if err := refuse(tokenHash); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.sessions[tokenHash]; !ok {
		return store.ErrNotFound
	}
	delete(s.sessions, tokenHash)
	return nil
}

func (s *Store) CreateOAuthCode(_ context.Context, c *store.OAuthCode) error {
	if err := refuse(c); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.users[c.UserID]; !ok {
		return fmt.Errorf("memory: code user %d does not exist", c.UserID)
	}
	s.oauthCodes[c.CodeHash] = new(*c)
	return nil
}

func (s *Store) ConsumeOAuthCode(_ context.Context, codeHash string) (*store.OAuthCode, error) {
	if err := refuse(codeHash); err != nil {
		return nil, err
	}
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
	if err := refuse(t); err != nil {
		return err
	}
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
	if err := refuse(tokenHash); err != nil {
		return nil, err
	}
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
