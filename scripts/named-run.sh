#!/usr/bin/env bash
#
# named-run.sh — run a list of named tests and fail if any name selected nothing.
#
# WHY THIS EXISTS
#
#   `go test -run <pattern>` exits 0 when the pattern matches no test. A gate that
#   reports "named assertions, run explicitly, rc=0" is therefore satisfied by a
#   misspelled name: the assertion never runs and nothing says so. That happened on
#   this branch — TestOnePlaceConvertsAByteOffsetToALine was carried in two reports'
#   -run lists after the test had been renamed to TestNoPlaceConvertsAByteOffsetToALine,
#   and both gates passed without it.
#
#   This wrapper does not trust the exit code. It requires, for EVERY name it was
#   asked to run, an observed top-level "--- PASS:" line naming that test. A name that
#   matches nothing produces no such line and fails the run, by name, loudly.
#
# WHY IT CANNOT PASS VACUOUSLY
#
#   - An empty name list is an error (exit 2), not a trivially satisfied run.
#   - Every name must look like a Go test identifier; a regex or an alternation
#     (`A|B`, `.*`, a bare prefix with metacharacters) is refused, so the list cannot
#     be widened into something that always matches.
#   - The pattern is anchored `^(...)$`, so each name selects itself and nothing else;
#     a name that is a prefix of another test cannot be satisfied by that other test.
#   - Success requires an accounted-for result per requested name. Go's exit code,
#     "ok" lines and "no tests to run" warnings are not consulted for that decision.
#   - `--selftest` proves the detector still detects: it runs this script against a
#     fixture package with a real name, a misspelled name, a skipping name and an
#     empty list, and fails unless each behaves as specified.
#
# USAGE
#
#   scripts/named-run.sh [-a] [-t TIMEOUT] NAMES PKG [PKG...]
#   scripts/named-run.sh --selftest
#
#     NAMES  a file with one test name per line (# comments and blank lines allowed),
#            or "-" to read that list from stdin.
#     PKG    one or more Go package patterns, e.g. ./internal/storage/
#     -a     accept a SKIP as an accounted-for result (default: only PASS counts).
#     -t     value for go test -timeout (default 600s).
#
#   Run from the module root whose packages are named. For the pkg/ module, cd pkg first.
#
# HOW A REPORT SHOULD INVOKE IT
#
#   printf '%s\n' TestNoEmbeddingPathAppliesNoVectorRule \
#                 TestNoPlaceConvertsAByteOffsetToALine  > /tmp/names.txt
#   scripts/named-run.sh /tmp/names.txt ./internal/storage/ ./internal/storage/ranking/
#   echo "rc=$?"
#
#   One list, one invocation, one rc — and the rc now means the assertions ran.

set -uo pipefail

allow_skip=0
timeout=600s

die() { printf 'named-run: %s\n' "$*" >&2; exit 2; }

selftest() {
	local self here fixture tmp rc out
	here="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
	self="$here/scripts/named-run.sh"
	fixture=./internal/gatecheck/
	tmp="$(mktemp -d)"
	trap 'rm -rf "$tmp"' RETURN
	local failures=0

	check() { # check <description> <expected-rc> <names...>
		local desc="$1" want="$2"; shift 2
		printf '%s\n' "$@" > "$tmp/names"
		out="$(cd "$here" && env ${fixture_env:-} "$self" ${extra:-} "$tmp/names" "$fixture" 2>&1)"; rc=$?
		if [ "$rc" -eq "$want" ]; then
			printf '  ok    %-58s rc=%d\n' "$desc" "$rc"
		else
			printf '  FAIL  %-58s rc=%d (want %d)\n%s\n' "$desc" "$rc" "$want" "$out"
			failures=$((failures + 1))
		fi
	}

	echo "named-run selftest (fixture: $fixture)"
	extra=""
	check "a real name passes"                          0 TestGateCheckFixturePasses
	check "a name that matches nothing FAILS"           1 TestGateCheckFixtureMispelled
	check "a real name beside a missing one FAILS"      1 TestGateCheckFixturePasses TestGateCheckFixtureMispelled
	check "a skipping test is not a green assertion"    1 TestGateCheckFixtureSkips
	extra="-a"
	check "...unless -a is given"                       0 TestGateCheckFixtureSkips
	extra=""
	fixture_env="GATECHECK_FIXTURE_FAIL=1"
	check "a failing test FAILS"                        1 TestGateCheckFixtureFails
	fixture_env=""

	# An empty list, and a list that is a regex rather than a name, are usage errors.
	: > "$tmp/names"
	out="$(cd "$here" && "$self" "$tmp/names" "$fixture" 2>&1)"; rc=$?
	if [ "$rc" -eq 2 ]; then printf '  ok    %-58s rc=2\n' "an empty name list is an error"
	else printf '  FAIL  %-58s rc=%d (want 2)\n' "an empty name list is an error" "$rc"; failures=$((failures + 1)); fi

	printf 'TestGateCheckFixture.*\n' > "$tmp/names"
	out="$(cd "$here" && "$self" "$tmp/names" "$fixture" 2>&1)"; rc=$?
	if [ "$rc" -eq 2 ]; then printf '  ok    %-58s rc=2\n' "a regex instead of a name is an error"
	else printf '  FAIL  %-58s rc=%d (want 2)\n' "a regex instead of a name is an error" "$rc"; failures=$((failures + 1)); fi

	if [ "$failures" -eq 0 ]; then
		echo "selftest: PASS — the checker fails on a name that does not exist"
		return 0
	fi
	echo "selftest: FAIL ($failures)"
	return 1
}

case "${1:-}" in
	--selftest) selftest; exit $? ;;
	-h|--help) sed -n '2,60p' "${BASH_SOURCE[0]}"; exit 0 ;;
esac

while [ $# -gt 0 ]; do
	case "$1" in
		-a|--allow-skip) allow_skip=1; shift ;;
		-t|--timeout) timeout="${2:-}"; [ -n "$timeout" ] || die "-t needs a value"; shift 2 ;;
		--) shift; break ;;
		-*) die "unknown option $1" ;;
		*) break ;;
	esac
done

[ $# -ge 2 ] || die "usage: named-run.sh [-a] [-t TIMEOUT] NAMES PKG [PKG...]"

names_src="$1"; shift
if [ "$names_src" = "-" ]; then
	raw="$(cat)"
else
	[ -f "$names_src" ] || die "no such names file: $names_src"
	raw="$(cat "$names_src")"
fi

names=()
while IFS= read -r line; do
	line="${line%%#*}"
	line="$(printf '%s' "$line" | tr -d '[:space:]')"
	[ -n "$line" ] || continue
	case "$line" in
		Test*) ;;
		*) die "not a Go test name: $line" ;;
	esac
	# Refuse anything that is a pattern rather than an identifier: the point of this
	# wrapper is that each name is checked individually.
	if printf '%s' "$line" | grep -qE '[^A-Za-z0-9_]'; then
		die "not an identifier (regex metacharacters are refused): $line"
	fi
	names+=("$line")
done <<< "$raw"

[ "${#names[@]}" -gt 0 ] || die "the name list is empty — nothing would be checked"

# Deduplicate while preserving order.
uniq_names=()
for n in "${names[@]}"; do
	dup=0
	for u in "${uniq_names[@]:-}"; do [ "$u" = "$n" ] && dup=1 && break; done
	[ "$dup" -eq 0 ] && uniq_names+=("$n")
done
names=("${uniq_names[@]}")

pattern="^($(IFS='|'; printf '%s' "${names[*]}"))$"

out="$(go test -count=1 -timeout "$timeout" -run "$pattern" -v "$@" 2>&1)"
go_rc=$?
printf '%s\n' "$out"

echo
echo "named-run: accounting ${#names[@]} name(s) against the observed results"

status_of() { # status_of <name> -> PASS|FAIL|SKIP|NONE
	local n="$1"
	# Top-level results only: subtest lines are indented.
	if printf '%s\n' "$out" | grep -qE "^--- PASS: ${n}( |\$)"; then echo PASS; return; fi
	if printf '%s\n' "$out" | grep -qE "^--- FAIL: ${n}( |\$)"; then echo FAIL; return; fi
	if printf '%s\n' "$out" | grep -qE "^--- SKIP: ${n}( |\$)"; then echo SKIP; return; fi
	echo NONE
}

bad=0
for n in "${names[@]}"; do
	st="$(status_of "$n")"
	case "$st" in
		PASS) printf '  PASS            %s\n' "$n" ;;
		SKIP)
			if [ "$allow_skip" -eq 1 ]; then
				printf '  SKIP (allowed)  %s\n' "$n"
			else
				printf '  SKIP            %s  <- selected but skipped: not a green assertion\n' "$n"
				bad=$((bad + 1))
			fi ;;
		FAIL) printf '  FAIL            %s\n' "$n"; bad=$((bad + 1)) ;;
		NONE) printf '  MATCHED NOTHING %s  <- no test of this name ran (renamed? misspelled? wrong package?)\n' "$n"; bad=$((bad + 1)) ;;
	esac
done

if [ "$bad" -ne 0 ]; then
	echo "named-run: FAIL — $bad of ${#names[@]} name(s) unaccounted for (go test rc was $go_rc)"
	exit 1
fi
if [ "$go_rc" -ne 0 ]; then
	echo "named-run: FAIL — every name passed but go test exited $go_rc (a package-level failure)"
	exit 1
fi
echo "named-run: OK — all ${#names[@]} name(s) ran and passed"
exit 0
