#!/bin/bash
# PostToolUse (Edit|Write): after a .go file changes, format it with gofmt and
# run go vet on its package. Claude is told when gofmt rewrote the file, since
# its copy is then out of date. A finding (a file gofmt cannot parse, a vet
# report) goes to stderr with exit 2 so Claude sees it immediately instead of
# at the next go test run.
f=$(jq -r '.tool_input.file_path // .tool_response.filePath // empty')
case "$f" in *.go) ;; *) exit 0 ;; esac
[ -f "$f" ] || exit 0
dir=$(dirname "$f")
problems=""
reformatted=""
if out=$(gofmt -l -w "$f" 2>&1); then
  [ -n "$out" ] && reformatted="gofmt reformatted $f after your edit; read it again before editing the lines you changed."
else
  problems="gofmt: $out"
fi
vet=$(cd "$dir" && go vet . 2>&1)
if [ $? -ne 0 ]; then
  problems="${problems:+$problems
}go vet ($dir):
$vet"
fi
if [ -n "$problems" ]; then
  printf '%s\n' "${reformatted:+$reformatted
}$problems" >&2
  exit 2
fi
[ -n "$reformatted" ] && jq -n --arg r "$reformatted" \
  '{hookSpecificOutput:{hookEventName:"PostToolUse",additionalContext:$r}}'
exit 0
