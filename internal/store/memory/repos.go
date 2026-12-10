package memory

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/gocov/gocov/internal/store"
)

func (s *Store) CreateRepo(_ context.Context, r *store.Repo) error {
	if err := refuse(r); err != nil {
		return err
	}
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
	if err := refuse(r); err != nil {
		return err
	}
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
	if err := refuse(visibility); err != nil {
		return err
	}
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
	if err := refuse(forge, slug); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	r := find(s.repos, func(r *store.Repo) bool { return r.Forge == forge && r.Slug == slug })
	if r == nil {
		return nil, store.ErrNotFound
	}
	return copyRepo(r), nil
}

func (s *Store) RepoByToken(_ context.Context, token string) (*store.Repo, error) {
	if err := refuse(token); err != nil {
		return nil, err
	}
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
	if err := refuse(forge, prefix); err != nil {
		return nil, err
	}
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
