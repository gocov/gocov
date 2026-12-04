#!/usr/bin/env bash
# Tests scripts/bump-wrapper.sh against the real wrappers, as they are on
# their main branches today — the half of a release that otherwise runs
# for the first time during the release. For each wrapper:
#
#   - a bump to a new CLI prints the old pin and the next version (the
#     minor after the newest release tag), writes that version as the
#     newest CHANGELOG.md heading, and leaves the wrapper passing its own
#     scripts/check-pins.sh;
#   - the entry is the pin line and then every line that waited under
#     `## Unreleased`, whether the wrapper has such lines today or the
#     test puts some there, and it is what the wrapper's release notes
#     carry; the entries of earlier releases are left as they were;
#   - a heading of the next version written ahead of the release does not
#     become a second section of that number;
#   - the wrapper's own tag-on-release-merge step, run on the result,
#     reads the tag this script meant (the contract between the two
#     repos), and that tag does not exist yet;
#   - a bump to the CLI already pinned prints nothing and changes nothing.
#
# Needs network access to github.com; ci.yml's workflows job runs it.
set -euo pipefail

cd "$(dirname "$0")/.."
bump=$PWD/scripts/bump-wrapper.sh
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
fails=0
fail() { echo "FAIL: $*"; fails=$((fails + 1)); }

# The step the wrapper's tag-on-release-merge runs to read its version,
# run as-is from its workflow file; prints the tag it would push.
tag_step() {
  python3 - "$1/.github/workflows/tag-on-release-merge.yml" >"$work/step.sh" <<'PY'
import sys, yaml
wf = yaml.safe_load(open(sys.argv[1]))
steps = [s for job in wf["jobs"].values() for s in job.get("steps", [])]
print(next(s["run"] for s in steps if s.get("name") == "Read the version CHANGELOG.md releases"))
PY
  : >"$work/out"
  (cd "$1" && GITHUB_OUTPUT="$work/out" bash -e "$work/step.sh" >/dev/null) || return 1
  sed -n 's/^tag=//p' "$work/out"
}

# What each wrapper's release puts in its release notes for a version: the
# lines of that version's CHANGELOG.md section, by the awk all four use.
notes() { awk -v v="$2" '/^## /{f = ($2 == v); next} f' "$1" | grep . || true; }
# The lines waiting for a release: those under `## Unreleased`, and under
# a heading of version $2 written ahead of it.
waiting() {
  awk -v v="$2" '/^## /{f = (tolower($0) ~ /^## \[?unreleased\]? *$/ || $2 == v); next} f' "$1" | grep . || true
}
# The entries of every release but version $2, headings included.
released() { awk -v v="$2" '/^## /{f = ($0 ~ /^## [0-9]/ && $2 != v)} f' "$1"; }
# Puts the section given on stdin above the first heading of $1.
put_on_top() {
  cat >"$work/section"
  awk -v section="$work/section" '
    !done && /^## / { while ((getline line <section) > 0) print line; print ""; done = 1 }
    { print }' "$1" >"$1.new"
  mv "$1.new" "$1"
}

# Runs the bump to v99.0.0 in checkout $1 and checks the release it writes
# against the wrapper it was cloned from, $src; $2 says which checkout it
# is, for a failure.
check_bump() {
  local d=$1 what=$2 out head tag expect
  expect=$(waiting "$d/CHANGELOG.md" "$want")
  out=$("$bump" "$kind" "$d" v99.0.0 2>"$work/err") || {
    cat "$work/err"
    fail "$repo ($what): bump-wrapper.sh failed"
    return
  }
  [ "$out" = "$pin $want" ] || fail "$repo ($what): printed '$out', want '$pin $want'"
  # The first heading is cut here, not by `| head -1`: under set -e and
  # pipefail, head leaving early could kill sed, and the test with it.
  head=$(sed -n 's/^## \([0-9][0-9.]*\) *$/\1/p' "$d/CHANGELOG.md")
  head=${head%%$'\n'*}
  [ "$head" = "$want" ] || fail "$repo ($what): newest CHANGELOG.md heading is '$head', want '$want'"
  # Nothing is left waiting above the release, and no heading comes twice.
  [ "$(grep -m1 '^## ' "$d/CHANGELOG.md")" = "## $want" ] ||
    fail "$repo ($what): '$(grep -m1 '^## ' "$d/CHANGELOG.md")' is above the '## $want' heading"
  [ -z "$(grep '^## ' "$d/CHANGELOG.md" | sort | uniq -d)" ] ||
    fail "$repo ($what): CHANGELOG.md has a heading twice: $(grep '^## ' "$d/CHANGELOG.md" | sort | uniq -d | tr '\n' ' ')"
  # The entry, as the release notes will carry it: the pin, then what waited.
  notes "$d/CHANGELOG.md" "$want" >"$work/notes"
  grep -qF "gocov CLI v99.0.0 (was $pin)." <<<"$(sed -n 1p "$work/notes")" ||
    fail "$repo ($what): the $want entry does not start with the line for v99.0.0"
  [ "$(sed 1d "$work/notes")" = "$expect" ] ||
    fail "$repo ($what): the $want entry does not carry the waiting lines as they were"
  [ "$(released "$d/CHANGELOG.md" "$want")" = "$(released "$src/CHANGELOG.md" "$want")" ] ||
    fail "$repo ($what): the entries of earlier releases changed"
  if [ "$kind" = pipe ]; then
    grep -qx "image: gocov/upload-pipe:$want" "$d/pipe.yml" || fail "$repo ($what): pipe.yml does not carry $want"
  fi
  (cd "$d" && bash scripts/check-pins.sh >/dev/null) || fail "$repo ($what): its check-pins.sh rejects the bump"
  tag=$(tag_step "$d") || { fail "$repo ($what): its tag-on-release-merge step rejects the bump"; tag=; }
  [ "$tag" = "$prefix$want" ] || fail "$repo ($what): its tag-on-release-merge step would tag '$tag', want '$prefix$want'"
}

for spec in action:gocov-action pipe:upload-pipe component:gitlab-component orb:circleci-orb; do
  kind=${spec%%:*} repo=${spec#*:}
  echo "--- $repo"
  before=$fails
  src="$work/$kind.src"
  git clone -q "https://github.com/gocov/$repo" "$src"
  case $kind in
    pipe) pin=$(sed -n 's/^ARG GOCOV_VERSION=\(v[0-9][0-9.]*\) *$/\1/p' "$src/Dockerfile") ;;
    action) pin=$(sed -n 's/^ *default: *\(v[0-9][0-9.]*\) *$/\1/p' "$src/action.yml") ;;
    component) pin=$(sed -n 's/^ *default: *\(v[0-9][0-9.]*\) *$/\1/p' "$src/templates/upload.yml") ;;
    orb) pin=$(sed -n 's/^ *default: *\(v[0-9][0-9.]*\) *$/\1/p' "$src/src/commands/upload.yml") ;;
  esac
  latest=$(git -C "$src" tag --list | sed 's/^v//' | grep -E '^[0-9]+\.[0-9]+\.[0-9]+$' | sort -V | tail -1)
  major=${latest%%.*} rest=${latest#*.}
  want="$major.$(( ${rest%%.*} + 1 )).0"
  prefix=; case $kind in action | orb) prefix=v ;; esac

  # A bump to a CLI release newer than any real one, of the wrapper as it
  # is: with whatever waits under its `## Unreleased` today.
  d="$work/$kind.bump"
  git clone -q "$src" "$d"
  check_bump "$d" "as it is"

  # The same with changes waiting that the test wrote: two of them, one of
  # two lines, one naming another CLI release, which the wrapper's
  # check-pins.sh must not take for the pin.
  d="$work/$kind.waiting"
  git clone -q "$src" "$d"
  put_on_top "$d/CHANGELOG.md" <<'MD'
## Unreleased

- A change that waited for this release, written over two lines the way
  the entries are, and naming gocov CLI v98.0.0 on the way.
- Another one.
MD
  check_bump "$d" "changes waiting"

  # The same again under a heading of the next version, written ahead of
  # the release: the bump takes the section over instead of adding a
  # second one of that number.
  d="$work/$kind.ahead"
  git clone -q "$src" "$d"
  put_on_top "$d/CHANGELOG.md" <<MD
## $want

- A change that named its own version.
MD
  check_bump "$d" "version written ahead"

  # A bump to the CLI it already pins.
  d="$work/$kind.same"
  git clone -q "$src" "$d"
  out=$("$bump" "$kind" "$d" "$pin") || fail "$repo: bump-wrapper.sh failed on the current pin"
  [ -z "$out" ] || fail "$repo: printed '$out' for the CLI it already pins"
  [ -z "$(git -C "$d" status --porcelain)" ] || fail "$repo: changed files for the CLI it already pins"

  [ "$fails" -ne "$before" ] || echo "ok: $pin -> v99.0.0 releases $prefix$want"
done

[ "$fails" -eq 0 ] || { echo "$fails failure(s)"; exit 1; }
echo "bump-wrapper.sh: all wrappers ok"
