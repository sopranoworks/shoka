package librariansrc_test

// Build a land: generate a corpus once, check it, and write it to disk (2026-08-11 directive
// "persistent lands").
//
// This is the generator COMMAND the directive asks for, in the shape this codebase already
// uses for every other libbench operation: an inert diag test rather than a new binary. That
// is a deliberate deviation and the reason is that a new `cmd/` entry point would be a new
// production artefact — with archlint rules, a main package and a build target — to do a job
// the existing harness shape does exactly as well. It runs NO INFERENCE: generation and
// writing only, so it can be run at any time without touching a model.
//
//	SHOKA_LAND_BUILD=1 SHOKA_LAND_KIND=supersession SHOKA_LAND_SEED=0x51EED01 \
//	  SHOKA_LAND_NAME=sup-51eed01 SHOKA_LANDS=/path/to/lands \
//	  go test ./internal/librariansrc/ -run TestBuildLand -v -count=1
//
// The land's name is the operator's choice; the manifest records the spec, the seed, the
// generator commit and a content hash, and those four together are what makes it citable.

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"context"
	"github.com/sopranoworks/shoka/internal/librariansrc/libbench"
	"github.com/sopranoworks/shoka/pkg/testspan"
	"time"
)

// landGeneratorCommit reads the commit the generator is being built from, so the land records
// what produced it. It is recorded, never enforced.
//
// A DIRTY tree is recorded as such rather than silently reported as the commit: a land built
// from uncommitted changes is not reproducible from that commit, and a manifest claiming
// otherwise would be the same class of error as a fingerprint that was never measured.
// hostGitDeadline bounds a host `git` invocation. DERIVED: the heaviest of them in this
// repository — `git grep` over every tracked and untracked .go/.sh/.yaml/.yml/.json file —
// measured 0.07 s three times running on this machine on 2026-09-11, and a scratch
// add-and-commit measured under 0.01 s. Four times 0.07 s is 0.28 s, which is far below the
// thirty-second floor cmd/shoka-test's own deadlineFor puts under every derived deadline,
// and that floor is what this takes: below it a loaded machine becomes a failure rather than
// a delay. It bounds a git that has WEDGED — on a lock, on a credential prompt — and nothing
// else.
const hostGitDeadline = 30 * time.Second

func landGeneratorCommit(t *testing.T) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), hostGitDeadline)
	defer cancel()
	out, err := exec.CommandContext(ctx, "git", "rev-parse", "HEAD").Output()
	if err != nil {
		return "unknown"
	}
	commit := strings.TrimSpace(string(out))
	// The generator's path must be resolved against the REPOSITORY ROOT, not the process's
	// working directory: `go test` runs the binary with cwd set to the package directory,
	// so a repo-relative path here matched nothing, git returned empty, and the first land
	// built recorded a clean commit while genrunner.go was modified and land.go untracked.
	// A manifest that claims a commit it was not built from is the same class of error as a
	// fingerprint that was never measured.
	root, rerr := exec.CommandContext(ctx, "git", "rev-parse", "--show-toplevel").Output()
	if rerr != nil {
		return commit + "-unknown-worktree"
	}
	libbenchDir := filepath.Join(strings.TrimSpace(string(root)), "internal", "librariansrc", "libbench")
	status, serr := exec.CommandContext(ctx, "git", "status", "--porcelain", "--", libbenchDir).Output()
	if serr != nil {
		return commit + "-unknown-worktree"
	}
	if len(strings.TrimSpace(string(status))) > 0 {
		return commit + "-dirty"
	}
	return commit
}

// landSpecFor returns the spec for a named experiment. The specs are the sweeps' own, taken
// from the sweep files rather than restated here, so a land is built from the same spec the
// sweep would have generated in process.
func landSpecFor(t *testing.T, kind string, seed uint64) libbench.Spec {
	t.Helper()
	switch kind {
	case "supersession":
		return supSweepSpec(seed)
	case "redundancy":
		return redSweepSpec(seed)
	case "extreme":
		return extSweepSpec(seed)
	default:
		t.Fatalf("unknown land kind %q (want supersession|redundancy)", kind)
		return libbench.Spec{}
	}
}

func TestBuildLand(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestBuildLand")()
	if os.Getenv("SHOKA_LAND_BUILD") == "" {
		t.Skip("SHOKA_LAND_BUILD unset — land builder, not part of the gate")
	}
	kind := slotEnv("SHOKA_LAND_KIND", "supersession")
	root := os.Getenv("SHOKA_LANDS")
	require.NotEmpty(t, root, "SHOKA_LANDS must name the lands directory")

	rawSeed := slotEnv("SHOKA_LAND_SEED", "0x51EED01")
	seed, err := strconv.ParseUint(strings.TrimPrefix(rawSeed, "0x"), 16, 64)
	require.NoErrorf(t, err, "bad seed %q", rawSeed)

	name := slotEnv("SHOKA_LAND_NAME", "")
	require.NotEmpty(t, name, "SHOKA_LAND_NAME must name the land; lands are cited by name")
	dir := filepath.Join(root, name)

	spec := landSpecFor(t, kind, seed)
	commit := landGeneratorCommit(t)

	// Generate refuses a corpus whose planted conditions it cannot vouch for, and WriteLand
	// refuses to write one — so a land that reaches disk has passed both.
	corpus, gerr := libbench.Generate(spec)
	require.NoError(t, gerr)

	man, werr := libbench.WriteLand(dir, name, commit, corpus)
	require.NoError(t, werr)

	t.Logf("land %q written to %s", name, dir)
	t.Logf("  generator commit : %s", man.GeneratorCommit)
	t.Logf("  seed             : %#x", man.Seed)
	t.Logf("  fingerprint      : %s", man.Fingerprint)
	t.Logf("  content hash     : %s", man.ContentHash)
	t.Logf("  documents        : %d", man.Documents)
	t.Logf("  questions        : %d", man.Questions)
	for _, line := range corpus.ConditionReport() {
		if strings.HasPrefix(line, "kind") || strings.HasPrefix(line, "q.sup") || strings.HasPrefix(line, "q.red") {
			t.Logf("  %s", line)
		}
	}

	// Load it straight back. A land that cannot be loaded is not a land, and finding that
	// out now costs a second rather than costing a sweep.
	loaded, lman, lerr := libbench.LoadLand(dir)
	require.NoError(t, lerr, "the land just written must load")
	require.Equal(t, man.ContentHash, lman.ContentHash)
	require.Equal(t, corpus.Fingerprint(), loaded.Fingerprint(),
		"a land must round-trip to the same corpus the generator produced")
	t.Logf("  verified on load : hash matches, fingerprint %s", loaded.Fingerprint())
}

// landOrGenerate returns the corpus a sweep should measure: a land from disk when one is
// named, otherwise in-process generation.
//
// The two paths are kept visibly apart and the LAND path never falls back. A sweep that
// silently generated when its land was missing or corrupt would reproduce every recorded
// number and establish nothing — the exact broken measurement §6 of the directive names — so
// a bad land is a hard failure here, and the log line says which path was taken.
func landOrGenerate(t *testing.T, landDir string, spec libbench.Spec) *libbench.GenCorpus {
	t.Helper()
	if landDir == "" {
		c, err := libbench.Generate(spec)
		require.NoError(t, err)
		t.Logf("  corpus: generated in process (seed %#x, fingerprint %s)", c.Seed, c.Fingerprint())
		return c
	}
	c, man, err := libbench.LoadLand(landDir)
	require.NoErrorf(t, err, "land %s did not load; this run does NOT fall back to generating", landDir)
	t.Logf("  corpus: LOADED FROM LAND %s", landDir)
	t.Logf("    generator commit %s | seed %#x | fingerprint %s", man.GeneratorCommit, man.Seed, man.Fingerprint)
	t.Logf("    content hash %s (verified on load)", man.ContentHash)
	require.True(t, libbench.LandFingerprintMatches(c, man),
		"the land's corpus no longer hashes to the fingerprint its manifest recorded")
	return c
}
