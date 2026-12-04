# Contributing to gocov

Thanks for helping. Bug fixes, new coverage formats, docs fixes and reports of what did not work for you are all
welcome. Everyone taking part follows the [code of conduct](CODE_OF_CONDUCT.md).

## Before you start

- **Bugs and feature requests** go to [GitHub issues](https://github.com/gocov/gocov/issues). The bug report form asks
  for what a fix needs: which version you ran (hosted, or `gocov-server version` on your own instance), what you
  uploaded and what you expected.
- **Security issues** never go to a public issue: report them privately, as [SECURITY.md](SECURITY.md) describes.
- **For anything larger than a small fix**, open an issue first and describe what you plan. Agreeing on the approach
  before you write the code saves both of us a rewrite.

## Building and testing

You need the Go version in [`go.mod`](go.mod). Node is only needed for the web UI in `web/`.

```sh
go build ./...
go vet ./...
go test ./...
```

`gofmt` must report nothing, and CI runs the tests with `-race`. The Postgres integration tests, the web UI's toolchain
and a preview server with synthetic data, so you can see UI changes without a database or OAuth, are described in
[Development](docs/development.md).

If your change alters what users see or do, update the matching page in [`docs/`](docs/README.md) in the same pull
request; it is also the docs.gocov.dev site.

## Pull requests

- **The title is a [Conventional Commit](https://www.conventionalcommits.org/) subject**, such as
  `fix(web): keep the trend chart inside its card`. Pull requests are squash-merged, so the title becomes the commit on
  `main` and the release notes are built from it; the `pr-title` check refuses any other title.
  [Development § Commit subjects](docs/development.md#commit-subjects) lists the types and what each one means.
- Keep one change per pull request, with tests for the behaviour it changes.
- CI must pass, and the maintainer reviews every pull request before it is merged.

## Who decides

gocov has one maintainer, [Ömer Büyükçelik](https://github.com/bykclk), who reviews every pull request and decides
what goes in. Those decisions are made in the open, on the issue or pull request, and when the answer is no, you get
the reason. Expect a first reply within a few working days; if a week goes by without one, a ping on the thread is
welcome.

## Contributor License Agreement

Before the first pull request of yours can be merged, you sign the [gocov Contributor License Agreement](CLA.md) once.
You keep the copyright in your work; the agreement lets the maintainer offer gocov under other terms as well, and its
opening paragraphs say exactly what it allows. To sign, post the comment in [§ 7](CLA.md#7-signing) on your pull
request, where the CLA bot's comment quotes it too.

The `cla` check turns green once everyone who authored the pull request's commits has signed. It finds each commit's
author by GitHub account, so commit with an email address that is linked to yours. One signature covers all your
contributions.

## License

gocov is licensed under the [AGPL-3.0](LICENSE). By contributing, you agree that your contributions are licensed under
it and under the [CLA](CLA.md).
