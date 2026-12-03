---
title: Deprecation and Deletion (Agent Guide)
summary: Agent decision tree for retiring (frontmatter status) vs deleting (delete_file), with the confirmation and restoration rules.
status: active
tags: [agents, deletion, retirement, deprecation, shoka]
related:
  - docs/conventions/document-lifecycle.md
  - docs/contracts/mcp-v1.md
  - docs/operations/sensitive-data-removal.md
---

# Deprecation and Deletion (Agent Guide)

The agent-facing version of `docs/conventions/document-lifecycle.md`. Read that for
the full model; this is the decision procedure.

## Decision tree

When a document is no longer current:

1. **Does the content have future value** (a lesson, a rationale, a record)?
   - **Yes →** *retire it* with frontmatter, do not delete:
     - failed approach with a lesson → `status: failed`
       (`docs/conventions/failure-records.md`)
     - replaced but still explains the current design → `status: superseded`
       (set `related` to the replacement)
     - finished and inert → `status: archived`
   - **No →** it is a write-failure, accident, test artifact, or valueless scratch
     → `delete_file` is appropriate.
2. **When in doubt, retire rather than delete.** Retiring costs one frontmatter
   line; deleting costs a recovery round-trip.

Retiring is an ordinary `write_file` that edits frontmatter — nothing moves on
disk, and `delete_file` is not involved.

## Confirmation requirement for `delete_file`

Before any `delete_file` call, present the user a short summary containing:

- the file path (and namespace/project),
- its **current `etag`** (from `read_file`, or from `list_files include_summaries`
  where each summary carries the `etag`),
- a reminder that **Git history retains the content** and it can be restored.

Proceed only after the user confirms. (Deletion is a `git rm` + commit; see
`docs/contracts/mcp-v1.md` § 4.8.)

## Restoration and rollback

Two tools recover content, and they are **not** interchangeable — pick by what
you are doing. Neither rewrites history: both write a plain new commit forward,
so the deletion/intervening commits all remain.

### `revive_file` — recover a file someone deleted

The purpose-built path for an accidental `delete_file`. Admin-only.

1. `list_deleted(project_name=…)` — the currently-deleted files, each with the
   commit that deleted it.
2. `revive_file(project_name=…, path=…)` — re-creates the file from the content
   **just before** its deletion (the parent of the deletion commit) as a new
   commit, and drops it from the deleted list. You do **not** supply a version;
   `from_commit` only *overrides* which deletion commit to use.

Use this when you know a file was deleted and want it back as it last was.

### `restore_file_at_version` — roll a file back to a known commit

When you know the exact commit whose content you want — whether the file is live
(rolling back a bad edit) or deleted (restoring a specific older version, which
un-deletes it). Write-level, not admin.

1. `get_history(project_name=…, path=…)` — find the commit you want.
2. `restore_file_at_version(project_name=…, path=…, commit_hash=<that commit>)` —
   reads that commit's content and writes it forward as a new commit. It is
   **idempotent**: if the file's current content already equals that version,
   nothing is written, **no commit is created**, and the answer is
   `unchanged PATH: already matches HASH12` (a normal restore answers
   `restored PATH to HASH12`). `commit_hash` is a full hash or a unique prefix of at
   least 12 characters.

The manual equivalent — `read_file_at_version` then `write_file` — still works if
you want to inspect the content before restoring.

### Which one

- *"Someone deleted this, bring it back"* → **`revive_file`** (or
  `restore_file_at_version` with the exact commit, if you know it).
- *"This live file regressed, roll it back to <commit>"* →
  **`restore_file_at_version`**.

Full per-tool detail: `docs/contracts/mcp-v1.md` § 4.19
(`restore_file_at_version`), § 4.20 (`revive_file`), § 4.21 (`list_deleted`).

## Prohibition

Agents must **not** attempt history-rewriting operations (`git filter-repo`,
`git filter-branch`, force-push, etc.) through `bash` or any other channel.
Removing data from *history* is an operator procedure — see
`docs/operations/sensitive-data-removal.md`. `delete_file` only removes a file
from the current tree; it never rewrites history.

## Sources

- `docs/conventions/document-lifecycle.md` (retire-vs-delete criteria, recovery).
- `docs/contracts/mcp-v1.md` § 4.8 (`delete_file` = `git rm` + commit), § 4.6
  (`read_file_at_version`), § 4.19 (`restore_file_at_version`), § 4.20
  (`revive_file`), § 4.21 (`list_deleted`), § 7 (history preserved).
- `docs/operations/sensitive-data-removal.md` (operator-only history rewriting).
