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

func (s *Store) CreateUpload(_ context.Context, u *store.Upload, files []*store.UploadFile) error {
	if err := refuse(u, files); err != nil {
		return err
	}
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
	if err := refuseOffset(offset); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.newestUploads(offset, limit, func(u *store.Upload) bool { return u.RepoID == repoID }), nil
}

func (s *Store) ListBranchUploads(_ context.Context, repoID int64, branch string, offset, limit int) ([]*store.Upload, error) {
	if err := cmp.Or(refuse(branch), refuseOffset(offset)); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.newestUploads(offset, limit, func(u *store.Upload) bool { return u.RepoID == repoID && u.Branch == branch }), nil
}

// refuseOffset fails a listing asked to start before its first row, as
// Postgres fails the query (OFFSET must not be negative). An offset
// computed from a request is negative when the arithmetic wrapped, and
// without this the caller's tests would see a panic, or a page, where
// production sees an error.
func refuseOffset(offset int) error {
	if offset < 0 {
		return fmt.Errorf("memory: offset %d is negative", offset)
	}
	return nil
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
	if err := refuse(branch, excludeCommit); err != nil {
		return nil, err
	}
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
	if err := refuse(path); err != nil {
		return nil, err
	}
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
	if err := refuse(commitSHA); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.latestUploadsPerPartLocked(repoID, commitSHA), nil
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

func (s *Store) CommitParts(_ context.Context, repoID int64, commitSHA string) ([]string, error) {
	if err := refuse(commitSHA); err != nil {
		return nil, err
	}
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

func (s *Store) ClaimTokenlessUpload(_ context.Context, repoID int64, kind store.ClaimKind, runID, runAttempt int64, part string) (bool, error) {
	if err := refuse(kind, part); err != nil {
		return false, err
	}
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
	if err := refuse(kind, part); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.tokenless, tokenlessKey(repoID, kind, runID, runAttempt, part))
	return nil
}

func tokenlessKey(repoID int64, kind store.ClaimKind, runID, runAttempt int64, part string) string {
	return fmt.Sprintf("%d:%s:%d:%d:%s", repoID, kind, runID, runAttempt, part)
}
