#!/bin/bash
# PreToolUse (Edit|Write): refuse to change a migration that main already has.
# Migrations are forward-only in production (.claude/rules/store.md), so a
# schema change goes in the next-numbered file instead. "origin/main:./name"
# resolves against the file's own folder, so this holds in .claude/worktrees/.
f=$(jq -r '.tool_input.file_path // empty')
case "$f" in */internal/store/postgres/migrations/*.sql) ;; *) exit 0 ;; esac
name=${f##*/}
git -C "$(dirname "$f")" cat-file -e "origin/main:./$name" 2>/dev/null || exit 0
jq -n --arg p "$name" '{hookSpecificOutput:{hookEventName:"PreToolUse",permissionDecision:"deny",permissionDecisionReason:("\($p) is already on main, and migrations are forward-only. Put the schema change in the next-numbered migration instead.")}}'
exit 0
