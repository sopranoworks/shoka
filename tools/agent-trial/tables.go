//go:build devtool

package main

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"strings"

	"github.com/sopranoworks/shoka/internal/agenttrial"
	"github.com/sopranoworks/shoka/internal/storage"
)

func openPlain(base string, _ *slog.Logger) (*storage.FSGitStorage, error) {
	return storage.NewFSGitStorage(base)
}

func writeJSON(path string, v any) error {
	b, err := json.MarshalIndent(v, "", " ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, b, 0o644)
}

// writeTables writes one section per set. A set's tasks, totals and misses are never merged with another
// set's.
func writeTables(path string, tasks []agenttrial.Task, runs []agenttrial.Run) error {
	var sets []string
	seen := map[string]bool{}
	for _, t := range tasks {
		if !seen[t.Set] {
			seen[t.Set] = true
			sets = append(sets, t.Set)
		}
	}
	var b strings.Builder
	for _, set := range sets {
		var ts []agenttrial.Task
		ids := map[string]bool{}
		for _, t := range tasks {
			if t.Set == set {
				ts = append(ts, t)
				ids[t.ID] = true
			}
		}
		var rs []agenttrial.Run
		for _, r := range runs {
			if ids[r.Task] {
				rs = append(rs, r)
			}
		}
		pairs := agenttrial.Pairs(ts, rs)
		fmt.Fprintf(&b, "## Set: %s (%d tasks)\n\n### Per task\n\n%s\n### Totals\n\n%s\n### Inside ask_the_librarian\n\n%s\n", set, len(ts), agenttrial.TaskTable(pairs), agenttrial.TotalsTable(agenttrial.Sum(pairs)), agenttrial.AskCostTable(pairs))
		{
			u := agenttrial.UptakeOf(pairs)
			fmt.Fprintf(&b, "### Uptake (against without)\n\nTasks where the arm's mean tokens were below the without-arm's: %d of %d; of those, the first tool call was ask_the_librarian in every trial for %d, and ask_the_librarian was called at least once for %d.\n"+
				"By calls: cheaper %d; first-call ask %d; asked at least once %d.\nTasks where it was not cheaper by tokens: %d, of which ask was called at least once in %d.\nTasks where the arm called ask_the_librarian at least once: %d of %d.\n\n",
				u.CheaperByTokens, u.Tasks, u.FirstCallAskTokens, u.AskAnywhereTokens, u.CheaperByCalls, u.FirstCallAskCalls, u.AskAnywhereCalls, u.NotCheaper, u.NotCheaperAsked, u.TasksAsked, u.Tasks)
		}
		for _, arm := range []agenttrial.Arm{agenttrial.ArmWith, agenttrial.ArmWithout} {
			h, tot, c := agenttrial.HybridRuns(rs, arm)
			fmt.Fprintf(&b, "search_files in hybrid mode (meaning in the result), %s arm: %d of %d runs (%d calls).\n", arm, h, tot, c)
		}
		b.WriteString("\n")
		fmt.Fprintf(&b, "### Every search_files call against the needed documents\n\n%s\n", agenttrial.SearchTable(rs))
		fmt.Fprintf(&b, "### Every ask_the_librarian call against the needed documents\n\n%s\n", agenttrial.AskTable(rs))
	}
	return os.WriteFile(path, []byte(b.String()), 0o644)
}
