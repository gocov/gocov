package postgres

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/gocov/gocov/internal/store"
)

// keptOnDefault is true, in an upsert of test_runs, when the stored run is
// its repo's default-branch build — which a later upload of the same
// commit's part from another branch or a PR must not move.
const keptOnDefault = `(test_runs.pr_id = '' AND test_runs.branch = (SELECT default_branch FROM repos WHERE id = test_runs.repo_id))`

func (s *Store) ReplaceTestRun(ctx context.Context, run *store.TestRun, cases []store.TestCase) error {
	run.Count(cases)
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx) //nolint:errcheck // no-op after commit

	// The upsert locks an existing run's row, so concurrent uploads of one
	// part replace its cases one after the other: the last to commit wins
	// whole, never a mix.
	err = tx.QueryRow(ctx, `
		INSERT INTO test_runs (repo_id, commit_sha, branch, pr_id, part, cases, failed, skipped)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
		ON CONFLICT (repo_id, commit_sha, part) DO UPDATE SET
			branch = CASE WHEN `+keptOnDefault+` THEN test_runs.branch ELSE EXCLUDED.branch END,
			pr_id = CASE WHEN `+keptOnDefault+` THEN test_runs.pr_id ELSE EXCLUDED.pr_id END,
			cases = EXCLUDED.cases, failed = EXCLUDED.failed, skipped = EXCLUDED.skipped,
			updated_at = now()
		RETURNING id, branch, pr_id, updated_at`,
		run.RepoID, run.CommitSHA, run.Branch, run.PRID, run.Part, run.Cases, run.Failed, run.Skipped,
	).Scan(&run.ID, &run.Branch, &run.PRID, &run.UpdatedAt)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM test_cases WHERE run_id = $1`, run.ID); err != nil {
		return err
	}
	// Rows are encoded as the COPY goes, not built up front: an upload may
	// carry a hundred thousand cases.
	if _, err := tx.CopyFrom(ctx, pgx.Identifier{"test_cases"},
		[]string{"run_id", "suite", "name", "duration_us", "outcome", "message"},
		pgx.CopyFromSlice(len(cases), func(i int) ([]any, error) {
			c := cases[i]
			return []any{run.ID, c.Suite, c.Name, c.Duration.Microseconds(), string(c.Outcome), c.Message}, nil
		})); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (s *Store) CommitTestParts(ctx context.Context, repoID int64, commitSHA string) ([]string, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT part FROM test_runs WHERE repo_id = $1 AND commit_sha = $2`,
		repoID, commitSHA)
	if err != nil {
		return nil, err
	}
	return pgx.AppendRows([]string(nil), rows, pgx.RowTo[string])
}

func (s *Store) SlowestTests(ctx context.Context, repoID int64, branch string, limit int) (*store.TestSnapshot, error) {
	// The latest tested commit is the one of the branch's newest run, with
	// ListBranchCommitReports' rule for PR builds; every part of it counts.
	rows, err := s.pool.Query(ctx, `
		SELECT id, commit_sha, cases, failed, skipped, updated_at FROM test_runs
		WHERE repo_id = $1 AND commit_sha = (
			SELECT commit_sha FROM test_runs
			WHERE repo_id = $1 AND branch = $2
			  AND (pr_id = '' OR $2 <> (SELECT default_branch FROM repos WHERE id = $1))
			ORDER BY id DESC LIMIT 1)`,
		repoID, branch)
	if err != nil {
		return nil, err
	}
	snap := &store.TestSnapshot{}
	var (
		runIDs []int64
		run    store.TestRun
	)
	_, err = pgx.ForEachRow(rows, []any{&run.ID, &snap.CommitSHA, &run.Cases, &run.Failed, &run.Skipped, &run.UpdatedAt}, func() error {
		runIDs = append(runIDs, run.ID)
		snap.Add(&run)
		return nil
	})
	if err != nil {
		return nil, err
	}
	if len(runIDs) == 0 {
		return nil, store.ErrNotFound
	}
	// Each part's slowest come from its own index range, (run_id,
	// duration_us DESC), and only those are merged: ordering all of a
	// commit's cases by duration would read every one of them, up to a
	// hundred thousand a part, on every view of the page. COLLATE "C"
	// breaks duration ties in byte order, whatever the database's
	// collation, as the in-memory store does.
	rows, err = s.pool.Query(ctx, `
		SELECT c.suite, c.name, c.duration_us, c.outcome, c.message
		FROM unnest($1::bigint[]) AS r(id)
		CROSS JOIN LATERAL (
			SELECT suite, name, duration_us, outcome, message FROM test_cases
			WHERE run_id = r.id
			ORDER BY duration_us DESC, suite COLLATE "C", name COLLATE "C"
			LIMIT $2
		) c
		ORDER BY c.duration_us DESC, c.suite COLLATE "C", c.name COLLATE "C"
		LIMIT $2`,
		runIDs, limitArg(limit))
	if err != nil {
		return nil, err
	}
	snap.Slowest, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (store.TestCase, error) {
		var c store.TestCase
		var us int64
		err := row.Scan(&c.Suite, &c.Name, &us, &c.Outcome, &c.Message)
		c.Duration = time.Duration(us) * time.Microsecond
		return c, err
	})
	if err != nil {
		return nil, err
	}
	return snap, nil
}
