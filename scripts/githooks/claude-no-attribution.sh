#!/bin/bash
# Claude Code PreToolUse hook (matcher: Bash): no agent attribution reaches a commit.
#
# Installed at ~/.claude/hooks/no-attribution.sh by scripts/githooks/install.sh and named in the
# user-level settings.json. THE CONTRACT, from the running version's documentation
# (https://code.claude.com/docs/en/hooks.md): the tool call arrives as JSON on stdin
# (tool_name, tool_input.command, cwd); exit 2 blocks the call and stderr is what the agent sees;
# exit 0 lets it through. This hook blocks with exit 2.
#
# IT HAS NO MESSAGE PATTERNS OF ITS OWN (the operator's global commit-msg hook is the judge). It does three things:
#   1. refuses the ways round the git hook: --no-verify and -n on a commit, -c core.hooksPath=,
#      --config-env=core.hooksPath, a write to core.hooksPath, GIT_CONFIG* / GIT_EXEC_PATH in the
#      environment;
#   2. extracts the message a git command would record (-m, -F <file>, a heredoc, -C <commit>),
#      for commit, commit-tree, merge, tag, notes, and a rebase --exec command;
#   3. hands that message to the commit-msg hook git itself will run (the hooks directory
#      `git rev-parse --git-path hooks` names: the global one, ~/.config/git/hooks, activated by
#      core.hooksPath in ~/.gitconfig) and blocks on its refusal. A repository whose hooks directory
#      has no commit-msg is blocked and told so.
# jq, awk, sh and grep only. The command is parsed by ~/.claude/hooks/lib/cmdparse.awk, which
# tells a word that names a program from a word that carries text.
#
# WHAT IT CANNOT SEE, stated so it is not mistaken for complete: a message built by a script it
# cannot read (a substitution other than a heredoc, a variable), a commit made by a program that
# is not `git`, and a hook that is deleted or made non-executable by a command it does not parse.

. "$HOME/.claude/hooks/lib/hooklib.sh"

block() {
	printf 'BLOCKED by no-attribution.sh: %s\n' "$1" >&2
	exit 2
}

hook_init
[ "${HOOK_PARSE_RC:-1}" -eq 0 ] || block "this command could not be parsed into the segments the shell would run, so nothing has decided what it does; rewrite it as separate, simpler Bash calls"

# 1. the environment that skips the hook
if printf '%s' "$HOOK_CMD" | grep -Eq '(^|[^A-Za-z0-9_])GIT_(CONFIG[A-Z0-9_]*|EXEC_PATH|TEMPLATE_DIR)='; then
	block "the command sets a GIT_* variable (GIT_CONFIG*, GIT_EXEC_PATH, GIT_TEMPLATE_DIR) that can disable the commit-msg hook"
fi

TMP=$(mktemp -d "${TMPDIR:-/tmp}/no-attribution.XXXXXX") || exit 0
trap 'rm -rf "$TMP"' EXIT

# heredoc bodies of the whole command, one file: cmdparse drops them, and the message of a
# `git commit -F - <<EOF` or `-m "$(cat <<EOF ...)"` is in one.
printf '%s\n' "$HOOK_CMD" | awk '
	function strip(s) { gsub(/^[ \t]+/, "", s); return s }
	{
		if (delim != "") {
			line = $0
			if (dash) line = strip(line)
			if (line == delim) { delim = ""; next }
			print
			next
		}
		if (match($0, /<<-?[ \t]*["'\'']?[A-Za-z_][A-Za-z0-9_]*["'\'']?/)) {
			tok = substr($0, RSTART, RLENGTH)
			dash = (tok ~ /^<<-/)
			sub(/^<<-?[ \t]*["'\'']?/, "", tok); sub(/["'\'']?$/, "", tok)
			delim = tok
		}
	}' >"$TMP/heredocs"

# check_message <message file> <git dir to ask for the hooks directory>
judge() {
	local msgfile=$1 dir=$2 hp out
	hp=$(git -C "${dir:-.}" rev-parse --git-path hooks 2>/dev/null) || return 0 # not a repository: git will say so
	case "$hp" in /*) ;; *) hp="${dir:-.}/$hp" ;; esac
	[ -f "$hp/commit-msg" ] || block "the repository has no commit-msg hook ($hp/commit-msg is missing); install scripts/githooks (scripts/githooks/install.sh) before committing"
	out=$(sh "$hp/commit-msg" "$msgfile" 2>&1) || block "$out
(judged by $hp/commit-msg, the file git itself runs)"
}

# check_command <command string>: the whole decision for one command line (recursive for rebase --exec)
check_command() {
	local cmd=$1 segs line ctx rest w j n k a dir msgcount=0 unreadable=0 heredoc=0 sub nextval
	segs=$(printf '%s' "$cmd" | awk -f "$HOOKDIR/lib/cmdparse.awk" 2>/dev/null) || block "could not parse a nested command"
	# One record per segment. A word with a newline in it (a multi-line -m message) continues on
	# the following lines, which carry no context column: join them back onto their record.
	recs=$(printf '%s\n' "$segs" | awk '
		/^(@ITEM|[a-z][a-z,]*)\t/ { if (rec != "") printf "%s\0", rec; rec = $0; next }
		{ rec = rec "\n" $0 }
		END { if (rec != "") printf "%s\0", rec }' | tr '\0' '\001')
	while IFS= read -r -d $'\001' line; do
		[ -n "$line" ] || continue
		ctx=${line%%$'\t'*}
		[ "$ctx" = "@ITEM" ] && continue
		rest=${line#*$'\t'}
		IFS=$'\t' read -r -d '' -a w <<<"$rest"
		n=${#w[@]}
		w[$((n - 1))]=${w[$((n - 1))]%$'\n'}
		[ "${#w[@]}" -gt 0 ] || continue
		[ "${w[0]##*/}" = "git" ] || continue
		n=${#w[@]}

		# global options: -C <dir>, -c core.hooksPath=..., --config-env=core.hooksPath=...
		dir=$HOOK_CWD
		j=1
		while [ "$j" -lt "$n" ]; do
			a=${w[$j]}
			case "$a" in
			-C) dir=${w[$((j + 1))]}; case "$dir" in /*) ;; *) dir="$HOOK_CWD/$dir" ;; esac; j=$((j + 2)); continue ;;
			-c)
				case "$(printf '%s' "${w[$((j + 1))]}" | tr 'A-Z' 'a-z')" in core.hookspath*) block "git -c core.hooksPath= overrides the hooks directory" ;; esac
				j=$((j + 2)); continue ;;
			-c?*) case "$(printf '%s' "${a#-c}" | tr 'A-Z' 'a-z')" in core.hookspath*) block "git $a overrides the hooks directory" ;; esac ;;
			--config-env=*) case "$(printf '%s' "${a#--config-env=}" | tr 'A-Z' 'a-z')" in core.hookspath*) block "git $a overrides the hooks directory" ;; esac ;;
			--config-env) case "$(printf '%s' "${w[$((j + 1))]}" | tr 'A-Z' 'a-z')" in core.hookspath*) block "git --config-env core.hooksPath overrides the hooks directory" ;; esac
				j=$((j + 2)); continue ;;
			--git-dir | --work-tree | --namespace | --exec-path | --super-prefix) j=$((j + 2)); continue ;;
			-*) j=$((j + 1)); continue ;;
			*) break ;;
			esac
			j=$((j + 1))
		done
		[ "$j" -lt "$n" ] || continue
		sub=${w[$j]}

		case "$sub" in
		config)
			# a write to core.hooksPath: the key with a value after it, or an --unset
			hp_at=-1 read_only=0 unset=0
			for ((k = j + 1; k < n; k++)); do
				case "$(printf '%s' "${w[$k]}" | tr 'A-Z' 'a-z')" in
				core.hookspath) hp_at=$k ;;
				--get | --get-all | --get-regexp | --list | -l | --show-origin) read_only=1 ;;
				--unset | --unset-all | --replace-all | --add) unset=1 ;;
				esac
			done
			if [ "$hp_at" -ge 0 ] && [ "$read_only" -eq 0 ] && { [ "$hp_at" -lt $((n - 1)) ] || [ "$unset" -eq 1 ]; }; then
				# The one write that cannot stop the hook from running: removing a repository's OWN
				# setting (--unset, not --global/--system/--file) while the global one names a hooks
				# directory that holds a commit-msg, because git then falls back to it.
				gh=$(git config --global --get core.hooksPath 2>/dev/null)
				case "${w[*]}" in
				*--unset*)
					case "${w[*]}" in
					*--global* | *--system* | *--file* | *" -f "*) ;;
					*) [ -n "$gh" ] && [ -f "${gh/#\~/$HOME}/commit-msg" ] && continue ;;
					esac
					;;
				esac
				block "git config writes core.hooksPath; the hooks directory is not changed from a session"
			fi
			continue ;;
		commit | merge | am | cherry-pick | revert | rebase)
			for ((k = j + 1; k < n; k++)); do
				a=${w[$k]}
				[ "$a" = "--no-verify" ] && block "git $sub --no-verify skips the commit-msg hook; it is not used"
				if [ "$sub" = "commit" ]; then
					case "$a" in --*) ;; -?*) case "${a#-}" in *n*) block "git commit $a: -n is --no-verify, which skips the commit-msg hook" ;; esac ;; esac
				fi
			done ;;
		esac

		case "$sub" in commit | commit-tree | merge | tag | notes | rebase) ;; *) continue ;; esac

		: >"$TMP/msg"
		for ((k = j + 1; k < n; k++)); do
			a=${w[$k]}
			nextval=${w[$((k + 1))]-}
			case "$a" in
			-m | --message) printf '%s\n\n' "$nextval" >>"$TMP/msg"; msgcount=$((msgcount + 1)); k=$((k + 1)); case "$nextval" in *'$(_)'*) unreadable=1 ;; esac ;;
			--message=*) printf '%s\n\n' "${a#--message=}" >>"$TMP/msg"; msgcount=$((msgcount + 1)) ;;
			-m?*) case "$a" in --*) ;; *) printf '%s\n\n' "${a#-m}" >>"$TMP/msg"; msgcount=$((msgcount + 1)) ;; esac ;;
			-F | --file) k=$((k + 1)); heredoc=1
				if [ "$nextval" = "-" ] || [ "$nextval" = "/dev/stdin" ]; then :; else
					f=$nextval; case "$f" in /*) ;; *) f="$dir/$f" ;; esac
					[ -r "$f" ] && { cat "$f" >>"$TMP/msg"; printf '\n\n' >>"$TMP/msg"; msgcount=$((msgcount + 1)); } || block "the message file $f cannot be read, so it cannot be checked"
				fi ;;
			--file=*) f=${a#--file=}; case "$f" in /*) ;; *) f="$dir/$f" ;; esac
				[ -r "$f" ] && { cat "$f" >>"$TMP/msg"; printf '\n\n' >>"$TMP/msg"; msgcount=$((msgcount + 1)); } || block "the message file $f cannot be read, so it cannot be checked" ;;
			-C | --reuse-message | -c | --reedit-message) k=$((k + 1))
				git -C "$dir" log -1 --format=%B "$nextval" >>"$TMP/msg" 2>/dev/null; printf '\n\n' >>"$TMP/msg"; msgcount=$((msgcount + 1)) ;;
			--exec | -x) k=$((k + 1)); check_command "$nextval" ;;
			--exec=*) check_command "${a#--exec=}" ;;
			-[a-zA-Z]*m)
				# a cluster ending in m (-am) takes the next word as the message
				case "$a" in --*) ;; *) printf '%s\n\n' "$nextval" >>"$TMP/msg"; msgcount=$((msgcount + 1)); k=$((k + 1)); case "$nextval" in *'$(_)'*) unreadable=1 ;; esac ;; esac ;;
			esac
		done
		# heredoc bodies: where the message comes from a heredoc (-F -, or a substitution in -m)
		if [ "$heredoc" -eq 1 ] || [ "$unreadable" -eq 1 ]; then
			if [ -s "$TMP/heredocs" ]; then cat "$TMP/heredocs" >>"$TMP/msg"; msgcount=$((msgcount + 1)); unreadable=0
			elif [ "$unreadable" -eq 1 ]; then block "the commit message is built by a substitution this hook cannot read; give it with -m '<text>', -F <file> or a heredoc"
			fi
		fi
		[ "$msgcount" -gt 0 ] && judge "$TMP/msg" "$dir"
	done <<<"$recs"
}

check_command "$HOOK_CMD"
exit 0
