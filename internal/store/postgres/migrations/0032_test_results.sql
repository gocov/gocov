-- Test results: CI uploads JUnit XML beside its coverage, and the repo page
-- shows the slowest tests of a branch's latest tested commit
-- (store.Store.ReplaceTestRun, SlowestTests).
--
-- A run is one part's results for one commit; uploading the part again
-- replaces its cases but keeps the row, so id and created_at stay when the
-- (commit, part) was first seen and order commits the way commit_reports
-- ids do. The counts are written with the run, so totals never scan cases.
CREATE TABLE test_runs (
    id         BIGSERIAL PRIMARY KEY,
    repo_id    BIGINT NOT NULL REFERENCES repos (id) ON DELETE CASCADE,
    commit_sha TEXT   NOT NULL,
    branch     TEXT   NOT NULL,
    pr_id      TEXT   NOT NULL DEFAULT '',
    part       TEXT   NOT NULL,
    cases      INT    NOT NULL,
    failed     INT    NOT NULL,
    skipped    INT    NOT NULL,
    meta       JSONB,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (repo_id, commit_sha, part)
);
-- A branch's runs newest first: the repo page's "latest tested commit".
CREATE INDEX test_runs_repo_branch_idx ON test_runs (repo_id, branch, id DESC);

-- Every case of a run, so later views (averages across runs, failing
-- tests) need queries, not a new schema. Durations are microseconds:
-- whole milliseconds would round fast tests to nothing when averaged.
CREATE TABLE test_cases (
    run_id      BIGINT NOT NULL REFERENCES test_runs (id) ON DELETE CASCADE,
    suite       TEXT   NOT NULL,
    name        TEXT   NOT NULL,
    duration_us BIGINT NOT NULL,
    outcome     TEXT   NOT NULL CHECK (outcome IN ('passed', 'failed', 'skipped')),
    message     TEXT   NOT NULL DEFAULT ''
);
-- A run's slowest cases first; also serves replacing a run's cases.
CREATE INDEX test_cases_run_duration_idx ON test_cases (run_id, duration_us DESC);

-- A fork PR's workflow run may now upload a part's coverage and its test
-- results, each claimed on its own (store.ClaimKind). Existing claims were
-- all coverage. The default stays: during a rolling deploy the previous
-- release still inserts claims without a kind, and they are coverage too.
ALTER TABLE tokenless_claims ADD COLUMN kind TEXT NOT NULL DEFAULT 'coverage';
ALTER TABLE tokenless_claims DROP CONSTRAINT tokenless_claims_pkey;
ALTER TABLE tokenless_claims ADD PRIMARY KEY (repo_id, kind, run_id, run_attempt, part);
