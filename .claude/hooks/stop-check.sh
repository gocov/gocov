#!/bin/bash
# Stop: before Claude ends a turn, make sure the tree still builds, vets and
# passes its unit tests: the Go side when Go sources changed, the web UI's
# typecheck and tests when web/ changed (CI runs both). A failure is handed
# back as a blocking reason so the turn continues with the fix instead of
# ending on a broken tree.
input=$(cat)
[ "$(printf '%s' "$input" | jq -r '.stop_hook_active // false')" = "true" ] && exit 0
root=$(git rev-parse --show-toplevel 2>/dev/null) || exit 0
cd "$root" || exit 0
export NO_COLOR=1

# "Changed" means relative to HEAD, untracked files included.
steps=()
if git status --porcelain -- '*.go' 'go.mod' 'go.sum' | grep -q .; then
  steps+=("go build ./..." "go vet ./..." "go test ./...")
fi
# go test caches its results and vitest does not, so the web side remembers the
# state of web/ it last passed on and skips a turn that left web/ as it was.
web_stamp=$(git rev-parse --git-path stop-check-web)
web_key="" web_skipped=""
if git status --porcelain -- web | grep -q .; then
  if [ -d web/node_modules ]; then
    web_key=$({
      git rev-parse HEAD
      git diff --no-ext-diff --no-color HEAD -- web
      git ls-files -z -o --exclude-standard -- web | while IFS= read -r -d '' p; do
        echo "$p $(git hash-object -- "$p")"
      done
    } | git hash-object --stdin)
    [ "$web_key" = "$(cat "$web_stamp" 2>/dev/null)" ] ||
      steps+=("npm -s --prefix web run typecheck" "npm -s --prefix web test")
  else
    web_skipped=1
  fi
fi

for step in "${steps[@]}"; do
  out=$($step 2>&1) || {
    reason=$(printf '%s failed:\n%s' "$step" "$(printf '%s\n' "$out" | grep -vE '^(ok|\?)\s' | tail -40)")
    jq -n --arg r "$reason" '{decision:"block", reason:$r}'
    exit 0
  }
done
if [ -n "$web_skipped" ]; then
  # A fresh worktree has no web/node_modules: say so rather than pass silently.
  jq -n '{systemMessage:"web/ changed, but web/node_modules is missing, so its typecheck and tests did not run. Run: npm --prefix web ci"}'
elif [ -n "$web_key" ]; then
  printf '%s\n' "$web_key" > "$web_stamp"
fi
exit 0
