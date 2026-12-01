#!/usr/bin/env bash
# The edit half of a wrapper bump: wrappers.yml's bump-wrappers job clones
# a wrapper, runs this in the checkout, and commits and opens the PR from
# what it prints. Kept out of the workflow so it can be tested before a
# release runs it — scripts/bump-wrapper-test.sh runs it against the real
# wrappers on every CI run.
#
#   bump-wrapper.sh <action|pipe|component|orb> <checkout> <gocov tag>
#
# Pins <gocov tag> in the wrapper and writes its release: the next minor
# after the wrapper's newest release tag, as the newest `## X.Y.Z` heading
# of CHANGELOG.md, which the wrapper's tag-on-release-merge tags (v-prefixed
# for the action and the orb). Prints "<old pin> <next version>", or
# nothing when the wrapper already pins the tag.
#
# The entry under that heading is the pin line and then whatever waits
# under `## Unreleased`: a wrapper change merged between two releases
# writes its changelog lines there, because a version heading of its own
# would not be tagged, and this is where they get their version.
set -euo pipefail

usage() { echo "usage: $0 <action|pipe|component|orb> <checkout> <gocov tag>" >&2; exit 2; }
[ $# -eq 3 ] || usage
kind=$1 dir=$2 tag=$3
[[ "$tag" =~ ^v[0-9]+\.[0-9]+\.[0-9]+$ ]] || { echo "not a gocov release tag: $tag" >&2; exit 2; }
cd "$dir"

# The pinned CLI, and the verb the changelog entry uses for it.
case $kind in
  action)
    verb=Pin
    old=$(sed -n 's/^ *default: *\(v[0-9][0-9.]*\) *$/\1/p' action.yml) ;;
  pipe)
    verb=Bake
    old=$(sed -n 's/^ARG GOCOV_VERSION=\(v[0-9][0-9.]*\) *$/\1/p' Dockerfile) ;;
  component)
    verb=Install file=templates/upload.yml
    old=$(sed -n 's/^ *default: *\(v[0-9][0-9.]*\) *$/\1/p' "$file") ;;
  orb)
    verb=Pin file=src/commands/upload.yml
    old=$(sed -n 's/^ *default: *\(v[0-9][0-9.]*\) *$/\1/p' "$file") ;;
  *) usage ;;
esac
[ -n "$old" ] || { echo "$kind: no pinned CLI version found" >&2; exit 1; }
[ "$old" != "$tag" ] || exit 0

# The next release: the minor after the newest release tag. Floating tags
# (the action's v1) are not versions and are skipped.
latest=$(git tag --list | sed 's/^v//' | grep -E '^[0-9]+\.[0-9]+\.[0-9]+$' | sort -V | tail -1)
[ -n "$latest" ] || { echo "$kind: no release tags found" >&2; exit 1; }
major=${latest%%.*} rest=${latest#*.}
next="$major.$(( ${rest%%.*} + 1 )).0"

case $kind in
  action)
    sed -i "s|^\( *default: *\)$old\$|\1$tag|" action.yml ;;
  pipe)
    sed -i "s|^ARG GOCOV_VERSION=$old\$|ARG GOCOV_VERSION=$tag|" Dockerfile
    # pipe.yml carries the version too, for the Atlassian catalog.
    sed -i "s|^image: gocov/upload-pipe:[0-9][0-9.]*\$|image: gocov/upload-pipe:$next|" pipe.yml ;;
  component | orb)
    # The `version` default in $file, and the README table that shows it.
    sed -i "s|^\( *default: *\)$old\$|\1$tag|" "$file"
    sed -i "s|\`$old\`|\`$tag\`|g" README.md ;;
esac

# The entry: the new heading goes above every released one, the pin line
# first (the wrapper's check-pins.sh reads the first CLI an entry names),
# then the lines that were waiting. `## Unreleased` is where they wait; a
# `## $next` heading written ahead of the release is taken the same way,
# so a release never has two sections of one number. Both headings go:
# what is left above the entry is only what stood above the first heading.
awk -v ver="$next" -v pin="- $verb gocov CLI $tag (was $old)." '
  /^## / {
    held = begun = 0
    if (tolower($0) ~ /^## \[?unreleased\]? *$/ || ($2 == ver && NF == 2)) { part = "waiting"; next }
    part = "released"
  }
  part == "" { top[++ntop] = $0; next }
  part == "waiting" {
    # Blank lines survive inside one waiting section, not around it.
    if ($0 ~ /^[ \t]*$/) { if (begun) held++; next }
    for (; held > 0; held--) waiting[++nwaiting] = ""
    waiting[++nwaiting] = $0
    begun = 1
    next
  }
  { released[++nreleased] = $0 }
  END {
    while (ntop > 0 && top[ntop] ~ /^[ \t]*$/) ntop--
    for (i = 1; i <= ntop; i++) print top[i]
    if (ntop > 0) print ""
    print "## " ver
    print ""
    print pin
    for (i = 1; i <= nwaiting; i++) print waiting[i]
    print ""
    for (i = 1; i <= nreleased; i++) print released[i]
    for (i = 1; i <= nwaiting; i++) if (waiting[i] ~ /^- /) folded++
    if (folded) printf "%d waiting changelog line(s) released as %s\n", folded, ver >"/dev/stderr"
  }
' CHANGELOG.md >CHANGELOG.new && mv CHANGELOG.new CHANGELOG.md

echo "$old $next"
