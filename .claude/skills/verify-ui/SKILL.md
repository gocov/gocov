---
name: verify-ui
description: Look at the web UI for real after a change under web/ or to a page's API - opens the pages in headless Chrome, light and dark, desktop and phone width, reports console errors, failed requests and overflow, and takes screenshots to inspect. Use before calling UI work done.
argument-hint: "[page names or /paths, default: the pages the diff touches]"
allowed-tools: Bash, Read, Grep, Glob, Edit
---

# Verify the web UI

Arguments: **$ARGUMENTS**. Page names or paths to check; with none, pick the pages the
current diff can change. A shared component, a token or a template means every page.

```sh
node .claude/skills/verify-ui/scripts/verify-ui.mjs                  # every page
node .claude/skills/verify-ui/scripts/verify-ui.mjs repo upload      # some of them
node .claude/skills/verify-ui/scripts/verify-ui.mjs /w/github/gh-new # any path
```

It builds `web/`, starts its own `gocov-preview` on a free port with the seeded data and
fake sign-in, and stops it again. `PAGES` in the script is the list of names.

1. Run it. Each `FAIL` line names the variant and what went wrong; fix the cause and
   run it again. Never silence a finding by dropping the page or the check.
2. A clean run only means nothing broke loudly. Read the screenshots of the pages the
   change is about, at least one dark and one phone view among them, and compare them
   with what the change was meant to do: cut-off or overlapping text, unreadable
   contrast, an empty state where data belongs, a control pushed off its row.
3. The script only opens pages. If the change is in what happens on a click, a form or
   a hover, try that in the Browser pane against the preview (`.claude/launch.json`).

## Gotchas

- A page added in `web/src/router.tsx` needs a line in `PAGES`, or it is never checked.
- Paths under `/<page>/github/` are opened as the GitHub dev user, all others as the
  Bitbucket one. The `gh-*` workspaces are the three GitHub App connection states.
- `--no-build` keeps the last web build: right for a second look, wrong after an edit.
- `docs/assets` is not this skill's output: `scripts/docs-screenshots.mjs` makes those.
  If a page shown there changed, say that the docs screenshots are out of date.

Report the pages and variants checked, what you fixed, what you saw in the screenshots,
and what was not tried (interactions, states the seed data does not have).
