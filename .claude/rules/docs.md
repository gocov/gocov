---
paths:
  - "docs/**"
  - "zensical.toml"
  - "overrides/**"
  - "wrangler.jsonc"
  - "requirements-docs.txt"
---

# docs/ — user docs and the docs.gocov.dev site

User-facing docs are in `docs/`, organized user-first: getting-started, per-CI upload recipes (github-actions, gitlab-ci, bitbucket-pipelines, circleci, ci-other) plus languages, feature pages (pull-requests, connecting, coverage-gate, parts, ignoring-files, coverage-changed), reference (cli, api), and a self-hosting section (self-hosting, sign-in, forge-connections for the operator side of connections, configuration, development). User pages never mention environment variables or deployment; that material stays in the self-hosting section. Update the relevant page when changing user-visible behavior.

Fixed filenames: `docs/sign-in.md` and `docs/configuration.md` keep their names (linked from the app's layout template and `TestConfigurationDocIsInSync` respectively). The pinned-version snippets live in gitlab-ci.md, circleci.md, ci-other.md and self-hosting.md between release-please markers; `TestPinnedCLIVersionIsInSync` names the files and release-please bumps them. Change a version only inside the markers, never the markers themselves. `/check-pins` verifies the copies agree.

The same files are the docs site at docs.gocov.dev: `zensical.toml` at the root points at `docs/`, `overrides/` carries everything site-only: `main.html` (the home page's `<title>`, the Open Graph and Twitter tags, two small style tweaks), `assets/stylesheets/gocov.css` (registered as `extra_css`; maps the app's tokens onto the theme's custom properties and self-hosts IBM Plex from `assets/fonts/`, copied from `web/src/styles/fonts/`), a copy of the app's mark (`assets/gocov*.svg` — keep it in step with `internal/server/static/favicon.svg`), the 1200×630 link-preview card `assets/social-card.png` (a rendered PNG with no source in the repo — re-render it if the mark or the pitch changes), `robots.txt` pointing crawlers at the sitemap, and the `_headers` file Cloudflare parses. The stylesheet's colours are copies of `web/src/styles/tokens.css`, light and dark: change one, change the other. CI builds with `zensical build --strict`, so a link to a page that no longer exists fails the build; run `/docs-check` before pushing a docs change. Cloudflare Workers Builds runs the same build on every push to the `docs-live` branch (its production branch — not `main`) and uploads `site/` as static assets per `wrangler.jsonc` — no Worker script, so the file is deploy config only. `deploy.yml` moves `docs-live` to the release tag once app.gocov.dev is running it, so a docs change merged to `main` goes live with the next release's deploy, not on merge; for an urgent fix between releases, push the commit to `docs-live` by hand (the next deploy overwrites it). `docs/` stays plain Markdown — no frontmatter, no site-only files — because it is read on GitHub too, and `docs/README.md` is the site's home page.
