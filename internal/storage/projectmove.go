package storage

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/sopranoworks/shoka/internal/notify"
	"github.com/sopranoworks/shoka/internal/storage/nsregistry"
)

// Project move between namespaces (B-28). A move is a SPECIAL op: it holds the project's
// name in both namespaces (lockNames), fences the source against in-flight writes (the
// part-1 lease fence + the moving-set), and journals its intent so an interruption is
// AUTOMATICALLY resumed or rolled back at startup — a manual move never also needs manual
// health recovery. The sibling .db's are namespace-informational only (the
// investigation: VerifyInvariant is path-relative), so the artefacts RELOCATE AS-IS
// via os.Rename — no rebuild; git history travels with the self-contained project dir; both
// namespaces are under base_dir (same fs ⇒ atomic rename).

// Op-journal phases (the journal also records the op + old/new ns/proj). Recovery is driven
// primarily by ON-DISK reality (where the dir actually is); the phase is a logged hint.
const (
	movePhaseStarted  = "started"   // journal written; the dir rename has not completed
	movePhaseDirMoved = "dir_moved" // the dir rename completed; the registry/grant swap may not have
)

// Op-journal op kinds (B-28 ns/proj rename generalised the move-journal into one op-journal).
// A legacy move-journal decodes with Op=="" — recovery treats that as opMove.
const (
	opMove            = "move"
	opRenameProject   = "rename_project"
	opRenameNamespace = "rename_namespace"
)

func (s *FSGitStorage) markMoving(namespace, projectName string) {
	s.movingMu.Lock()
	s.moving[projectKey(namespace, projectName)] = true
	s.movingMu.Unlock()
}

func (s *FSGitStorage) unmarkMoving(namespace, projectName string) {
	s.movingMu.Lock()
	delete(s.moving, projectKey(namespace, projectName))
	s.movingMu.Unlock()
}

func (s *FSGitStorage) isMoving(namespace, projectName string) bool {
	s.movingMu.Lock()
	defer s.movingMu.Unlock()
	return s.moving[projectKey(namespace, projectName)]
}

// MoveProject relocates an entire project from oldNs to newNs (B-28 project move). It is a
// special, serialized, journaled op (see the package doc). GitHub-transfer rules: the target
// namespace must pre-exist and be managed; it refuses if the target already has a project of
// that name (no silent overwrite), and refuses a same-namespace / self move. The project
// name is preserved (a move is not a rename). super-user-gated at the call sites.
func (s *FSGitStorage) MoveProject(ctx context.Context, oldNs, projectName, newNs string) error {
	if oldNs == "" {
		oldNs = DefaultNamespace
	}
	if newNs == "" {
		newNs = DefaultNamespace
	}
	oldDir, err := s.getProjectPath(oldNs, projectName) // validates names
	if err != nil {
		return err
	}
	newDir, err := s.getProjectPath(newNs, projectName)
	if err != nil {
		return err
	}
	if oldNs == newNs {
		return fmt.Errorf("cannot move project %s/%s onto the same namespace", oldNs, projectName)
	}
	// What is there is decided and acted on holding the project's name in both namespaces.
	unlock, err := s.lockForChange(aProject(oldNs, projectName), aProject(newNs, projectName))
	if err != nil {
		return fmt.Errorf("cannot move project %s/%s: %w", oldNs, projectName, err)
	}
	defer unlock()
	if !hasGitRepo(oldDir) {
		return ErrProjectNotFound
	}
	// GitHub-transfer rules: target namespace must pre-exist + be managed; no overwrite.
	if s.nsReg != nil {
		if _, found, gerr := s.nsReg.Get(newNs); gerr != nil {
			return fmt.Errorf("move: read target namespace: %w", gerr)
		} else if !found {
			return fmt.Errorf("target namespace %q does not exist (create it first)", newNs)
		}
		if has, herr := s.nsReg.HasProject(newNs, projectName); herr != nil {
			return fmt.Errorf("move: collision check: %w", herr)
		} else if has {
			return fmt.Errorf("a project named %q already exists in namespace %q", projectName, newNs)
		}
	}
	// Belt-and-suspenders: the target dir must not already exist on disk.
	if _, statErr := os.Stat(newDir); statErr == nil {
		return fmt.Errorf("a directory for %s/%s already exists on disk", newNs, projectName)
	}

	// Fence the source.
	if s.projectHasActiveLease(oldDir) {
		return fmt.Errorf("cannot move project %s/%s: a write is in progress", oldNs, projectName)
	}
	s.decided("move_project", oldNs+"/"+projectName)
	if err := s.markUnwritten(oldNs, projectName); err != nil {
		return fmt.Errorf("cannot move project %s/%s: %w", oldNs, projectName, err)
	}
	defer s.unmarkMoving(oldNs, projectName)
	s.markMoving(newNs, projectName)
	defer s.unmarkMoving(newNs, projectName)
	if err := s.settle(oldNs, projectName); err != nil {
		return fmt.Errorf("cannot move project %s/%s: %w", oldNs, projectName, err)
	}

	// Journal the intent so an interruption is auto-recovered at startup.
	journal, err := s.beginChange(nsregistry.OpJournal{
		Op: opMove, OldNamespace: oldNs, OldProject: projectName,
		NewNamespace: newNs, NewProject: projectName, Project: projectName, Phase: movePhaseStarted,
	}, projectIdentityPath(oldDir))
	if err != nil {
		return fmt.Errorf("cannot move project %s/%s: %w", oldNs, projectName, err)
	}
	s.step("change.journaled", oldNs, projectName, projectName)

	// Evict the in-memory handles so the .db siblings can be renamed with no open handle.
	s.evictProjectHandles(oldNs, projectName)

	// The atomic pivot: rename the project dir (git history travels). On failure nothing
	// has moved — clear the journal and abort.
	if rerr := os.Rename(oldDir, newDir); rerr != nil {
		s.clearOpJournal(journal)
		return fmt.Errorf("move: rename project dir %s/%s → %s/%s: %w", oldNs, projectName, newNs, projectName, rerr)
	}
	journal.Phase = movePhaseDirMoved
	s.setOpJournal(journal)

	// Complete the (idempotent) remainder: relocate the .db siblings, swap the registry,
	// rewrite grants, emit the event. On failure the journal stays so StartupInit finishes
	// it forward automatically.
	if cerr := s.completeMoveAfterRename(ctx, oldNs, projectName, newNs); cerr != nil {
		return fmt.Errorf("move: complete %s/%s → %s/%s: %w", oldNs, projectName, newNs, projectName, cerr)
	}
	// The .vector.db traveled intact; transfer its readiness to the new key so hybrid
	// is immediately full there (no needless "still building" degrade) and drop the
	// stale old-key entry (fix-index-delete-race §2).
	s.transferVectorReady(oldNs, projectName, newNs, projectName)
	s.clearOpJournal(journal)
	return nil
}

// completeMoveAfterRename runs the post-dir-rename steps, all IDEMPOTENT so they can be
// re-run by the startup recovery: relocate the catalog/index siblings, swap the registry
// (one atomic tx), grant cascade-REWRITE, emit project_moved. The catalog/index are
// disposable derivatives, so a failed sibling rename falls back to remove-old + lazy
// rebuild at the new location.
func (s *FSGitStorage) completeMoveAfterRename(ctx context.Context, oldNs, projectName, newNs string) error {
	// Relocate every derivative sibling DB (catalog, index, deleted-log) via the single
	// siblingDBPaths source of truth — the old and new slices are parallel (same order), so
	// a newly-added sibling travels with the move without editing this site.
	oldSibs := s.siblingDBPaths(oldNs, projectName)
	newSibs := s.siblingDBPaths(newNs, projectName)
	for i := range oldSibs {
		s.relocateSiblingDB(oldSibs[i], newSibs[i])
	}

	if s.nsReg != nil {
		if err := s.nsReg.MoveProject(oldNs, projectName, newNs); err != nil {
			return fmt.Errorf("registry move: %w", err)
		}
	}
	if s.scopeCleaner != nil {
		if err := s.scopeCleaner.RewriteProject(oldNs, projectName, newNs, projectName); err != nil {
			return fmt.Errorf("grant rewrite: %w", err)
		}
	}

	// project_moved change event (decision 6) + a notify so /ws/ui clients refetch. The
	// new in-memory handles open lazily at the new key on next access.
	s.notify.NotifyFrom(notify.SenderFrom(ctx), "project.move", newNs+"/"+projectName, "")
	s.emit(ChangeEvent{
		Event:        "project_moved",
		Namespace:    newNs,
		Project:      projectName,
		OldNamespace: oldNs,
		OldProject:   projectName,
		Timestamp:    time.Now(),
	})
	return nil
}

// relocateSiblingDB renames a sibling .db from old→new. The .db's are disposable
// derivatives, so on any rename failure the stale old file is removed and a fresh one is
// rebuilt lazily at the new location (catalogFor/indexFor on next access, plus the repair
// sweep) — never a hard failure. A missing source is a no-op.
func (s *FSGitStorage) relocateSiblingDB(oldPath, newPath string) {
	if _, err := os.Stat(oldPath); err != nil {
		return // nothing to relocate
	}
	if rerr := os.Rename(oldPath, newPath); rerr != nil {
		s.log().Warn("move: sibling db relocate failed; removing stale source for lazy rebuild",
			"old", oldPath, "new", newPath, "err", rerr)
		if remErr := os.Remove(oldPath); remErr != nil && !os.IsNotExist(remErr) {
			s.log().Warn("move: stale sibling db remove failed", "path", oldPath, "err", remErr)
		}
	}
}

// --- op journal helpers (best-effort; failures are logged, never fatal) ---

func (s *FSGitStorage) setOpJournal(j nsregistry.OpJournal) {
	if s.nsReg == nil {
		return
	}
	if err := s.nsReg.SetOpJournal(j); err != nil {
		s.log().Warn("op: write journal failed", "err", err)
	}
}

func (s *FSGitStorage) clearOpJournal(j nsregistry.OpJournal) {
	if s.nsReg == nil {
		return
	}
	if err := s.nsReg.ClearOpJournal(j); err != nil {
		s.log().Warn("op: clear journal failed", "err", err)
	}
}

// recoverInterruptedOp is called at StartupInit BEFORE discovery/rescue: if a SPECIAL op
// (move / rename_project / rename_namespace) was in progress (a journal entry survives), it
// AUTOMATICALLY resumes or rolls back to a consistent state with NO operator action. Recovery
// is driven by ON-DISK reality (where what was being moved is), since os.Rename is atomic but
// the phase marker may lag a crash. What was being moved is known by its identity, not by its
// name (sides). A legacy move-journal decodes with Op=="" → treated as a move.
//
//   - It is at the new place → finish forward (idempotent); at the old → roll back.
//   - Neither, or both: an entry with an identity is kept, and its names stay refused
//     (lockForChange): no grant is moved for something that cannot be found. A legacy one
//     is logged and cleared, leaving health as the last resort.
func (s *FSGitStorage) recoverInterruptedOp() {
	if s.nsReg == nil {
		return
	}
	journals, err := s.nsReg.OpJournals()
	if err != nil {
		s.log().Error("op recovery: read journal failed", "err", err)
		return
	}
	for _, j := range journals {
		if err := s.recoverOp(j); err != nil {
			s.log().Error("op recovery: not resolved; its names are refused until it is",
				"change", describeChange(j), "err", err)
		}
	}
}

// errNotWhereItWas is a journaled operation whose subject cannot be told to be at either place.
var errNotWhereItWas = errors.New("what was being moved is not to be found at one of its two places")

// recoverOp resolves one interrupted operation and clears its entry. An error means it is not
// resolved and the entry is kept.
func (s *FSGitStorage) recoverOp(j nsregistry.OpJournal) error {
	op := j.Op
	if op == "" {
		op = opMove // legacy move-journal
	}

	if op == opRenameNamespace {
		if err := s.recoverNamespaceRename(j); err != nil {
			return err
		}
		s.clearOpJournal(j)
		return nil
	}

	oldProj, newProj := journalProjects(j)
	oldDir := filepath.Join(s.baseDir, j.OldNamespace, oldProj)
	newDir := filepath.Join(s.baseDir, j.NewNamespace, newProj)
	atOld, atNew := sides(j, hasGitRepo(oldDir), hasGitRepo(newDir),
		identityAt(projectIdentityPath(oldDir)), identityAt(projectIdentityPath(newDir)))
	oldKey := j.OldNamespace + "/" + oldProj
	newKey := j.NewNamespace + "/" + newProj
	switch {
	case atNew:
		var err error
		if op == opRenameProject {
			err = s.completeRenameProject(context.Background(), j.OldNamespace, oldProj, newProj)
		} else {
			err = s.completeMoveAfterRename(context.Background(), j.OldNamespace, oldProj, j.NewNamespace)
		}
		if err != nil {
			return err
		}
		s.log().Info("op recovery: interrupted op auto-completed", "op", op, "old", oldKey, "new", newKey, "phase", j.Phase)
	case atOld:
		s.rollbackProjectDirOp(op, j.OldNamespace, oldProj, j.NewNamespace, newProj)
		s.log().Info("op recovery: interrupted op auto-rolled-back to source", "op", op, "old", oldKey, "new", newKey, "phase", j.Phase)
	case j.Subject != "":
		return errNotWhereItWas
	default:
		s.log().Error("op recovery: inconsistent on-disk state; clearing journal, leaving to health",
			"op", op, "old", oldKey, "new", newKey)
	}
	s.clearOpJournal(j)
	return nil
}

// rollbackProjectDirOp restores the managed record to the source after a pre-rename
// interruption of a move or project-rename, and removes any stray target-side .db siblings.
// Best-effort; logged. No grant is touched: they are rewritten only after the directory has
// moved, so whatever is under the target name was not put there by this operation.
func (s *FSGitStorage) rollbackProjectDirOp(op, oldNs, oldProj, newNs, newProj string) {
	if hasGitRepo(filepath.Join(s.baseDir, newNs, newProj)) {
		return // another project has the target name: nothing of it is this operation's
	}
	if s.nsReg != nil {
		if op == opRenameProject {
			if has, _ := s.nsReg.HasProject(oldNs, newProj); has {
				if err := s.nsReg.RenameProject(oldNs, newProj, oldProj); err != nil {
					s.log().Warn("rename rollback: registry restore failed", "err", err)
				}
			}
		} else { // move
			if has, _ := s.nsReg.HasProject(newNs, newProj); has {
				if err := s.nsReg.MoveProject(newNs, newProj, oldNs); err != nil {
					s.log().Warn("move rollback: registry restore failed", "err", err)
				}
			} else if err := s.nsReg.AddProject(oldNs, oldProj); err != nil {
				s.log().Warn("move rollback: re-add to source failed", "err", err)
			}
		}
	}
	for _, p := range []string{s.catalogPath(newNs, newProj), s.indexPath(newNs, newProj)} {
		if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
			s.log().Warn("op rollback: remove stray target db failed", "path", p, "err", err)
		}
	}
}
