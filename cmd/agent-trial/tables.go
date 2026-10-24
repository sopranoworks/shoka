package main

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"sort"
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
func writeTables(path string, tasks []agenttrial.Task, runs []agenttrial.Run, standings []agenttrial.Standing) error {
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
		var st []agenttrial.Standing
		for _, s := range standings {
			if ids[s.Task] {
				st = append(st, s)
			}
		}
		sort.SliceStable(st, func(i, j int) bool { return st[i].Task < st[j].Task })
		pairs := agenttrial.Pairs(ts, rs)
		u := agenttrial.UptakeOf(pairs)
		fmt.Fprintf(&b, "## Set: %s (%d tasks)\n\n### Per task\n\n%s\n### Totals\n\n%s\n", set, len(ts), agenttrial.TaskTable(pairs), agenttrial.TotalsTable(agenttrial.Sum(pairs)))
		fmt.Fprintf(&b, "### Uptake\n\nTasks where the with-arm's mean tokens were below the without-arm's: %d of %d; of those, the first tool call was ask_the_librarian in every trial for %d, and ask_the_librarian was called at least once for %d.\n"+
			"By calls: cheaper %d; first-call ask %d; asked at least once %d.\nTasks where it was not cheaper by tokens: %d, of which ask was called at least once in %d.\nTasks where the with-arm called ask_the_librarian at least once: %d of %d.\n\n",
			u.CheaperByTokens, u.Tasks, u.FirstCallAskTokens, u.AskAnywhereTokens, u.CheaperByCalls, u.FirstCallAskCalls, u.AskAnywhereCalls, u.NotCheaper, u.NotCheaperAsked, u.TasksAsked, u.Tasks)
		wh, wt, wc := agenttrial.HybridRuns(rs, agenttrial.ArmWith)
		oh, ot, oc := agenttrial.HybridRuns(rs, agenttrial.ArmWithout)
		fmt.Fprintf(&b, "search_files in hybrid mode (meaning in the result): with-arm %d of %d runs (%d calls); without-arm %d of %d runs (%d calls).\n\n", wh, wt, wc, oh, ot, oc)
		fmt.Fprintf(&b, "### Every search_files call against the needed documents\n\n%s\n", agenttrial.SearchTable(rs))
		fmt.Fprintf(&b, "### Every ask_the_librarian call against the needed documents\n\n%s\n### Where a missed document stood (replay)\n\n%s\n", agenttrial.AskTable(rs), agenttrial.StandingTable(st))
	}
	return os.WriteFile(path, []byte(b.String()), 0o644)
}
