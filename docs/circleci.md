# CircleCI

There is no orb to enable: the upload is one `run` step after your tests, which downloads the gocov CLI, checks its
sha256 and hands it the report.

1. Add `GOCOV_TOKEN` under **Project Settings → Environment Variables**, holding your workspace's
   [upload token](getting-started.md). To share it across projects, put it in a context instead and name the context
   on the job.

2. Upload from the job that runs the tests:

<!-- x-release-please-start-version -->
```yaml
version: 2.1

jobs:
  test:
    docker:
      - image: cimg/go:1.27
    steps:
      - checkout
      - run: go test ./... -covermode=atomic -coverprofile=coverage.out
      - run:
          name: Upload coverage
          command: |
            curl -fsSLO https://github.com/gocov/gocov/releases/download/v0.41.0/gocov-linux-amd64
            curl -fsSL https://github.com/gocov/gocov/releases/download/v0.41.0/checksums.txt \
              | grep ' gocov-linux-amd64$' | sha256sum -c -
            chmod +x gocov-linux-amd64
            ./gocov-linux-amd64 upload coverage.out

workflows:
  test:
    jobs:
      - test
```
<!-- x-release-please-end -->

Only the test command and the file name change for other languages — [Languages & formats](languages.md) lists what
each test tool writes. On an Arm resource class, download `gocov-linux-arm64` instead.

Commit, branch, repo and pull request number are auto-detected from CircleCI's own variables, and the upload's page
links back to the CircleCI job it came from. When self-hosting, add `GOCOV_SERVER` beside the token, holding your
instance's URL.

## Pull requests

The pull request number is what turns on diff coverage and the [comment on the pull request](pull-requests.md), so it
matters when CircleCI provides it:

- **GitHub and Bitbucket Cloud** projects get the pull request's URL in `CIRCLE_PULL_REQUEST`, filled in as the
  pipeline starts. A push made before the pull request was opened therefore uploads as a branch build, and the pull
  request gets its comment on the next push. CircleCI's
  [**Only build pull requests**](https://circleci.com/docs/guides/integration/pull-request-build-settings/) setting
  closes that gap: a branch then builds once it has a pull request, and the default branch still builds on every push.
- **The default branch** never uploads as a pull request, even when CircleCI names one for it — it does whenever the
  default branch is itself the head of a pull request, a release PR for instance. Its build keeps the branch's trend,
  badge and baseline instead, so such a pull request gets no comment from CircleCI.
- **GitLab** projects get no variable that names the merge request. Their uploads carry the commit's coverage and its
  status, without diff coverage; uploading from [GitLab CI](gitlab-ci.md) gives both. A project inside a subgroup
  also has to name itself, `upload -repo group/subgroup/project …`: CircleCI passes no path for it, and the checkout
  only tells the last two names.

## Fork pull requests

CircleCI builds pull requests from forks only when **Build forked pull requests** is on, and it keeps the project's
environment variables out of those builds. They have no upload token, so the upload stops with
`no upload credential` and fails the job. Leave **Pass secrets to builds from forked pull requests** off: it would hand
the token, and every other secret of the project, to code from any fork. To keep fork builds green, skip the upload
when the token is missing by starting the step's command with:

```sh
if [ -z "$GOCOV_TOKEN" ]; then echo "no upload token, skipping the coverage upload"; exit 0; fi
```

## Several jobs, one commit

When a commit's coverage comes from more than one job, give each upload its own [part](parts.md) and gocov merges
them instead of letting the last one win: `upload -part backend …` in one job, `upload -part frontend …` in the other.

## Blocking merges on coverage

With the workspace [connected](connecting.md), every upload sets a `gocov` status on the commit. To make the
[coverage gate](coverage-gate.md) block merges, require that status where your forge decides what may merge: branch
protection on GitHub, merge checks on Bitbucket.

The step can also fail on the gate itself, connected or not. Add `-fail-on-gate` and a commit that fails its gate
fails the job with exit status `3`, where an upload that did not land exits `1`:

```sh
./gocov-linux-amd64 upload -fail-on-gate coverage.out
```

## Coming from the Codecov orb

The `codecov/upload` step becomes the `run` step above, and the orb's line under `orbs:` goes away:

```yaml
# before
orbs:
  codecov: codecov/codecov@6.1.0
jobs:
  test:
    steps:
      - checkout
      - run: pytest --cov --cov-report=xml
      - codecov/upload:
          files: coverage.xml
          flags: unit
```

```yaml
# after
jobs:
  test:
    steps:
      - checkout
      - run: pytest --cov --cov-report=xml
      - run:
          name: Upload coverage
          command: |
            # download and verify gocov-linux-amd64 as above, then:
            ./gocov-linux-amd64 upload -part unit coverage.xml
```

| `codecov/upload` parameter | gocov | Notes |
|---|---|---|
| `token` | `GOCOV_TOKEN` | The orb takes the *name* of a variable (`CODECOV_TOKEN` by default); the gocov CLI reads `GOCOV_TOKEN` itself. |
| `files` | the file argument | One file per `upload`; several reports of one commit each get a [part](parts.md). |
| `flags` | `-part` | One part per upload. |
| `fail_on_error` (default `false`) | — | A failed gocov upload fails the step, as the orb does with `fail_on_error: true`. |
| `slug`, `sha`, `branch`, `pr` | — | Detected from CircleCI's variables. |

The rest of the move — `codecov.yml`, the required checks and the badge — is in
[Migrating from Codecov or Coveralls](migrating.md).
