package storage

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
)

// Namespace health (B-28 ns/proj-management stage B): the check that compares the managed
// registry ("what should be" — stage A) against on-disk + catalog + git ("what is"), plus
// the per-divergence recovery actions. Health is the namespace-level lift of the c9f6827
// project-level lesson: a managed thing that is missing or broken is UNHEALTHY; a foreign
// dir Shoka does not manage is IGNORABLE (it never fails health, though a valid one is
// surfaced as operator-adoptable). The check is READ-ONLY in the "what should be" sense —
// it never drops a registry record, deletes a dir, or adopts; the only side effect is the
// existing c9f6827 catalog re-sync that DetectDrift performs for a stale-but-clean project
// (non-destructive healing, reused per the directive, not reinvented).

const projectStateMissing = "missing" // a managed project the registry records but no .git dir exists for

// projectStateUncommitted is a project with answered changes whose commit keeps failing. They
// are kept and tried until they land.
const projectStateUncommitted = "uncommitted"

// ProjectHealth is one managed project's health: its name and state — "healthy" /
// "corrupted" / "dangerous" (the c9f6827 per-project verdict) or "missing" (registry has
// it, the on-disk .git project is gone).
type ProjectHealth struct {
	Name  string `json:"name"`
	State string `json:"state"`
}

// ForeignDir is a directory Shoka does NOT manage (not in the registry). Adoptable is true
// when it is a valid project/namespace by the stage-A .git predicate (so the operator MAY
// adopt it); foreign dirs never make a namespace unhealthy.
type ForeignDir struct {
	Name      string `json:"name"`
	Adoptable bool   `json:"adoptable"`
}

// OrphanSibling is a stray sibling .db (e.g. @<proj>.project.db / @<proj>.index.db /
// @<proj>.deleted.db / @<proj>.vector.db) whose project dir is gone — a managed thing left
// broken/incomplete (UNHEALTHY). Name is the project base name the stray DBs belong to;
// Files are the actual on-disk sibling filenames so the UI can show the FULL filename
// (e.g. "shoka.db") rather than the bare base (which collided confusingly with a namespace
// name in the field).
type OrphanSibling struct {
	Name  string   `json:"name"`
	Files []string `json:"files,omitempty"`
}

// NamespaceHealth is one managed namespace's health picture.
type NamespaceHealth struct {
	Name     string          `json:"name"`
	Present  bool            `json:"present"` // the namespace directory exists on disk
	Healthy  bool            `json:"healthy"` // no missing/corrupted/orphaned managed thing
	Projects []ProjectHealth `json:"projects"`
	Foreign  []ForeignDir    `json:"foreign,omitempty"`  // untracked dirs inside this namespace
	Orphaned []OrphanSibling `json:"orphaned,omitempty"` // stray catalog/index DBs
}

// HealthReport is the whole managed picture plus base-level foreign namespaces.
type HealthReport struct {
	Namespaces        []NamespaceHealth `json:"namespaces"`
	ForeignNamespaces []ForeignDir      `json:"foreign_namespaces,omitempty"`
}

// CheckAllHealth reconciles the entire managed set against disk/catalog/git and returns the
// structured health picture. It is read-only (it never mutates the registry or removes
// anything; DetectDrift's c9f6827 stale-catalog re-sync is the only — non-destructive —
// side effect). Surfacing layers filter the result by the principal's admin scope.
func (s *FSGitStorage) CheckAllHealth() HealthReport {
	var report HealthReport
	if s.nsReg == nil {
		return report
	}
	managed, _ := s.nsReg.List()
	managedSet := make(map[string]bool, len(managed))
	for _, ns := range managed {
		managedSet[ns] = true
		report.Namespaces = append(report.Namespaces, s.checkNamespaceHealth(ns))
	}
	// Foreign namespaces: non-hidden base-dir subdirs not in the registry. Adoptable iff
	// the dir contains ≥1 .git project (the stage-A namespace adopt predicate).
	if entries, err := os.ReadDir(s.baseDir); err == nil {
		for _, e := range entries {
			if !e.IsDir() || strings.HasPrefix(e.Name(), ".") || managedSet[e.Name()] {
				continue
			}
			report.ForeignNamespaces = append(report.ForeignNamespaces, ForeignDir{
				Name:      e.Name(),
				Adoptable: s.namespaceHasProject(e.Name()),
			})
		}
	}
	sort.Slice(report.ForeignNamespaces, func(i, j int) bool {
		return report.ForeignNamespaces[i].Name < report.ForeignNamespaces[j].Name
	})
	return report
}

// CheckNamespaceHealth returns the health of a single managed namespace.
func (s *FSGitStorage) CheckNamespaceHealth(namespace string) NamespaceHealth {
	if namespace == "" {
		namespace = DefaultNamespace
	}
	return s.checkNamespaceHealth(namespace)
}

func (s *FSGitStorage) checkNamespaceHealth(ns string) NamespaceHealth {
	nh := NamespaceHealth{Name: ns, Healthy: true}
	rec, _, _ := s.nsReg.Get(ns)
	managedProj := make(map[string]bool, len(rec.Projects))
	for _, p := range rec.Projects {
		managedProj[p] = true
	}

	nsDir := filepath.Join(s.baseDir, ns)
	info, statErr := os.Stat(nsDir)
	nh.Present = statErr == nil && info.IsDir()

	if !nh.Present {
		// The directory is absent. Its managed projects (if any) are MISSING and the
		// namespace is unhealthy. A managed-but-empty namespace with no on-disk footprint
		// yet (e.g. `default` before any project) has nothing missing → still healthy.
		for _, p := range rec.Projects {
			nh.Projects = append(nh.Projects, ProjectHealth{Name: p, State: projectStateMissing})
			nh.Healthy = false
		}
		sortProjects(nh.Projects)
		return nh
	}

	// Enumerate the namespace directory once.
	projDirs := make(map[string]bool)    // names that ARE .git projects
	dbBases := make(map[string][]string) // base -> the actual sibling .db filenames present
	if entries, err := os.ReadDir(nsDir); err == nil {
		for _, e := range entries {
			name := e.Name()
			if e.IsDir() {
				if strings.HasPrefix(name, ".") {
					continue // Shoka-internal (.git/.shoka-lostfound/…)
				}
				if hasGitRepo(filepath.Join(nsDir, name)) {
					projDirs[name] = true
				} else {
					// A repo-less untracked dir: foreign, not adoptable as a project.
					nh.Foreign = append(nh.Foreign, ForeignDir{Name: name, Adoptable: false})
				}
				continue
			}
			if base, ok := dbBaseName(name); ok {
				dbBases[base] = append(dbBases[base], name)
			}
		}
	}

	// Managed projects: present (.git) → the c9f6827 per-project verdict; absent → MISSING.
	for _, p := range rec.Projects {
		if projDirs[p] {
			sum, derr := s.DetectDrift(ns, p)
			st := string(sum.State)
			if derr != nil {
				st = string(StateDangerous)
			}
			_, stuck := s.pool.Failing(ns, p)
			if stuck {
				st = projectStateUncommitted
			}
			nh.Projects = append(nh.Projects, ProjectHealth{Name: p, State: st})
			if stuck || sum.State != StateHealthy {
				nh.Healthy = false
			}
		} else {
			nh.Projects = append(nh.Projects, ProjectHealth{Name: p, State: projectStateMissing})
			nh.Healthy = false
		}
	}

	// Foreign projects: .git dirs that are not managed (adoptable).
	for name := range projDirs {
		if !managedProj[name] {
			nh.Foreign = append(nh.Foreign, ForeignDir{Name: name, Adoptable: true})
		}
	}

	// Orphaned siblings: an @<p>.<kind>.db whose project dir is gone — UNHEALTHY. A LIVE
	// project's siblings are NOT orphaned because projDirs[<p>] is set (dbBaseName strips
	// the @ prefix and uses the known-kind vocabulary to extract <p> correctly even when
	// <p> contains dots). Files carries the real filenames so the UI shows the full name.
	for base, files := range dbBases {
		if !projDirs[base] {
			sort.Strings(files)
			nh.Orphaned = append(nh.Orphaned, OrphanSibling{Name: base, Files: files})
			nh.Healthy = false
		}
	}

	sortProjects(nh.Projects)
	sort.Slice(nh.Foreign, func(i, j int) bool { return nh.Foreign[i].Name < nh.Foreign[j].Name })
	sort.Slice(nh.Orphaned, func(i, j int) bool { return nh.Orphaned[i].Name < nh.Orphaned[j].Name })
	return nh
}

func sortProjects(ps []ProjectHealth) {
	sort.Slice(ps, func(i, j int) bool { return ps[i].Name < ps[j].Name })
}

// siblingKinds is the fixed vocabulary of known sibling DB kinds. Every Shoka-managed
// DB file follows the pattern <project>.<kind>.db where <kind> is one of these. Parsing
// uses this vocabulary to unambiguously extract the project name: the LAST dot-delimited
// segment before ".db" that matches a known kind IS the kind; everything before it is
// the project name (which may itself contain dots, e.g. "vue.js").
var siblingKinds = map[string]bool{
	"project": true,
	"index":   true,
	"deleted": true,
	"vector":  true,
}

// dbBaseName returns the project base name of a per-project sibling DB file and true;
// ("", false) for any file that is not a Shoka-managed sibling DB. A sibling DB file
// must start with "@" (distinguishing it from project directories) and end in
// ".<kind>.db" where <kind> is one of the known kinds. The project name is everything
// between the leading "@" and the ".<kind>.db" suffix.
func dbBaseName(fileName string) (string, bool) {
	if len(fileName) < 2 || fileName[0] != '@' || !strings.HasSuffix(fileName, ".db") {
		return "", false
	}
	stem := strings.TrimSuffix(fileName[1:], ".db") // strip @ and .db
	dot := strings.LastIndexByte(stem, '.')
	if dot < 1 {
		return "", false
	}
	kind := stem[dot+1:]
	if !siblingKinds[kind] {
		return "", false
	}
	return stem[:dot], true
}

// namespaceHasProject reports whether a directory <base>/<ns> contains ≥1 .git project —
// the stage-A predicate for an adoptable namespace.
func (s *FSGitStorage) namespaceHasProject(ns string) bool {
	entries, err := os.ReadDir(filepath.Join(s.baseDir, ns))
	if err != nil {
		return false
	}
	for _, e := range entries {
		if classifyProjectEntry(filepath.Join(s.baseDir, ns), e) == entryProject {
			return true
		}
	}
	return false
}

// --- recovery actions (each EXPLICIT and non-destructive by default) ---------

// DropMissingProject removes a managed project's registry record when its on-disk .git
// project is confirmed absent (the MISSING case). It is NEVER called automatically by the
// health check — a transient mount/disk failure must not delete the managed record of real
// data; only an explicit operator request runs it. It reports false when there was no record,
// and refuses if the project is in fact present (use DeleteProject to remove a present
// project). It touches only the registry, not disk (a stray sibling .db is the separate
// CleanOrphanedSibling concern).
//
// Changes of it that had not been committed are given up with the record: nothing is left for
// them to be committed to once the operator has let the project go. They are kept in lost+found.
func (s *FSGitStorage) DropMissingProject(namespace, projectName string) (dropped bool, uncommitted int, err error) {
	if namespace == "" {
		namespace = DefaultNamespace
	}
	unlock, err := s.lockForChange(aProject(namespace, projectName))
	if err != nil {
		return false, 0, fmt.Errorf("cannot drop the record of %s/%s: %w", namespace, projectName, err)
	}
	defer unlock()
	if !s.projectManaged(namespace, projectName) {
		return false, 0, nil
	}
	if hasGitRepo(filepath.Join(s.baseDir, namespace, projectName)) {
		return false, 0, fmt.Errorf("project %s/%s is present on disk; refusing to drop its managed record", namespace, projectName)
	}
	s.decided("drop_missing", namespace+"/"+projectName)
	defer s.pool.Suspend(namespace, projectName)()
	if err := s.nsReg.RemoveProject(namespace, projectName); err != nil {
		return false, 0, err
	}
	return true, s.giveUp(namespace, projectName), nil
}

// DropMissingNamespace removes a managed namespace's registry record when its on-disk
// directory is confirmed absent. NEVER automatic; reports false when there was no record,
// refuses a present namespace (use DeleteNamespace) and refuses the delete-protected default
// namespace.
func (s *FSGitStorage) DropMissingNamespace(namespace string) (dropped bool, uncommitted int, err error) {
	if namespace == "" {
		namespace = DefaultNamespace
	}
	if namespace == DefaultNamespace {
		return false, 0, fmt.Errorf("the %q namespace cannot be dropped (it is the default entry point)", DefaultNamespace)
	}
	unlock, err := s.lockForChange(aNamespace(namespace))
	if err != nil {
		return false, 0, fmt.Errorf("cannot drop the record of namespace %s: %w", namespace, err)
	}
	defer unlock()
	if !s.namespaceManaged(namespace) {
		return false, 0, nil
	}
	if _, err := os.Stat(filepath.Join(s.baseDir, namespace)); err == nil {
		return false, 0, fmt.Errorf("namespace %s is present on disk; refusing to drop its managed record", namespace)
	}
	s.decided("drop_missing", namespace)
	rec, _, err := s.nsReg.Get(namespace)
	if err != nil {
		return false, 0, err
	}
	for _, p := range rec.Projects {
		defer s.pool.Suspend(namespace, p)()
	}
	if err := s.nsReg.RemoveNamespace(namespace); err != nil {
		return false, 0, err
	}
	for _, p := range rec.Projects {
		uncommitted += s.giveUp(namespace, p)
	}
	return true, uncommitted, nil
}

// RecoverCorruptedProject re-syncs a corrupted project's write-path baseline to the live
// git HEAD — the existing c9f6827 ResyncToHead/recover_project path, not a reinvention. It
// is non-destructive (neither commits nor discards); genuine drift stays corrupted.
func (s *FSGitStorage) RecoverCorruptedProject(namespace, projectName string) (ProjectState, error) {
	return s.ResyncToHead(namespace, projectName)
}

// CleanOrphanedSibling removes stray sibling .db files (@<name>.<kind>.db for all known
// kinds) that have no project directory — the ORPHANED case. It refuses when a live .git project of that name exists (so a present project's
// catalog is never deleted), and removes only the stray sibling DBs, evicting any in-memory
// handle first. It reports false when there was no such file. Explicit operator action only.
func (s *FSGitStorage) CleanOrphanedSibling(namespace, name string) (cleaned bool, err error) {
	if namespace == "" {
		namespace = DefaultNamespace
	}
	// A name that reads as another project's sibling is decided against that project too.
	names := []lifecycleName{aProject(namespace, name)}
	for kind := range siblingKinds {
		if base := strings.TrimSuffix(name, "."+kind); base != name && base != "" {
			names = append(names, aProject(namespace, base))
		}
	}
	unlock, err := s.lockForChange(names...)
	if err != nil {
		return false, fmt.Errorf("cannot clean %s/%s: %w", namespace, name, err)
	}
	defer unlock()
	if hasGitRepo(filepath.Join(s.baseDir, namespace, name)) {
		return false, fmt.Errorf("%s/%s is a live project; refusing to clean its catalog/index as orphaned", namespace, name)
	}
	// DATA-LOSS GUARD: refuse to clean a LIVE project's derivative sibling. A name like
	// "<p>.deleted" or "<p>.project" would, via siblingDBPaths, resolve to <p>.deleted.db /
	// <p>.project.db — the live deleted-log / catalog of project <p> — and deleting it is
	// silent data loss. The dbBaseName fix means the health check no longer surfaces such
	// an item, but a stale UI or direct call could still pass it; refuse defensively.
	for kind := range siblingKinds {
		suf := "." + kind
		if base := strings.TrimSuffix(name, suf); base != name && hasGitRepo(filepath.Join(s.baseDir, namespace, base)) {
			return false, fmt.Errorf("%s/%s is a live project's %q sibling; refusing to clean (would delete live data)", namespace, base, suf)
		}
	}
	if !s.hasOrphanedSibling(namespace, name) {
		return false, nil
	}
	s.decided("clean_orphaned", namespace+"/"+name)
	s.evictProjectHandles(namespace, name)
	// Remove every derivative sibling of the stray base (catalog/index/deleted-log) via the
	// single siblingDBPaths source of truth, so cleaning a stray never leaves one behind.
	var errs []error
	for _, p := range s.siblingDBPaths(namespace, name) {
		if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
			errs = append(errs, fmt.Errorf("remove sibling db %s: %w", filepath.Base(p), err))
		}
	}
	if len(errs) > 0 {
		return false, errors.Join(errs...)
	}
	return true, nil
}

// AdoptForeign brings a valid untracked namespace/project under management — the explicit,
// operator-driven adopt of an UNTRACKED-FOREIGN dir (managed info now exists, so this is
// never automatic; the auto-rescue only ran in stage A when the registry was empty). With
// a project name it adopts that project (which must be a valid .git project), auto-
// registering its parent namespace. With an empty project name it adopts the namespace and
// every .git project under it (the stage-A predicate). It refuses a target that is not a
// valid project/namespace, so genuine foreign junk is never absorbed.
//
// It returns what this call adopted, one entry each: "namespace/project" for a project, and
// the namespace's name alone where the namespace itself was all there was to adopt. Nothing
// returned means everything it would have adopted was managed already. On an error, what had
// been adopted before it is returned with it.
//
// An adoption of a namespace looks through it holding nothing, then takes each project it found
// in turn, under that project's name, and decides about it there.
func (s *FSGitStorage) AdoptForeign(namespace, projectName string) (adopted []string, err error) {
	if namespace == "" {
		namespace = DefaultNamespace
	}
	if s.nsReg == nil {
		return nil, nil
	}
	if projectName != "" {
		did, err := s.adoptProject(namespace, projectName, func() { s.decided("adopt", namespace+"/"+projectName) })
		if !did {
			return nil, err
		}
		return []string{namespace + "/" + projectName}, nil
	}
	// Namespace adopt: it must exist on disk and contain ≥1 .git project.
	if !s.namespaceHasProject(namespace) {
		return nil, fmt.Errorf("namespace %s has no valid (.git) project; refusing to adopt", namespace)
	}
	entries, err := os.ReadDir(filepath.Join(s.baseDir, namespace))
	if err != nil {
		return nil, fmt.Errorf("read namespace dir for adopt: %w", err)
	}
	var unmanaged []string
	for _, e := range entries {
		if classifyProjectEntry(filepath.Join(s.baseDir, namespace), e) == entryProject && !s.projectManaged(namespace, e.Name()) {
			unmanaged = append(unmanaged, e.Name())
		}
	}
	var once sync.Once
	decide := func() { once.Do(func() { s.decided("adopt", namespace) }) }
	for _, name := range unmanaged {
		s.decided("adopt.next", namespace+"/"+name) // between two projects, no name held
		did, aerr := s.adoptProject(namespace, name, func() {
			decide()
			s.step("adopt.project", namespace, name, name)
		})
		if errors.Is(aerr, errNotAProject) {
			continue // gone from this name since the look
		}
		if aerr != nil {
			return adopted, aerr
		}
		if did {
			adopted = append(adopted, namespace+"/"+name)
		}
	}
	if len(adopted) > 0 || s.namespaceManaged(namespace) {
		return adopted, nil
	}
	unlock, err := s.lockForChange(aNamespace(namespace))
	if err != nil {
		return nil, fmt.Errorf("cannot adopt namespace %s: %w", namespace, err)
	}
	defer unlock()
	if s.namespaceManaged(namespace) || !s.namespaceHasProject(namespace) {
		return nil, nil
	}
	decide()
	if err := s.nsReg.EnsureNamespace(namespace); err != nil {
		return nil, err
	}
	return []string{namespace}, nil
}

var errNotAProject = errors.New("not a valid (.git) project")

// adoptProject adopts one project, deciding under its name; adding is called once it is decided
// that there is something to adopt.
func (s *FSGitStorage) adoptProject(namespace, projectName string, adding func()) (bool, error) {
	unlock, err := s.lockForChange(aProject(namespace, projectName))
	if err != nil {
		return false, fmt.Errorf("cannot adopt %s/%s: %w", namespace, projectName, err)
	}
	defer unlock()
	if s.projectManaged(namespace, projectName) {
		return false, nil
	}
	if !hasGitRepo(filepath.Join(s.baseDir, namespace, projectName)) {
		return false, fmt.Errorf("%s/%s is %w; refusing to adopt", namespace, projectName, errNotAProject)
	}
	adding()
	if err := s.nsReg.AddProject(namespace, projectName); err != nil {
		return false, err
	}
	return true, nil
}
