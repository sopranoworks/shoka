package main

import (
	"fmt"

	"github.com/sopranoworks/skilldist"
)

// cmdSkill dispatches the `skill` subcommand group — the apt-model skill
// distribution. The actual machinery lives in the reusable github.com/sopranoworks/
// skilldist library; this file is the THIN Shoka CLI layer (dispatch, flag parsing,
// user messages) that wraps it with Shoka's injected Config (see skilldist.go).
//
//	skill update       = apt update  : git-fetch the skills/ subtree into the cache
//	skill install      = apt install : copy the cached skill SET into a runtime convention dir
//	skill list                       : show the cached set + install status
//	skill outdated                   : show installed skills that differ from the cache
//	skill upgrade      = apt upgrade : re-copy installed skills whose cached version differs
//	skill make-current               : one step — refresh + upgrade + prune (hides the cache)
//	skill prune                      : remove installed skills deleted upstream (only ones we own)
//
// It is a thin client: git + filesystem only, via the library. It carries NO Shoka
// data-path access and NO connection config — skills are not data. It never writes
// the workspace JSON: install places skill FILES; the namespace/project assignment
// is a separate concern, owned by workspace.go.
func cmdSkill(args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("skill: a subcommand is required (update, install, list, outdated, upgrade, make-current, prune)")
	}
	switch args[0] {
	case "update":
		return cmdSkillUpdate(args[1:])
	case "install":
		return cmdSkillInstall(args[1:])
	case "list":
		return cmdSkillList(args[1:])
	case "outdated":
		return cmdSkillOutdated(args[1:])
	case "upgrade":
		return cmdSkillUpgrade(args[1:])
	case "make-current":
		return cmdSkillMakeCurrent(args[1:])
	case "prune":
		return cmdSkillPrune(args[1:])
	default:
		return fmt.Errorf("unknown skill subcommand %q (expected: update, install, list, outdated, upgrade, make-current, prune)", args[0])
	}
}

// cmdSkillUpdate is `apt update`: the one network op. It narrowly git-fetches the
// skills/ subtree of the source repo into the local cache. The source defaults to
// the project's own public repo (DefaultSkillsRepo); --repo overrides it.
func cmdSkillUpdate(args []string) error {
	fs := flagSetFor("skill update")
	repo := fs.String("repo", "", "skills repository (URL or local path) to sync from (default: the project repo "+DefaultSkillsRepo+")")
	ref := fs.String("ref", "", "branch or tag to sync (default: the remote's default branch)")
	if err := fs.Parse(args); err != nil {
		if isHelp(err) {
			return nil
		}
		return err
	}
	// update needs no convention dir; build a source-only config.
	cfg, err := skilldistConfig("claude", false, *repo)
	if err != nil {
		return err
	}
	res, err := cfg.Sync(*ref)
	if err != nil {
		return err
	}
	reportSync(res)
	return nil
}

// reportSync prints what a sync changed, one `added|updated|removed NAME` line each, and
// when nothing changed one line saying so.
func reportSync(res skilldist.SyncResult) {
	var out []string
	for _, n := range res.Added {
		out = append(out, "added "+n)
	}
	for _, n := range res.Updated {
		out = append(out, "updated "+n)
	}
	for _, n := range res.Removed {
		out = append(out, "removed "+n)
	}
	if len(out) == 0 {
		out = append(out, fmt.Sprintf("skills up to date (%d cached)", len(res.Unchanged)))
	}
	lines(stdout, out)
}

// cmdSkillInstall installs the Shoka skill SET. With NO name it installs EVERY
// skill currently in the synced cache (required tooling, not an a-la-carte
// catalogue); one or more explicit names install just those. Offline; an empty
// cache or an un-cached name points at `skill update`. Files only — never the
// workspace JSON. Data-driven: a skill added to the source is installed
// automatically.
func cmdSkillInstall(args []string) error {
	fs := flagSetFor("skill install")
	runtime := fs.String("runtime", "claude", "target agent runtime: claude | gemini")
	global := fs.Bool("global", false, "install at the user level instead of the current working directory")
	repo := fs.String("repo", "", "which source's cached set to install (default: the project repo)")
	if err := fs.Parse(args); err != nil {
		if isHelp(err) {
			return nil
		}
		return err
	}
	cfg, err := skilldistConfig(*runtime, *global, *repo)
	if err != nil {
		return err
	}
	names := fs.Args()
	var installed []string
	if len(names) == 0 {
		installed, err = cfg.InstallSet()
	} else {
		installed, err = cfg.Install(names...)
	}
	if err != nil {
		return err
	}
	for _, n := range installed {
		fmt.Fprintf(stdout, "installed %s -> %s/%s\n", n, cfg.ConventionPath, n)
	}
	return nil
}

// cmdSkillList shows the cached set and whether each skill is installed.
func cmdSkillList(args []string) error {
	fs := flagSetFor("skill list")
	runtime := fs.String("runtime", "claude", "target agent runtime: claude | gemini")
	global := fs.Bool("global", false, "inspect the user-level install location instead of the current working directory")
	repo := fs.String("repo", "", "which source's cached set to list (default: the project repo)")
	if err := fs.Parse(args); err != nil {
		if isHelp(err) {
			return nil
		}
		return err
	}
	cfg, err := skilldistConfig(*runtime, *global, *repo)
	if err != nil {
		return err
	}
	cacheDir, err := cfg.CacheDir()
	if err != nil {
		return err
	}
	cached, err := cfg.ListCache()
	if err != nil {
		return err
	}
	if len(cached) == 0 {
		// Not an error and nothing to list: stdout stays empty, the hint is a notice.
		fmt.Fprintf(stderr, "no skills in the cache (%s); run `shoka-cli skill update` first\n", cacheDir)
		return nil
	}
	installed, err := cfg.ListInstalled()
	if err != nil {
		return err
	}
	installedSet := make(map[string]bool, len(installed))
	for _, n := range installed {
		installedSet[n] = true
	}
	var out []string
	for _, name := range cached {
		status := "not installed"
		if installedSet[name] {
			status = "installed"
		}
		out = append(out, name+" "+status)
	}
	lines(stdout, out)
	return nil
}

// cmdSkillOutdated shows installed skills whose installed content differs from the
// cache (the drift front). It changes nothing.
func cmdSkillOutdated(args []string) error {
	fs := flagSetFor("skill outdated")
	runtime := fs.String("runtime", "claude", "target agent runtime: claude | gemini")
	global := fs.Bool("global", false, "inspect the user-level install location instead of the current working directory")
	repo := fs.String("repo", "", "which source's cache to compare against (default: the project repo)")
	if err := fs.Parse(args); err != nil {
		if isHelp(err) {
			return nil
		}
		return err
	}
	cfg, err := skilldistConfig(*runtime, *global, *repo)
	if err != nil {
		return err
	}
	drift, err := cfg.Outdated()
	if err != nil {
		return err
	}
	lines(stdout, drift)
	return nil
}

// cmdSkillUpgrade is `apt upgrade`: re-copy from the cache every installed skill
// whose cached content differs. Offline.
func cmdSkillUpgrade(args []string) error {
	fs := flagSetFor("skill upgrade")
	runtime := fs.String("runtime", "claude", "target agent runtime: claude | gemini")
	global := fs.Bool("global", false, "upgrade the user-level install location instead of the current working directory")
	repo := fs.String("repo", "", "which source's cache to upgrade from (default: the project repo)")
	if err := fs.Parse(args); err != nil {
		if isHelp(err) {
			return nil
		}
		return err
	}
	cfg, err := skilldistConfig(*runtime, *global, *repo)
	if err != nil {
		return err
	}
	upgraded, err := cfg.Upgrade()
	if err != nil {
		return err
	}
	for _, n := range upgraded {
		fmt.Fprintf(stdout, "upgraded %s -> %s/%s\n", n, cfg.ConventionPath, n)
	}
	return nil
}

// cmdSkillMakeCurrent is the one-step "be current": refresh from the source
// (ls-remote gated, --force bypasses), upgrade drifted installed skills, and prune
// skills removed upstream — without the operator running update+upgrade+prune or
// thinking about the cache.
func cmdSkillMakeCurrent(args []string) error {
	fs := flagSetFor("skill make-current")
	runtime := fs.String("runtime", "claude", "target agent runtime: claude | gemini")
	global := fs.Bool("global", false, "operate on the user-level install location instead of the current working directory")
	repo := fs.String("repo", "", "skills repository to refresh from (default: the project repo)")
	ref := fs.String("ref", "", "branch or tag to refresh (default: the remote's default branch)")
	force := fs.Bool("force", false, "refresh even if the cached commit already matches the remote")
	if err := fs.Parse(args); err != nil {
		if isHelp(err) {
			return nil
		}
		return err
	}
	cfg, err := skilldistConfig(*runtime, *global, *repo)
	if err != nil {
		return err
	}
	rep, err := cfg.MakeCurrent(*ref, *force)
	if err != nil {
		return err
	}
	var out []string
	if rep.Synced {
		for _, n := range rep.Sync.Added {
			out = append(out, "added "+n)
		}
		for _, n := range rep.Sync.Updated {
			out = append(out, "updated "+n)
		}
		for _, n := range rep.Sync.Removed {
			out = append(out, "removed "+n)
		}
	}
	for _, n := range rep.Upgraded {
		out = append(out, "upgraded "+n)
	}
	for _, n := range rep.Pruned {
		out = append(out, "pruned "+n)
	}
	if len(out) == 0 {
		out = append(out, "skills already current")
	}
	lines(stdout, out)
	return nil
}

// cmdSkillPrune removes installed skills that are no longer in the synced set AND
// are provably Shoka-distributed (our signature). It never touches a skill we do
// not own. Run `skill update` first so the cache reflects the current source.
func cmdSkillPrune(args []string) error {
	fs := flagSetFor("skill prune")
	runtime := fs.String("runtime", "claude", "target agent runtime: claude | gemini")
	global := fs.Bool("global", false, "operate on the user-level install location instead of the current working directory")
	repo := fs.String("repo", "", "which source's set defines what is current (default: the project repo)")
	if err := fs.Parse(args); err != nil {
		if isHelp(err) {
			return nil
		}
		return err
	}
	cfg, err := skilldistConfig(*runtime, *global, *repo)
	if err != nil {
		return err
	}
	pruned, err := cfg.Prune()
	if err != nil {
		return err
	}
	for _, n := range pruned {
		fmt.Fprintf(stdout, "pruned %s\n", n)
	}
	return nil
}
