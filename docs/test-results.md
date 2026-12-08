# Slowest tests

gocov keeps the JUnit XML test reports your CI writes and lists the slowest tests of each branch on its repo page,
so the tests that make a build slow are one look away instead of buried in a CI log.

## Upload the test report

Run `gocov upload-tests` with the report after the test step, next to the coverage upload:

```sh
gocov upload coverage.out
gocov upload-tests junit.xml
```

It authenticates and detects the repo, commit, branch and pull request exactly as [`gocov upload`](cli.md) does, with
a token, an OIDC identity token, or as a [fork PR without a token](pull-requests.md#fork-prs-without-a-token).
Without a token, a report the server refuses prints its reason and leaves the build green, as a refused coverage
upload does.

With a CI wrapper, name the report in its input instead, and it goes up after the coverage in the same step, under
the same part: `test-results` for the [GitHub Action](github-actions.md#options) and the
[GitLab component](gitlab-ci.md#options), `TEST_RESULTS` for the [Bitbucket pipe](bitbucket-pipelines.md#options),
`test_results` for the [CircleCI orb](circleci.md#options). A failed test-results upload there only warns; it never
fails the job.

```yaml
- uses: gocov/gocov-action@v1
  with:
    files: coverage.out
    test-results: junit.xml
```

Test results stand apart from coverage: they never touch the [coverage gate](coverage-gate.md), the build status or
the pull request comment, and a broken report cannot fail or hold up the coverage upload. Either can be uploaded
without the other.

## Write JUnit XML

Most test runners write JUnit XML directly or through a reporter:

| runner        | how                                                                                                         |
|---------------|-------------------------------------------------------------------------------------------------------------|
| Go            | `gotestsum --junitfile junit.xml -- -coverprofile=coverage.out ./...`, or pipe `go test -v` through `go-junit-report` |
| Jest          | `jest --ci --reporters=default --reporters=jest-junit` (the `jest-junit` package) writes `junit.xml`        |
| Vitest        | `vitest run --reporter=default --reporter=junit --outputFile.junit=junit.xml` (keep `default`, or the CI log loses the test output) |
| pytest        | `pytest --junitxml=junit.xml`                                                                                |
| Maven         | Surefire writes one file per test class: `gocov upload-tests target/surefire-reports/TEST-*.xml`            |
| Gradle        | `gocov upload-tests build/test-results/test/*.xml`                                                           |
| PHPUnit       | `phpunit --log-junit junit.xml`                                                                              |
| RSpec         | `rspec --format RspecJunitFormatter --out junit.xml` (the `rspec_junit_formatter` gem)                       |

Several files given to one `gocov upload-tests` become one upload, as they do for coverage. One upload may carry up to
500 files and 100,000 tests, the request up to 64 MB. A test name longer than 512 bytes is cut there.

## What the repo page shows

Under the files, the repo page lists the 20 slowest tests of the selected branch's latest commit that has test results,
with how each ended — passed, failed or skipped — and how long it took. The heading names the commit and counts its
tests, failures and skips. With **All branches** selected it is the default branch's.

![The slowest tests of a commit on the repo page](assets/slowest-tests.png)

- The commit is the newest one with test results, which need not be the newest with coverage: CI may upload either
  alone, or one may land a moment before the other.
- On the default branch, pull request builds don't count — a fork's `main` is not the repo's `main` — as for the
  coverage trend. On any other branch a pull request's builds are the branch's own.
- A branch with no test results shows no section.

## Parts

When a commit's tests run in several jobs, give each upload the same `-part` as its coverage (or any name): every part
of the commit is listed together, and the heading says how many there are. Uploading a part again — a CI retry —
replaces that part's results rather than adding to them. A commit takes test results for up to 50 parts, as it does
coverage, so keep part names stable across runs: a name that changes with every job (a job id) runs out of room.
See [Parts](parts.md) for how names are normalized.

```sh
gocov upload-tests -part backend  backend-junit.xml
gocov upload-tests -part frontend frontend-junit.xml
```

On a [public repo](public-reports.md), test names show on the public page like file names do.
