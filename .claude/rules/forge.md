---
paths:
  - "internal/forge/**"
  - "internal/rest/**"
  - "internal/auth/**"
---

# Forge clients, sign-in providers and the shared REST plumbing

No forge-specific types or URLs may leak out of the concrete forge implementations (`internal/forge/{bitbucket,github,gitlab}`); the rest of the codebase sees only what `internal/forge` itself declares (`forge.Forge`, its sentinels and a few shared types), and `forge/fake` is the test double. `TestOnlyWiringImportsConcreteForges` fails the build if any file outside `cmd/gocov-server`, tests included, imports one of them: a type other packages need from an implementation (`Grant`, `RunClaim`, `ClaimRejectedError`) lives in `internal/forge` instead.

A forge is named by `forge.Bitbucket`, `forge.GitHub` or `forge.GitLab` wherever code compares, looks up or keys by it; the quoted name stays only in tests, the `storetest` contract suite and `gocov-preview`'s seed data, in SQL, and in a client's `rest.Client.Name` error label. A file that imports `forge` names such a parameter `forgeName`, never `forge`, so the package is not shadowed. CI provider names (`UploadMeta.CIProvider`: the same three words plus `circleci`) are a different set and keep their own literals.

The forge packages and the `internal/auth` sign-in providers share their request plumbing through `internal/rest` (build, authorize, bounded reads, pagination, uniform `*rest.Error` on a refused answer). A forge client keeps only what its API means — paths, payloads, which status maps to which sentinel. New request-level behaviour (retries, size limits, pagination shapes) belongs in `rest`, not copied into a client.

Grant refresh and token caching are not the client's job: `internal/core/forges.go` refreshes a grant, persists the rotated refresh token under the store's `WithGrantLock`, and marks a connection broken when the forge says it is gone. A client reports the condition; core decides what to do with it.
