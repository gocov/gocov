#!/usr/bin/env bash
# The CLA check on pull requests (.github/workflows/cla.yml). Outside
# contributions need the Contributor License Agreement in CLA.md signed:
# whoever opens a pull request and whoever authored its commits signs it
# once, by posting the phrase from CLA.md as a comment on the pull request.
#
# Every run does the whole job from scratch, whatever event started it: it
# works out who on the pull request has not signed yet, records the
# signature of each of them who has posted the phrase there, sets the
# `cla` commit status on the head commit (the check branch protection on
# main requires) and keeps one comment on the pull request that names
# whoever is still missing. Because a run reads the comments instead of
# the event that started it, a run GitHub cancels loses nothing: the next
# one finds the same comment. A status rather than the job's own check,
# because an issue_comment run's check belongs to main's head commit, not
# to the pull request's.
#
# Signatures live in signatures.jsonl on the cla-signatures branch, one
# JSON object per line: the GitHub account's numeric id (a login can be
# renamed, the id cannot), its login, the comment that signed and when,
# and the commit of CLA.md that was in force. docs/development.md sets the
# branch up. Bots and the maintainer, who owns the code already, never
# need to sign.
#
# DRY_RUN=1 prints every write instead of making it, so it can run
# against a real pull request from a laptop:
#
#   DRY_RUN=1 REPO=gocov/gocov PR=320 scripts/cla.sh
set -euo pipefail

cd "$(dirname "$0")/.."
: "${REPO:?}" "${PR:?}"

# The maintainer's numeric GitHub id (bykclk), space-separated with spaces
# around, for the match below.
exempt_ids=' 15069983 '
branch=cla-signatures
file=signatures.jsonl
marker='<!-- gocov-cla -->'
cla_url="https://github.com/$REPO/blob/main/CLA.md"
contributing_url="https://github.com/$REPO/blob/main/CONTRIBUTING.md#contributor-license-agreement"

# The signing phrase is the one text block in CLA.md, so the agreement and
# the check cannot disagree about it.
phrase=$(sed -n '/^```text$/{n;p;q;}' CLA.md)
if [ -z "$phrase" ]; then
	echo "::error::found no signing phrase in CLA.md" >&2
	exit 1
fi

# "a, b, c"
join() {
	local out
	out=$(printf '%s, ' "$@")
	printf '%s' "${out%, }"
}

# A write to the API with a JSON body. Prints the response; under DRY_RUN
# prints the request instead and answers {}.
api_write() {
	local method=$1 path=$2 body=$3
	if [ -n "${DRY_RUN:-}" ]; then
		printf 'DRY_RUN %s %s %s\n' "$method" "$path" "$body" >&2
		echo '{}'
		return 0
	fi
	gh api --method "$method" "$path" --input - <<<"$body"
}

# $sig_sha (the file's blob, which an update must name) and $sig_content.
load_signatures() {
	local resp
	if ! resp=$(gh api "repos/$REPO/contents/$file?ref=$branch"); then
		echo "::error::could not read $file on the $branch branch (docs/development.md sets it up)" >&2
		exit 1
	fi
	sig_sha=$(jq -r .sha <<<"$resp")
	sig_content=$(jq -r '.content | gsub("\n"; "") | @base64d' <<<"$resp")
}

signed() {
	jq -e --argjson id "$1" 'select(.id == $id)' <<<"$sig_content" >/dev/null
}

# Who on the pull request still has to sign: @logins in $missing, their
# ids in $missing_ids, and in $unlinked the short shas of commits whose
# author email belongs to no GitHub account, which nobody can sign for.
find_missing() {
	missing=() missing_ids=() unlinked=()
	while read -r id login; do
		if [ "$id" = unlinked ]; then
			unlinked+=("$login")
			continue
		fi
		case "$login" in *'[bot]') continue ;; esac
		case "$exempt_ids" in *" $id "*) continue ;; esac
		if ! signed "$id"; then
			missing+=("@$login")
			missing_ids+=("$id")
		fi
	done <<<"$people"
}

# The signature lines to add: one for each person still missing who has
# posted the phrase on this pull request (case, spacing and a final full
# stop aside), from their first such comment.
new_signatures() {
	[ ${#missing_ids[@]} -gt 0 ] || return 0
	jq -c --arg phrase "$phrase" --argjson ids "[$(join "${missing_ids[@]}")]" \
		--argjson pr "$PR" --arg cla "$cla_commit" '
		def norm: ascii_downcase | gsub("\\s+"; " ") | ltrimstr(" ") | rtrimstr(" ") | rtrimstr(".");
		select(.user.id as $u | any($ids[]; . == $u))
		| select((.body | norm) == ($phrase | norm))
		| {id: .user.id, login: .user.login, signed_at: .at, comment: .url, pull_request: $pr, cla: $cla}' \
		<<<"$comments" | jq -sc 'unique_by(.id)[]'
}

load_signatures
pr_json=$(gh api "repos/$REPO/pulls/$PR")
head_sha=$(jq -r .head.sha <<<"$pr_json")
# The commits endpoint stops at 250, so past that some authors would go
# unchecked.
if [ "$(jq -r '.commits // 0' <<<"$pr_json")" -gt 250 ]; then
	echo "::error::the pull request has more than 250 commits; the CLA check cannot see all their authors" >&2
	exit 1
fi
people=$(
	{
		jq -r '"\(.user.id) \(.user.login)"' <<<"$pr_json"
		gh api --paginate "repos/$REPO/pulls/$PR/commits" \
			--jq '.[] | if .author then "\(.author.id) \(.author.login)" else "unlinked \(.sha[0:7])" end'
	} | sort -u
)
comments=$(gh api --paginate "repos/$REPO/issues/$PR/comments" \
	--jq '.[] | {id, body, url: .html_url, at: .created_at, user: {id: .user.id, login: .user.login}} | @json')
find_missing

if [ ${#missing_ids[@]} -gt 0 ]; then
	cla_commit=$(gh api "repos/$REPO/commits?path=CLA.md&sha=main&per_page=1" --jq '.[0].sha')
	# Two pull requests recording at once race for the file: the loser's
	# update names a stale blob and is refused, so it reads the file again
	# and retries with whatever is still unrecorded.
	for attempt in 1 2 3 4 5; do
		lines=$(new_signatures)
		[ -n "$lines" ] || break
		# $sig_content lost its final newline to the command substitution
		# that read it, so the separator goes back in here.
		content="${sig_content:+$sig_content$'\n'}$lines"
		if api_write PUT "repos/$REPO/contents/$file" "$(jq -n \
			--arg msg "Record the CLA signature of $(jq -rs 'map(.login) | join(", ")' <<<"$lines")" \
			--arg content "$content"$'\n' --arg sha "$sig_sha" --arg branch "$branch" \
			'{message: $msg, content: ($content | @base64), sha: $sha, branch: $branch}')" >/dev/null; then
			echo "recorded the signatures of $(jq -rs 'map(.login) | join(", ")' <<<"$lines")"
			sig_content=$content
			find_missing
			break
		fi
		if [ "$attempt" = 5 ]; then
			echo "::error::could not record the CLA signatures" >&2
			exit 1
		fi
		sleep "$attempt"
		load_signatures
		find_missing
	done
fi

if [ ${#missing[@]} -eq 0 ] && [ ${#unlinked[@]} -eq 0 ]; then
	state=success
	description='Everyone on this pull request has signed the CLA'
elif [ ${#missing[@]} -gt 0 ]; then
	state=failure
	description="Waiting for ${#missing[@]} CLA signature(s)"
else
	state=failure
	description="${#unlinked[@]} commit(s) have no GitHub account as author"
fi
# ${a[*]+...}: an empty array is "unbound" under set -u in bash before 4.4,
# which is still the macOS bash a DRY_RUN may run under.
echo "$state: $description ${missing[*]+${missing[*]}} ${unlinked[*]+${unlinked[*]}}"
api_write POST "repos/$REPO/statuses/$head_sha" "$(jq -n --arg state "$state" \
	--arg description "$description" --arg url "$cla_url" \
	'{state: $state, context: "cla", description: $description, target_url: $url}')" >/dev/null

# The one comment: posted when someone has to act, kept current, and
# turned into a thank-you once nobody does. A pull request that never
# needed a signature gets no comment at all.
bot=$(jq -sc --arg marker "$marker" \
	'map(select(.user.login == "github-actions[bot]" and (.body | startswith($marker)))) | first // empty' <<<"$comments")
existing=$(jq -r '.id // empty' <<<"$bot")
existing_body=$(jq -r '.body // empty' <<<"$bot")

if [ "$state" = success ]; then
	[ -n "$existing" ] || exit 0
	body="$marker"$'\n'"Everyone on this pull request has signed the [CLA]($cla_url). Thank you!"
else
	body="$marker"$'\n'"Thanks for the pull request! Before it can be merged, everyone who authored its commits signs the [gocov Contributor License Agreement]($cla_url) once. [CONTRIBUTING.md]($contributing_url) explains why."
	if [ ${#missing[@]} -gt 0 ]; then
		body+=$'\n\n'"$(join "${missing[@]}"): please read it, then post this comment here:"$'\n\n'"\`\`\`text"$'\n'"$phrase"$'\n'"\`\`\`"
	fi
	if [ ${#unlinked[@]} -gt 0 ]; then
		body+=$'\n\n'"These commits were authored with an email address that is not linked to any GitHub account, so nobody can sign for them: $(join "${unlinked[@]}"). Add that address to your GitHub account, or amend the commits with an address that is linked."
	fi
fi

if [ "$body" = "$existing_body" ]; then
	exit 0
fi
if [ -n "$existing" ]; then
	api_write PATCH "repos/$REPO/issues/comments/$existing" "$(jq -n --arg body "$body" '{body: $body}')" >/dev/null
else
	api_write POST "repos/$REPO/issues/$PR/comments" "$(jq -n --arg body "$body" '{body: $body}')" >/dev/null
fi
