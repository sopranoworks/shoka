#!/usr/bin/env bash
# Prove a fix with a break, and get the file back.
#
# `manifest/always-hold.md`'s standing requirement is that every fix is proved by a
# break: make the change, break the thing it protects, quote the failure raw, restore,
# quote green. The restore is the part that has gone wrong, three times, in three
# different sessions of one branch:
#
#   94755aa §9, e33c4c8 §5, 2c45ce8 §11
#
# Every one of them used `git checkout <path>` to undo a break, every one of them
# discarded the uncommitted work that was in the same file, and every one of them wrote
# in its report that the next break would be restored from a copy. The next one used
# `git checkout` again — because the procedure lived in a report and reports are not
# what a coder reads while it is holding a broken file.
#
# So it lives here. `git checkout <path>`, `git restore`, `git reset --hard` and
# `git clean` are prohibited outright (manifest/never.md); a break is undone from a copy
# whose checksum is verified.
#
# Usage:
#   scripts/dev/break-and-restore.sh <file> <break-script> <command...>
#
#     <file>          the file to break. Saved and restored; nothing else is touched.
#     <break-script>  a shell script (or an inline `sh -c` body) applied to <file>.
#                     It receives the file's path as $1. It may sed, patch, or rewrite.
#     <command...>    what to run while the break is in place. Its output is quoted
#                     raw between BEGIN/END markers, and its exit status is reported.
#
# It exits 0 when the command FAILED under the break — that is the demonstration — and
# non-zero when the command passed anyway, because a break nothing notices is the
# finding, not the success.
#
# The restore is unconditional: it runs on success, on failure, and on interrupt, and
# it verifies with `sha256sum -c` that what is on disk afterwards is byte-for-byte what
# was there before. A restore that cannot be verified is reported as UNRESTORED, loudly,
# with the copy's path, and exits 2 — never silently.
set -uo pipefail

die() { echo "break-and-restore: $*" >&2; exit 2; }

[ $# -ge 3 ] || die "usage: $0 <file> <break-script> <command...>"

FILE="$1"; shift
BREAK="$1"; shift

[ -f "$FILE" ] || die "no such file: $FILE"

# The copy goes outside the repository tree, so that a `find`, a build, a lint pass or
# an archlint walk cannot see it and so that nothing in the working tree changes except
# the file under break.
SAVE_DIR="$(mktemp -d "${TMPDIR:-/tmp}/shoka-break.XXXXXXXX")" || die "mktemp failed"
BASE="$(basename "$FILE")"
COPY="$SAVE_DIR/$BASE"
cp -p "$FILE" "$COPY" || die "could not copy $FILE"

# The manifest, written the way `sha256sum -c` reads it, against the ORIGINAL path.
( cd "$(dirname "$FILE")" && sha256sum "$BASE" ) > "$SAVE_DIR/original.sha256" \
  || die "could not checksum $FILE"

echo "--- saved: $FILE"
cat "$SAVE_DIR/original.sha256"

restored=0
restore() {
  [ "$restored" -eq 0 ] || return 0
  restored=1
  cp -p "$COPY" "$FILE"
  echo "--- restore: sha256sum -c"
  if ( cd "$(dirname "$FILE")" && sha256sum -c "$SAVE_DIR/original.sha256" ); then
    echo "--- restored: $FILE"
  else
    echo "!!! UNRESTORED: $FILE does not match its pre-break checksum." >&2
    echo "!!! The saved copy is at $COPY and is NOT deleted. Restore it by hand." >&2
    echo "!!! Do NOT use git checkout/restore/reset to recover: uncommitted work in" >&2
    echo "!!! this file would be discarded, which is the failure this script exists for." >&2
    exit 2
  fi
  rm -rf "$SAVE_DIR"
}
trap restore EXIT INT TERM

echo "--- break: $BREAK"
if [ -f "$BREAK" ]; then
  sh "$BREAK" "$FILE" || die "break script failed"
else
  sh -c "$BREAK" -- "$FILE" || die "break command failed"
fi

if cmp -s "$COPY" "$FILE"; then
  die "the break changed nothing: $FILE is byte-identical to the saved copy"
fi
echo "--- diff under break"
diff -u "$COPY" "$FILE"

echo "--- BEGIN RAW OUTPUT: $*"
"$@"
rc=$?
echo "--- END RAW OUTPUT (rc=$rc)"

restore

if [ "$rc" -eq 0 ]; then
  echo "!!! THE BREAK WAS NOT NOTICED: the command passed with $FILE broken." >&2
  exit 1
fi
echo "=== the break was noticed (rc=$rc), and $FILE is back."
