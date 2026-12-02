package librariansrc_test

// CI tests Shoka, and the three ladder rows are model measurements run in the live scope on the
// operator's machine. These pins hold the arrangement: the workflow runs the script with the
// argument that leaves the rows out, declares no opt-out, writes no list of rows, and the
// script reads the rows from the registry. They read files; nothing is run and nothing dialled.

import (
	"regexp"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sopranoworks/shoka/internal/librariansrc/libbench"
	"github.com/sopranoworks/shoka/pkg/librarian/livegate"
	"github.com/sopranoworks/shoka/pkg/testspan"
)

func TestCIRunsTheSuiteWithoutTheLadderRowsAndDeclaresNoOptOut(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestCIRunsTheSuiteWithoutTheLadderRowsAndDeclaresNoOptOut")()
	wf := readRepoFile(t, ".github/workflows/ci.yml")
	script := readRepoFile(t, "scripts/ci/go-test.sh")
	l := loadLadderRegistry(t)

	require.Contains(t, wf, "scripts/ci/go-test.sh --without-ladder-rows",
		"the go job runs the CI script with the argument that leaves the ladder rows out")
	require.NotContains(t, wf, livegate.AllowSkipEnv,
		"the workflow declares no opt-out: the rows are not in a runner's selection, so there is nothing to excuse")

	for _, r := range l.InModule(libbench.LadderModuleRoot) {
		require.NotContains(t, wf, r.Row, "no ladder row is named in the workflow: the script reads them from the registry")
		require.NotContains(t, script, r.Row, "no ladder row is named in the script: it reads them from the registry")
	}
	require.Contains(t, script, "--without-ladder-rows")
	require.Contains(t, script, "internal/librariansrc/testdata/ladder.yaml",
		"the argument reads the rows from the registry")
}

// With the argument, the pattern the CI script derives for this package selects NO ladder row and
// still selects the hermetic tests that check Shoka's part of the rows. The script is not run:
// its derivation is read from its text, as TestTheOrdinarySuiteSelectsEveryLadderRow does, and
// applied to the tree in Go - the same filename rule, the same named skip, and, for the
// argument, the rows the script's own sed reads out of testdata/ladder.yaml.
func TestTheArgumentLeavesEveryLadderRowOutOfTheSelection(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheArgumentLeavesEveryLadderRowOutOfTheSelection")()
	script := readRepoFile(t, "scripts/ci/go-test.sh")
	l := loadLadderRegistry(t)

	// The script's own statements about the argument, read rather than restated: it reads the
	// rows from the registry file with a `row:` match, and removes exactly those names (fixed
	// strings, whole lines) from the derived list.
	require.Contains(t, script, "--without-ladder-rows) WITHOUT_LADDER=1 ;;", "the argument is parsed")
	require.Contains(t, script, `internal/librariansrc/testdata/ladder.yaml)`, "the rows are read from the registry file")
	require.Contains(t, script, `s/^  - row: *\(Test[A-Za-z0-9_]*\) *$/\1/p`, "the rows are the registry's `row:` entries")
	require.Contains(t, script, `grep -v -x -F "$LADDER_ROWS"`, "the rows are removed by whole name")
	require.Contains(t, script, `if [ "$WITHOUT_LADDER" -eq 1 ]; then`, "and only when the argument was given")

	// What the script's sed reads out of the registry, applied to the file in Go.
	rowLine := regexp.MustCompile(`(?m)^  - row: *(Test[A-Za-z0-9_]*) *$`)
	var read []string
	for _, m := range rowLine.FindAllStringSubmatch(readRepoFile(t, "internal/librariansrc/testdata/ladder.yaml"), -1) {
		read = append(read, m[1])
	}
	registered := map[string]bool{}
	for _, r := range l.InModule(libbench.LadderModuleRoot) {
		if r.Package == "internal/librariansrc" {
			registered[r.Row] = true
		}
	}
	require.Len(t, read, len(registered), "the script's read finds every row the registry declares for this package")
	for _, name := range read {
		require.True(t, registered[name], "%s is read by the script and is a registered row", name)
	}

	selected := ordinarySuiteSelection(t, "internal/librariansrc", map[string]bool{})
	for _, name := range read {
		require.True(t, selected[name], "%s is selected WITHOUT the argument (the script's default is unchanged)", name)
		delete(selected, name)
	}
	for name := range registered {
		require.False(t, selected[name], "ladder row %s is still selected WITH the argument", name)
	}
	require.NotEmpty(t, selected, "the selection with the argument is not empty")
	for _, keep := range []string{
		"TestStandInWire_EmbeddingsReachASearchSharingNoWord",
		"TestStandInWire_RerankScoresBecomeTheOrder",
		"TestStandInWire_TheFusedRouteIsTheWiresVectorsNotAnotherSet",
		"TestStandInWire_ABrokenEndpointDegradesAndSaysWhy",
		"TestFusedRowRungsStopAtTheFirstMissing",
		"TestTheLadderActivationPlan",
	} {
		require.True(t, selected[keep], "%s stays in CI's selection", keep)
	}
}
