#!/bin/bash
# PreToolUse (Edit|Write): refuse to change a migration that main already has.
# Migrations are forward-only in production (.claude/rules/store.md), so a
# schema change goes in the next-numbered file instead. The repo is resolved
# from the file's own folder, so this holds in .claude/worktrees/ too.
f=$(jq -r '.tool_input.file_path // empty')
case "$f" in */internal/store/postgres/migrations/*.sql) ;; *) exit 0 ;; esac
root=$(git -C "$(dirname "$f")" rev-parse --show-toplevel 2>/dev/null) || exit 0
rel=${f#"$root"/}
git -C "$root" cat-file -e "origin/main:$rel" 2>/dev/null || exit 0
jq -n --arg p "$rel" '{hookSpecificOutput:{hookEventName:"PreToolUse",permissionDecision:"deny",permissionDecisionReason:("\($p) is already on main, and migrations are forward-only. Put the schema change in the next-numbered migration instead.")}}'
exit 0
