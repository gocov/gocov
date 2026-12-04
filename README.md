# gocov

[![coverage](https://app.gocov.dev/badge/github/gocov/gocov.svg)](https://app.gocov.dev/repos/github/gocov/gocov?ref=badge)
[![release](https://img.shields.io/github/v/release/gocov/gocov)](https://github.com/gocov/gocov/releases/latest)
[![license](https://img.shields.io/github/license/gocov/gocov)](LICENSE)

Diff coverage, pull request comments and merge gates for GitHub, GitLab and Bitbucket Cloud — an open-source
alternative to Codecov and Coveralls. Use the hosted service, or run the same product yourself: one Go binary plus
Postgres.

- **Hosted** at [app.gocov.dev](https://app.gocov.dev): nothing to run. Free during early access, and public
  repositories are free; paid plans for private repositories will be announced before any billing starts. Live status
  at [status.gocov.dev](https://status.gocov.dev).
- **Self-hosted** on your own server: free under AGPL-3.0, no telemetry — see [Self-hosting](#self-hosting).

[Documentation](https://docs.gocov.dev) · [Website](https://gocov.dev) · [Changelog](CHANGELOG.md) ·
[Contributing](CONTRIBUTING.md) · [Security](SECURITY.md)

![The gocov dashboard: workspace coverage, how many gates are passing, and one row per repository with its coverage, delta, 30-day trend and gate](docs/assets/dashboard.png)

This repository tracks its own coverage with gocov: see [its report](https://app.gocov.dev/repos/github/gocov/gocov)
and [the comment gocov left on a recent pull request](https://github.com/gocov/gocov/pull/320#issuecomment-7405664032).

## Coverage on your pull requests in three steps

1. Sign in at [app.gocov.dev](https://app.gocov.dev) and pick the workspace gocov should track.
2. Connect it to your forge — one click; on GitHub it is the same App install.
3. Add one step after your tests, no secret needed (GitHub Actions shown):

```yaml
permissions:
  id-token: write                 # the job proves its identity; nothing to paste
steps:
  - run: npx jest --coverage      # or go test -coverprofile, mvn verify, pytest --cov, ...
  - uses: gocov/gocov-action@v1
    with:
      files: coverage/lcov.info
```

The job's short-lived identity token replaces the upload secret; a `GOCOV_TOKEN` secret still works where a CI cannot
mint one. The action downloads the CLI binary and checks its sha256, so there is no toolchain to install — the same
lines work whatever your tests are written in; point `files` at whatever your test runner produced. Recipes for the
rest:
[GitLab CI](docs/gitlab-ci.md) · [Bitbucket Pipelines](docs/bitbucket-pipelines.md) · [CircleCI](docs/circleci.md) ·
[any other CI](docs/ci-other.md) · [languages & formats](docs/languages.md)

From then on every push carries its own coverage: a status and delta on the commit, a diff-coverage comment on the
pull request, a gate that can block the merge, and a badge that is one line of markdown:

```markdown
[![coverage](https://app.gocov.dev/badge/github/myworkspace/myrepo.svg)](https://app.gocov.dev/repos/github/myworkspace/myrepo?ref=badge)
```

## What you get

- **Pull request surfaces:** build statuses, PR/MR comments with diff coverage, GitHub check runs and Bitbucket Code
  Insights report cards with inline annotations on uncovered changed lines — see
  [the tour](docs/pull-requests.md)
- **Coverage gate:** per-repo minimums for total and diff coverage plus a drop tolerance; a failed gate pushes a
  FAILED status your forge's merge checks can block on
- **Any language:** Go cover profiles, LCOV (Jest, Vitest, nyc, c8, cargo-llvm-cov, flutter test, lcov_ex), JaCoCo XML
  (Maven, Gradle, Android), Cobertura XML (coverage.py/pytest-cov, coverlet, gcovr, sbt-scoverage), Clover XML
  (PHPUnit, Istanbul), SimpleCov resultsets (Ruby), OpenCover XML (Coverlet, OpenCover) and xccov JSON (Xcode) —
  detected from the uploaded content, no flag needed
- **Web UI:** repo list, per-file coverage, line-by-line source view with hit counts, coverage trend chart, SVG badge
  per repo, sign-in with your forge account — a React single-page app compiled at build time and embedded in the
  server binary, so running gocov is still one binary and Postgres

## Self-hosting

The same product on your own server: the image the hosted service runs, under AGPL-3.0, with no telemetry, no
license key and nothing that calls home. It talks to the same forges — github.com, gitlab.com and Bitbucket Cloud;
GitHub Enterprise Server, Bitbucket Data Center and self-managed GitLab are not supported as forges.

### Production

Every release publishes the server image `ghcr.io/gocov/gocov-server` for amd64 and arm64, tagged with its exact
version (`vX.Y.Z`), plus `gocov-server` binaries on [GitHub Releases](https://github.com/gocov/gocov/releases).
[`deploy/`](deploy/README.md) runs the pinned image behind Caddy, which obtains and renews the TLS certificate itself,
with your own Postgres or a bundled one:

```sh
git clone https://github.com/gocov/gocov && cd gocov/deploy
cp .env.example .env   # fill it in: deploy/README.md says what goes where
docker compose -f docker-compose.prod.yml up -d
```

[`deploy/README.md`](deploy/README.md) walks through the `.env`, DNS and ports, and the Postgres choice. Then
[enable sign-in](docs/sign-in.md) and set up your forge's [app and credentials](docs/forge-connections.md); the first
screen after you sign in registers your workspace, and CI uploads with `GOCOV_SERVER` set to your instance's URL. The
operator's guide — TLS, backups, the secret key, upgrades — is [Self-hosting](docs/self-hosting.md).

### Try it on your machine

The root `docker-compose.yml` is for a local look, not for production: it builds the server from this checkout and runs
it with its own Postgres on http://localhost:8080, over plain HTTP and with a hard-coded database password.

```sh
git clone https://github.com/gocov/gocov && cd gocov
docker compose up
```

The web UI starts open, without sign-in; registering a workspace needs [sign-in](docs/sign-in.md) set up for
`http://localhost:8080` (the keys go in a `.env` file next to `docker-compose.yml`). A hosted CI runner cannot reach
your localhost, so upload from your own machine with the [CLI](docs/cli.md) and `-server http://localhost:8080`.

## Documentation

The full documentation is at **[docs.gocov.dev](https://docs.gocov.dev)**, built from [docs/](docs/README.md) in this
repository:

- [Getting started](docs/getting-started.md) — sign in, one CI step, first report
- [Migrating from Codecov or Coveralls](docs/migrating.md) — the action inputs, `codecov.yml` and the Coveralls
  settings mapped onto gocov, and the order that keeps the old tool running until the numbers agree
- Uploading from CI — [GitHub Actions](docs/github-actions.md), [GitLab CI](docs/gitlab-ci.md),
  [Bitbucket Pipelines](docs/bitbucket-pipelines.md), [CircleCI](docs/circleci.md),
  [other CI systems](docs/ci-other.md), [languages & formats](docs/languages.md)
- [Pull requests](docs/pull-requests.md) · [Connect your forge](docs/connecting.md) ·
  [Coverage gate](docs/coverage-gate.md) · [Parts](docs/parts.md) ·
  [Why coverage changed](docs/coverage-changed.md)
- [CLI](docs/cli.md) · [API & badge](docs/api.md)
- Self-hosting — [production setup](docs/self-hosting.md), [sign-in](docs/sign-in.md),
  [forge apps & credentials](docs/forge-connections.md), [configuration](docs/configuration.md),
  [development](docs/development.md)

## Contributing and support

Contributions are welcome: [CONTRIBUTING.md](CONTRIBUTING.md) covers building, pull requests and the
[Contributor License Agreement](CLA.md) you sign once. Questions, bugs and feature requests go to
[GitHub issues](https://github.com/gocov/gocov/issues); security issues go privately, as [SECURITY.md](SECURITY.md)
describes. Everyone taking part follows the [code of conduct](CODE_OF_CONDUCT.md).

## License

gocov is licensed under the [AGPL-3.0](LICENSE). In practice:

- Using gocov, hosted or on your own server without changes, places no license obligations on your code. Your
  repositories and coverage reports stay yours, closed-source ones included.
- The CI integrations — the [GitHub Action](https://github.com/gocov/gocov-action), the
  [Bitbucket pipe](https://github.com/gocov/upload-pipe), the
  [GitLab component](https://github.com/gocov/gitlab-component) and the
  [CircleCI orb](https://github.com/gocov/circleci-orb) — are MIT-licensed.
- If you change gocov and let other people use your changed version over a network, the AGPL asks you to offer them its
  source code.

This is a summary, not legal advice; [LICENSE](LICENSE) is the text that applies.
