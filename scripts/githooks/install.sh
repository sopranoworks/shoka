#!/bin/sh
# Activate the commit-message guard on this machine. Idempotent. Run from anywhere in the repository.
#
#   git config core.hooksPath scripts/githooks   this repository runs the tracked commit-msg
#   ~/.config/git/hooks/commit-msg               the same file, for the repositories that use the
#                                                global hooks directory (core.hooksPath in ~/.gitconfig)
#   ~/.local/bin/git                             the wrapper that refuses --no-verify, -n and
#                                                -c core.hooksPath= (first on the coder's PATH)
#   ~/.claude/hooks/no-attribution.sh            the Claude Code PreToolUse hook; ~/.claude/settings.json
#                                                names it (see docs/OPERATIONS.md, "Commit hygiene")
set -eu
here=$(cd "$(dirname "$0")" && pwd)
root=$(git -C "$here" rev-parse --show-toplevel)
git -C "$root" config core.hooksPath scripts/githooks
mkdir -p "$HOME/.config/git/hooks" "$HOME/.local/bin" "$HOME/.claude/hooks"
install -m 755 "$here/commit-msg" "$HOME/.config/git/hooks/commit-msg"
install -m 755 "$here/git-wrapper" "$HOME/.local/bin/git"
install -m 755 "$here/claude-no-attribution.sh" "$HOME/.claude/hooks/no-attribution.sh"
echo "installed: core.hooksPath=scripts/githooks; ~/.config/git/hooks/commit-msg; ~/.local/bin/git; ~/.claude/hooks/no-attribution.sh"
