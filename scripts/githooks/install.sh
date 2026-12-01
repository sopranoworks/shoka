#!/bin/sh
# Put the commit-message guard's two shell pieces where they are used. Idempotent.
#
# The JUDGE is not here: it is the operator's global commit-msg hook (~/.config/git/hooks/commit-msg,
# activated for every repository by core.hooksPath in ~/.gitconfig). These two only stop it being
# skipped and hand it the message early:
#   ~/.local/bin/git                     the wrapper that refuses --no-verify, -n and -c core.hooksPath=
#                                        (first on the coder's PATH)
#   ~/.claude/hooks/no-attribution.sh    the Claude Code PreToolUse hook on Bash; ~/.claude/settings.json
#                                        names it (docs/OPERATIONS.md, "Commit hygiene")
set -eu
here=$(cd "$(dirname "$0")" && pwd)
mkdir -p "$HOME/.local/bin" "$HOME/.claude/hooks"
install -m 755 "$here/git-wrapper" "$HOME/.local/bin/git"
install -m 755 "$here/claude-no-attribution.sh" "$HOME/.claude/hooks/no-attribution.sh"
hp=$(git config --global --get core.hooksPath || true)
[ -n "$hp" ] && [ -f "$hp/commit-msg" ] || echo "WARNING: no global commit-msg hook (core.hooksPath in ~/.gitconfig); the guard has no judge" >&2
echo "installed: ~/.local/bin/git, ~/.claude/hooks/no-attribution.sh"
