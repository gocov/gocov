package memory

import (
	"cmp"
	"context"
	"slices"
	"time"

	"github.com/gocov/gocov/internal/store"
)

// ReportUploads mirrors postgres: the commit's own latest upload of each
// part, then the carried ones whose part it has not uploaded itself.
func (s *Store) ReportUploads(_ context.Context, repoID int64, commitSHA string) ([]*store.Upload, error) {
	if err := refuse(commitSHA); err != nil {
		return nil, err
	}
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
	if err := refuse(branch, commitSHA, parts); err != nil {
		return nil, err
	}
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

func (s *Store) WithCommitReportTx(ctx context.Context, repoID int64, commitSHA string, fn func(context.Context, store.CommitTx) error) error {
	m := s.mutexFor(s.crLocks, commitKey(repoID, commitSHA))
	m.Lock()
	defer m.Unlock()
	// The store's own methods satisfy store.CommitTx; the per-commit mutex
	// gives the same serialization the Postgres advisory lock does.
	return fn(ctx, s)
}

func (s *Store) BranchBuild(_ context.Context, repoID int64, commitSHA, branch string) (int64, error) {
	if err := refuse(commitSHA, branch); err != nil {
		return 0, err
	}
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
	if err := refuse(cr); err != nil {
		return err
	}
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
	if err := refuse(commitSHA); err != nil {
		return nil, err
	}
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
	if err := refuse(branch, excludeCommit); err != nil {
		return nil, err
	}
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
	if err := refuse(commitSHA); err != nil {
		return store.PushSuperseded, time.Time{}, err
	}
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
	if err := refuse(commitSHA); err != nil {
		return false, err
	}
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

func (s *Store) ListBranchCommitReports(_ context.Context, repoID int64, branch string, limit int) ([]*store.CommitReport, error) {
	if err := refuse(branch); err != nil {
		return nil, err
	}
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
