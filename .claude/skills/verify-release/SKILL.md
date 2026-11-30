---
name: verify-release
description: Check that a gocov release actually shipped — binaries, action pin and v1 tag, pipe image on both arches, pipe tag on both remotes, the orb in CircleCI's registry — and say who owns each failure.
argument-hint: "[tag, e.g. v0.21.0] (empty = the newest gocov release)"
allowed-tools: Bash, Read, Grep, Glob
context: fork
---

# Verify a gocov release

Run `scripts/verify-release.sh $ARGUMENTS`. It reads the published world only
(GitHub releases and tags, the default branches, Docker Hub, GHCR, Bitbucket's tag
list, CircleCI's orb registry), never the working tree, and it does not stop at the first failure, so read the
whole output before saying anything. The script header and `docs/development.md`
§ Releasing explain what each check guards.

Report in this order:

1. The summary line (`N passed, M failed, K skipped`) and the verdict.
2. Every `FAIL`, each with the repository that owns the fix and the next action:
   - **gocov @ tag** — missing binaries or checksums: the tag build in
     `gocov/gocov` (`gh run list --workflow release.yml`). Stale install snippets on
     main: the release commit did not bump the pins; `/check-pins` shows which file.
   - **gocov-action** — release or main pins the old CLI, or `v1` does not point at
     the new tag: the action's bump PR is unmerged (`gh pr list -R gocov/gocov-action`)
     or its release step failed.
   - **upload-pipe** — release or main bakes the old CLI: the pipe's bump PR is
     unmerged (`gh pr list -R gocov/upload-pipe`). Tag on GitHub but not Bitbucket:
     the mirror push did not run; the Atlassian catalog reads Bitbucket.
   - **circleci-orb** — tag or main pins the old CLI: the orb's bump PR is unmerged
     (`gh pr list -R gocov/circleci-orb`); its checks are CircleCI's, shown on the PR
     as `ci/circleci: …` statuses. The publish job not `success` on the tag, or the
     registry's newest version older than the tag: CircleCI's pipeline on the tag
     did not publish — it did not start, its tests failed, or the `CIRCLE_TOKEN` in
     the `orb-publishing` context expired.
     Pushing the tag again by hand restarts it; a new token is the user's to create.
   - **docker.io / ghcr.io** — image missing an architecture or reporting an older
     version: the image build for that tag (`gh run list -R gocov/upload-pipe`, or
     `gh run list --workflow release.yml` here).
   - **latest** — the release not marked Latest, or GHCR's `X.Y` / `latest` not the
     same digest as `vX.Y.Z`: `deploy.yml`'s `promote` job did not run, so the deploy
     failed or was skipped (the `publish / ci` gate or the smoke tests). Point at the
     release run; the fix is the user's `gh workflow run deploy.yml -f tag=<TAG>`, which
     re-runs promote once the deploy passes.
3. Every `skip`, with its reason. The two "open the image and read its version" checks
   skip without docker; the `verify-release` workflow has docker:
   `gh workflow run verify-release.yml -f tag=<TAG>`.

Timing matters: right after the gocov tag lands, the wrapper checks are
legitimately behind until their bump PRs merge. Say "waiting on the bump PRs", not
"broken". Exit code 2 means the script itself could not run (missing tool, unreadable
release); fix that before interpreting anything.

You report; the user acts. Never merge a PR, rerun a release workflow, push a tag, or
retag `v1`.
