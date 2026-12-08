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

# Each side runs only when its sources changed relative to HEAD (or are untracked).
steps=()
if git status --porcelain -- '*.go' 'go.mod' 'go.sum' | grep -q .; then
  steps+=("go build ./..." "go vet ./..." "go test ./...")
fi
web_skipped=""
if git status --porcelain -- web/src web/index.html web/package.json web/package-lock.json \
    web/tsconfig.json web/vite.config.ts | grep -q .; then
  if [ -d web/node_modules ]; then
    steps+=("npm --prefix web run -s typecheck" "npm --prefix web test -s")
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
# A fresh worktree has no web/node_modules: say so rather than pass silently.
if [ -n "$web_skipped" ]; then
  jq -n '{systemMessage:"web/ changed, but web/node_modules is missing, so its typecheck and tests did not run. Run: npm --prefix web ci"}'
fi
exit 0
