package memory

import (
	"cmp"
	"context"
	"slices"
	"time"

	"github.com/gocov/gocov/internal/store"
)

func (s *Store) ReplaceTestRun(_ context.Context, run *store.TestRun, cases []store.TestCase) error {
	if err := refuse(run, cases); err != nil {
		return err
	}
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
	if err := refuse(commitSHA); err != nil {
		return nil, err
	}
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
	if err := refuse(branch); err != nil {
		return nil, err
	}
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
