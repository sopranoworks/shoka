package storage

// A move or a rename that has not been finished: its journal is still there, because the call
// that made it failed after the directory had moved, or the server stopped during it. Until it
// is finished the grants may still be under the old name. So nothing makes, takes away or takes
// over what is under either name meanwhile: such a call first finishes the change, and is refused
// while it cannot be. The change is also tried again at every start.

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/sopranoworks/shoka/internal/storage/nsregistry"
)

// ErrUnfinishedChange refuses a call on a name an unfinished move or rename still concerns.
var ErrUnfinishedChange = errors.New("an earlier change of this name is not finished")

// journalNames are the names an operation takes away and takes.
func journalNames(j nsregistry.OpJournal) []lifecycleName {
	if j.Op == opRenameNamespace {
		return []lifecycleName{aNamespace(j.OldNamespace), aNamespace(j.NewNamespace)}
	}
	oldProj, newProj := journalProjects(j)
	return []lifecycleName{aProject(j.OldNamespace, oldProj), aProject(j.NewNamespace, newProj)}
}

func journalProjects(j nsregistry.OpJournal) (oldProj, newProj string) {
	oldProj, newProj = j.OldProject, j.NewProject
	if oldProj == "" {
		oldProj = j.Project
	}
	if newProj == "" {
		newProj = j.Project
	}
	return oldProj, newProj
}

func describeChange(j nsregistry.OpJournal) string {
	if j.Op == opRenameNamespace {
		return fmt.Sprintf("the rename of namespace %s to %s", j.OldNamespace, j.NewNamespace)
	}
	oldProj, newProj := journalProjects(j)
	kind := "move"
	if j.Op == opRenameProject {
		kind = "rename"
	}
	return fmt.Sprintf("the %s of %s/%s to %s/%s", kind, j.OldNamespace, oldProj, j.NewNamespace, newProj)
}

// concerns reports whether an operation takes away or takes one of the names, or something
// under it.
func concerns(j nsregistry.OpJournal, names []lifecycleName) bool {
	for _, theirs := range journalNames(j) {
		for _, n := range names {
			if n.namespace == theirs.namespace && (n.project == "" || theirs.project == "" || n.project == theirs.project) {
				return true
			}
		}
	}
	return false
}

func (s *FSGitStorage) journalsOn(names []lifecycleName) ([]nsregistry.OpJournal, error) {
	if s.nsReg == nil {
		return nil, nil
	}
	all, err := s.nsReg.OpJournals()
	if err != nil {
		return nil, fmt.Errorf("read the unfinished changes: %w", err)
	}
	var on []nsregistry.OpJournal
	for _, j := range all {
		if concerns(j, names) {
			on = append(on, j)
		}
	}
	return on, nil
}

// lockForChange holds the names for a call that makes, takes away or takes over what is under
// one of them. An earlier change concerning them is finished first, under its own names; while it
// cannot be, the call is refused. A change still running is waited for like any other holder.
func (s *FSGitStorage) lockForChange(names ...lifecycleName) (unlock func(), err error) {
	pending, err := s.journalsOn(names)
	if err != nil {
		return nil, err
	}
	why := map[string]error{}
	for _, j := range pending {
		why[j.Entry()] = s.finishChange(j)
	}
	unlock = s.lockNames(names...)
	left, err := s.journalsOn(names)
	if err == nil && len(left) > 0 {
		err = fmt.Errorf("%w: %s", ErrUnfinishedChange, describeChange(left[0]))
		if cause := why[left[0].Entry()]; cause != nil {
			err = fmt.Errorf("%w: %w", err, cause)
		}
	}
	if err != nil {
		unlock()
		return nil, err
	}
	return unlock, nil
}

// finishChange resolves the operation of a journal, if it is still unresolved once its names
// are held.
func (s *FSGitStorage) finishChange(j nsregistry.OpJournal) error {
	defer s.lockNames(journalNames(j)...)()
	still, err := s.journalsOn(journalNames(j))
	if err != nil {
		return err
	}
	for _, cur := range still {
		if cur.Entry() == j.Entry() {
			return s.recoverOp(cur)
		}
	}
	return nil
}

// identityFile is where a project (inside its .git) and a namespace (in its directory) keep what
// tells it from another made under the same name. It is written before the first operation that
// moves it, and travels with the directory.
const identityFile = ".shoka-identity"

func projectIdentityPath(dir string) string   { return filepath.Join(dir, ".git", identityFile) }
func namespaceIdentityPath(dir string) string { return filepath.Join(dir, identityFile) }

func identityAt(path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

// ensureIdentity returns the identity kept at path, making one if there is none.
func ensureIdentity(path string) (string, error) {
	if id := identityAt(path); id != "" {
		return id, nil
	}
	raw := make([]byte, 16)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	id := hex.EncodeToString(raw)
	staged := path + ".new"
	if err := os.WriteFile(staged, []byte(id+"\n"), 0o644); err != nil {
		return "", err
	}
	if err := os.Rename(staged, path); err != nil {
		return "", err
	}
	return id, nil
}

// beginChange journals an operation before it moves anything: without its entry it is not made.
func (s *FSGitStorage) beginChange(j nsregistry.OpJournal, identityPath string) (nsregistry.OpJournal, error) {
	if s.nsReg == nil {
		return j, nil
	}
	id, err := ensureIdentity(identityPath)
	if err != nil {
		return j, fmt.Errorf("record what is being moved: %w", err)
	}
	j.Subject = id
	j, err = s.nsReg.BeginOpJournal(j)
	if err != nil {
		return j, fmt.Errorf("journal the change: %w", err)
	}
	return j, nil
}

// sides says at which of an operation's two places the thing it moves is. With a subject, that
// is where its identity is found, whatever else has since been put at the other place; without
// one (an entry written before identities were kept), where something is.
func sides(j nsregistry.OpJournal, oldThere, newThere bool, oldID, newID string) (atOld, atNew bool) {
	if j.Subject == "" {
		return oldThere && !newThere, newThere && !oldThere
	}
	return oldID == j.Subject && newID != j.Subject, newID == j.Subject && oldID != j.Subject
}
