package memory

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/gocov/gocov/internal/forge"
	"github.com/gocov/gocov/internal/store"
)

func (s *Store) CreateWorkspace(_ context.Context, w *store.Workspace) error {
	if err := refuse(w); err != nil {
		return err
	}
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
	if err := refuse(w); err != nil {
		return err
	}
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
	if err := refuse(w); err != nil {
		return err
	}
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

func (s *Store) SetWorkspaceGrant(_ context.Context, workspaceID int64, forgeName string, g store.Grant) error {
	if err := refuse(g); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	w, ok := s.workspaces[workspaceID]
	// Mirror postgres: only Bitbucket and GitLab have grant columns, and
	// only on a workspace of that forge.
	if !ok || w.Forge != forgeName || (forgeName != forge.Bitbucket && forgeName != forge.GitLab) {
		return store.ErrNotFound
	}
	w.Grant = g
	return nil
}

func (s *Store) SetGitHubAppBroken(_ context.Context, workspaceID, installationID int64, broken bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if w, ok := s.workspaces[workspaceID]; ok && w.Forge == forge.GitHub && installationID != 0 && w.GitHubInstallationID == installationID {
		w.GitHubAppBroken = broken
	}
	return nil
}

func (s *Store) MarkWorkspaceGrantBroken(_ context.Context, workspaceID int64, forgeName, account string) error {
	if forgeName != forge.Bitbucket && forgeName != forge.GitLab {
		return store.ErrNotFound
	}
	if err := refuse(account); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if w, ok := s.workspaces[workspaceID]; ok && w.Forge == forgeName && account != "" &&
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

func (s *Store) WorkspaceByPrefix(_ context.Context, forgeName, prefix string) (*store.Workspace, error) {
	if err := refuse(forgeName, prefix); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	w := find(s.workspaces, func(w *store.Workspace) bool { return w.Forge == forgeName && w.Prefix == prefix })
	if w == nil {
		return nil, store.ErrNotFound
	}
	return new(*w), nil
}

func (s *Store) WorkspaceByToken(_ context.Context, token string) (*store.Workspace, error) {
	if err := refuse(token); err != nil {
		return nil, err
	}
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

// WithGrantLock serializes fn per workspace with a mutex — within one
// process that is exactly the guarantee the Postgres advisory lock gives
// across many. The store's own methods satisfy store.GrantTx.
func (s *Store) WithGrantLock(ctx context.Context, workspaceID int64, fn func(context.Context, store.GrantTx) error) error {
	m := s.mutexFor(s.grantLocks, workspaceID)
	m.Lock()
	defer m.Unlock()
	return fn(ctx, s)
}
