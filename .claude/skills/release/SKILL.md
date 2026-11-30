---
name: release
description: Cut a gocov release end to end — Release-As PR, release-please PR, tag, wrapper bumps, deploy, verify. Run only when the maintainer asks for a release.
argument-hint: "[version, e.g. 0.15.0]"
allowed-tools: Bash, Read, Grep, Glob
disable-model-invocation: true
---

# Release gocov

Requested version: **$ARGUMENTS** (empty = propose one from the commits since the last tag and ask).

You are the guide here. You run the checks and the `gh` plumbing; the user does every
merge. Never merge a PR, never dispatch a deploy, never push a
tag by hand unless the user explicitly says so in this session.

Background: `docs/development.md` § Releasing is the written source; this command is the
operational version of it. Read it if anything below disagrees with the repo.

## The shape of a release

One release lands in five repositories and is, in the end, **one PR merge**: the production
deploy follows by itself, and the four wrapper PRs merge themselves once their checks pass:

1. `gocov` — a `Release-As:` PR states the version; release-please opens the real release
   PR; merging it tags `vX.Y.Z` and the tag build publishes binaries and the GHCR image,
   deploys app.gocov.dev, and once the deploy is green opens the four wrapper bump PRs.
2. `gocov-action` — its bump PR auto-merges; that *is* its release (tags next minor, moves
   `v1`).
3. `upload-pipe` — its bump PR auto-merges; that *is* its release (Docker Hub multi-arch +
   the Bitbucket mirror push).
4. `gitlab-component` — its bump PR auto-merges; that *is* its release (tags next minor,
   GitHub release, mirror push to gitlab.com whose pipeline publishes the CI/CD Catalog
   release).
5. `circleci-orb` — its bump PR auto-merges; that *is* its release (tags next minor, GitHub
   release, and CircleCI's pipeline on the tag publishes the version to the orb registry).

Commit subjects on main are conventional (`feat:`, `fix:`, `perf:`, …; the `pr-title`
check enforces it on every PR title), so release-please infers the version and writes the
CHANGELOG. A `Release-As:` commit is only for overriding the version it inferred.

## Step 0 — Preflight

Run and report, stop on anything red:

```sh
git -C . status --short          # must be clean; uncommitted work is a decision, not a detail
git fetch origin && git log --oneline origin/main..main && git log --oneline main..origin/main
git log --oneline "$(git describe --tags --abbrev=0)"..origin/main   # what is shipping
go build ./... && go vet ./... && go test ./...
scripts/check-pins.sh
gh run list --branch main --limit 3                                  # main's CI is green
```

If the working tree is dirty: ask whether that work lands in this release (then it needs
its own PR merged to main first) or waits for the next one (stash/branch it). Do not
release around a dirty tree silently. Landing it is cheap and usually the right answer —
branch from main, commit it with a real subject, open the PR, wait for its checks, merge,
and only then cut the `Release-As:` PR. Do that *before* step 1 so the release PR does not
have to be reopened.

Then agree on the version with the user. Rule of thumb while pre-1.0: user-visible
features → minor (`0.14.0` → `0.15.0`); fixes/doc-only → patch. Say what the commits since
the last tag contain and propose a number.

## Step 1 — Ask for the version (a PR, main takes nothing else)

**Check first whether release-please already has the PR open.** Any commit since the
last tag with a conventional subject (`feat:`, `fix:`, …) makes release-please infer the
version itself and open `chore(main): release X.Y.Z` on the first such merge, refreshing
it on every push to main. If that PR exists and states the version you agreed on, skip
this step and go to Step 2 — a `Release-As:` PR would only add an empty commit that gets
closed unmerged.

```sh
gh pr list --search "chore(main): release in:title" --json number,title,updatedAt
```

Only when no such PR exists, or it names the wrong version:

```sh
git checkout -b release-<VERSION>
git commit --allow-empty -m "chore: release <VERSION>" -m "Release-As: <VERSION>"
git push -u origin release-<VERSION>
gh pr create --title "chore: release <VERSION>" --body "Release-As: <VERSION>"
```

**Critical:** the `Release-As:` footer must survive the squash-merge message, or
release-please sees nothing. Tell the user to check the squash body before merging.

User merges. Then `git checkout main && git pull`.

## Step 2 — The release PR

release-please runs on the push to main and opens `chore(main): release <VERSION>` holding
the version, the CHANGELOG entry, and the bumped pins (gitlab-ci.md, circleci.md, ci-other.md,
self-hosting.md, internal/hosted, deploy/.env.example). Watch for it:

```sh
gh run list --workflow release-please.yml --limit 3
gh pr list --search "release" --limit 5
gh pr diff <N>          # review the pins and the CHANGELOG with the user
```

release-please opens and updates the PR as the cross-repo App, so the PR's own `ci.yml`
run starts by itself and the ruleset's required checks report on it (`gh pr checks <N>`).
If the release-please run shows the warning "the cross-repo App is not installed on
gocov/gocov", the PR fell back to GITHUB_TOKEN: its CI then sits behind **"Approve and
run"** on the PR page (github-actions[bot] never graduates out of `first_time_contributors`),
and that click is the user's — point it out before the merge.

Until this is merged nothing is tagged — a wrong version is a PR comment, not a burnt tag.
User merges it.

## Step 3 — The tag build and the deploy

Merging tags `v<VERSION>` and, because a GITHUB_TOKEN tag cannot trigger a workflow,
release-please *calls* `release.yml` directly. The push to main is the user's merge, so no
"Approve and run" here. Watch it:

```sh
gh run list --limit 5
```

To wait on the run, poll its status as the last gotcha below describes.

No human gate in this run: once the image and the self-host smoke test are green and
`ci.yml` has passed on the tagged commit (the `publish / ci` job waits for it), the
**production deploy** starts by itself — it pulls the image, rolls app.gocov.dev, and
smoke-tests `/healthz` plus a real upload from `gocov/smoke`.

The build publishes: 10 binaries + `checksums.txt` on the release, the GHCR server image
(`vX.Y.Z`), and — after the deploy is green — the four wrapper bump PRs. Only then does
the deploy's `promote` job mark the GitHub release **Latest** and move the image's `X.Y`
and `latest` tags to it; until the deploy passes, both stay on the previous release.

## When the release contains a server-side feature the wrappers use

Two ordering rules:

- The wrappers' own feature PRs (the ones teaching them the new flow) go onto their mains
  **before** the gocov release. They carry no `release` label, so merging them publishes
  nothing; the bump PR this release opens then tags a wrapper release containing both the
  feature and the new CLI pin, and no wrapper version ever ships the feature without it.
- The bump PRs merge only **after the production deploy is green**. A wrapper that speaks
  the new protocol against a server still on the old version fails for real users; the
  deploy is what makes the feature exist. `bump-wrappers` runs behind the deploy, so the PRs
  do not exist before then.

The first rule does not apply to an ordinary release.

## Step 4 — The wrappers

```sh
gh pr list --repo gocov/gocov-action     --label release
gh pr list --repo gocov/upload-pipe      --label release
gh pr list --repo gocov/gitlab-component --label release
gh pr list --repo gocov/circleci-orb     --label release
```

Merging each one **is** that wrapper's release, and `bump-wrappers` queues each for
auto-merge: it merges itself once the checks its repo's `main` requires have passed — the
action uploads with the new CLI on every runner OS, the pipe, the component and the orb
against a fake server on amd64 and arm64 (the orb's checks run on CircleCI and reach the PR
as `ci/circleci: …` statuses). A wrapper whose `main` requires no checks is not queued (the
job warns); merge that one by hand. A bump PR still open with red checks is a real failure of
the new CLI in that wrapper: read the check, do not merge past it.

If a bump PR never appeared, the deploy has not finished (or failed), or the App token step
in `release.yml` failed — read that job's log before opening anything by hand (the App must
be installed on all four wrapper repos). If one was not queued for auto-merge, the job's
`Queue the bump PRs for auto-merge` step says why.

## Step 5 — Verify

```sh
scripts/verify-release.sh v<VERSION>
```

The release run does this itself: its last job, `publish / wrappers / verify / verify`, runs
verify-release once the bump PRs are open and retries for up to 30 minutes while they
auto-merge and the wrappers publish. Green there is the verdict; red means a wrapper did
not land in time, and the job summary names which check. Running the script by hand is
for a second look. All checks passing is the expected result once the wrappers are
merged and their builds are done (the pipe's multi-arch image and the component's GitLab
pipeline take a few minutes); before that, the wrapper checks are legitimately behind.

Give the user a final summary: the version, the four merged PRs, the deploy result, and
the verify score.

## Gotchas worth remembering

- **A deploy that fails after its rollout** (the smoke steps come after it) leaves production
  on the new tag but skips `docs`, the wrapper bumps and verify. Re-running the run's failed
  jobs uses the run's own workflow files, so a fix merged since does not apply. Fix the
  cause, then dispatch `deploy.yml` with the tag (redeploys the same image, runs the smoke
  steps, moves docs-live) and, once green, `wrappers.yml` with the tag (bump PRs and
  verify). Both are the user's to dispatch.

- The release build's jobs live **under the release-please run** (`publish / release`,
  `publish / image`, `publish / ci`, `publish / wrappers / bump-wrappers`, `publish / selfhost-smoke`,
  `publish / deploy / deploy`, `publish / deploy / docs`, `publish / deploy / promote`, `publish / wrappers / verify / verify`), because release-please *calls* `release.yml`.
  `gh run list --workflow release.yml` shows no new run — read
  `gh api repos/gocov/gocov/actions/runs/<release-please-run-id>/jobs` and
  `.../pending_deployments` instead. A run in status `waiting` is the deploy gate.
- upload-pipe created GitHub releases only from 0.20.0 on; before that it published plain
  git tags, so for older versions use `gh api repos/gocov/upload-pipe/tags`.

- A tag pushed with GITHUB_TOKEN starts no workflow; that is why `release.yml` is called,
  not triggered. Never "fix" it by re-pushing the tag.
- `-X main.version` comes from `$TAG`, not `GITHUB_REF_NAME` (on the called path that
  would be `main`).
- Production follows *release tags*, not main: `deploy.yml` registers a task definition
  from `deploy/ecs/` at the tag and updates the ECS service, so the task definition moves
  with the release.
- The pipe's Bitbucket mirror needs `BITBUCKET_MIRROR_APP_PASSWORD`; git auth there uses
  the fixed username `x-bitbucket-api-token-auth`. It warns rather than fails when unset —
  verify-release is what notices.
- Escape hatch: if the bot is in the way, a hand-pushed `v*` tag still runs the whole
  release build, creating the GitHub release itself.
- Rollback: dispatch `deploy.yml` with an older release tag. No rebuild, seconds.
- `gh run watch` returns immediately in this environment instead of blocking. To wait on a
  run, poll `gh api repos/gocov/gocov/actions/runs/<id> --jq .status` in a background Bash
  loop until it reads `waiting` (the deploy gate) or `completed`.
- `verify-release.sh` skips its two "open the image and read its version" checks when
  Docker is not running locally — that is 21/0/2, not a failure. For a true 23/23, dispatch
  the workflow instead: `gh workflow run verify-release.yml -f tag=v<VERSION>`.
