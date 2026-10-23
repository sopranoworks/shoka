package agenttrial

// The tables (directive section 4): per task, and per set in total. A set's rows are never merged with
// another set's. Nothing here is a verdict on a model; every cell is a count, a place or a string
// compare from the trace.

import (
	"fmt"
	"sort"
	"strings"
)

// Pair is a task's two arms, each the trials that ran.
type Pair struct {
	Task    Task
	With    []Run
	Without []Run
}

// Pairs groups runs by task, in the order tasks were given.
func Pairs(tasks []Task, runs []Run) []Pair {
	idx := map[string]*Pair{}
	var order []string
	for _, t := range tasks {
		p := &Pair{Task: t}
		idx[t.ID] = p
		order = append(order, t.ID)
	}
	for _, r := range runs {
		p := idx[r.Task]
		if p == nil {
			continue
		}
		if r.Arm == ArmWith {
			p.With = append(p.With, r)
		} else {
			p.Without = append(p.Without, r)
		}
	}
	var out []Pair
	for _, id := range order {
		out = append(out, *idx[id])
	}
	return out
}

func mean(runs []Run, f func(Run) float64) float64 {
	if len(runs) == 0 {
		return 0
	}
	s := 0.0
	for _, r := range runs {
		s += f(r)
	}
	return s / float64(len(runs))
}

func reachedN(runs []Run) int {
	n := 0
	for _, r := range runs {
		if r.Derived.Reached {
			n++
		}
	}
	return n
}

func calls(r Run) float64  { return float64(len(r.Calls)) }
func tokens(r Run) float64 { return float64(r.Usage.Total()) }
func wallS(r Run) float64  { return float64(r.WallMS) / 1000 }

// firstAsk reports whether a run's first tool call was ask_the_librarian.
func firstAsk(r Run) bool { return r.Derived.FirstTool == ToolAsk }

// TaskTable is the per-task comparison of the two arms.
func TaskTable(pairs []Pair) string {
	var b strings.Builder
	b.WriteString("| task | reached with/without | calls with/without | tokens with/without | wall s with/without | ask calls | first tool (with) |\n|---|---|---|---|---|---|---|\n")
	for _, p := range pairs {
		fmt.Fprintf(&b, "| %s | %d/%d · %d/%d | %.1f / %.1f | %.0f / %.0f | %.1f / %.1f | %.1f | %s |\n",
			p.Task.ID, reachedN(p.With), len(p.With), reachedN(p.Without), len(p.Without),
			mean(p.With, calls), mean(p.Without, calls),
			mean(p.With, tokens), mean(p.Without, tokens),
			mean(p.With, wallS), mean(p.Without, wallS),
			mean(p.With, func(r Run) float64 { return float64(r.Derived.AskCalls) }),
			firstTools(p.With))
	}
	return b.String()
}

func firstTools(runs []Run) string {
	var f []string
	for _, r := range runs {
		f = append(f, r.Derived.FirstTool)
	}
	return strings.Join(f, ",")
}

// Totals is the set's total over its tasks, both arms.
type Totals struct {
	Tasks                     int
	WithReached, WithRuns     int
	WithoutReached, WithoutRn int
	WithCalls, WithoutCalls   float64
	WithTok, WithoutTok       float64
	WithWall, WithoutWall     float64
}

// Sum totals a set's pairs.
func Sum(pairs []Pair) Totals {
	var t Totals
	for _, p := range pairs {
		t.Tasks++
		t.WithReached += reachedN(p.With)
		t.WithRuns += len(p.With)
		t.WithoutReached += reachedN(p.Without)
		t.WithoutRn += len(p.Without)
		for _, r := range p.With {
			t.WithCalls += calls(r)
			t.WithTok += tokens(r)
			t.WithWall += wallS(r)
		}
		for _, r := range p.Without {
			t.WithoutCalls += calls(r)
			t.WithoutTok += tokens(r)
			t.WithoutWall += wallS(r)
		}
	}
	return t
}

// TotalsTable renders Totals as a two-row table.
func TotalsTable(t Totals) string {
	var b strings.Builder
	b.WriteString("| arm | runs | reached a needed document | calls | tokens | wall s |\n|---|---|---|---|---|---|\n")
	fmt.Fprintf(&b, "| with ask_the_librarian | %d | %d | %.0f | %.0f | %.0f |\n", t.WithRuns, t.WithReached, t.WithCalls, t.WithTok, t.WithWall)
	fmt.Fprintf(&b, "| without | %d | %d | %.0f | %.0f | %.0f |\n", t.WithoutRn, t.WithoutReached, t.WithoutCalls, t.WithoutTok, t.WithoutWall)
	return b.String()
}

// Uptake follows giraffe's order (directive section 1a): of the tasks where the with-arm was cheaper
// than the without-arm (by tokens, and again by calls), did the agent call semantic search in its first
// exploration, and how many times did it call it. Cheaper is decided per task over the trials' means.
type Uptake struct {
	CheaperByTokens, CheaperByCalls int
	FirstCallAskTokens              int // of CheaperByTokens, the with-arm's first tool was ask in every trial
	FirstCallAskCalls               int
	AskAnywhereTokens               int // of CheaperByTokens, ask was called at least once
	AskAnywhereCalls                int
	NotCheaper                      int
	NotCheaperAsked                 int
	TasksAsked                      int // tasks where the with-arm called ask at least once
	Tasks                           int
}

// UptakeOf computes Uptake.
func UptakeOf(pairs []Pair) Uptake {
	var u Uptake
	for _, p := range pairs {
		if len(p.With) == 0 || len(p.Without) == 0 {
			continue
		}
		u.Tasks++
		asked := false
		for _, r := range p.With {
			if r.Derived.AskCalls > 0 {
				asked = true
			}
		}
		if asked {
			u.TasksAsked++
		}
		first := true
		for _, r := range p.With {
			if !firstAsk(r) {
				first = false
			}
		}
		cheapTok := mean(p.With, tokens) < mean(p.Without, tokens)
		cheapCalls := mean(p.With, calls) < mean(p.Without, calls)
		if cheapTok {
			u.CheaperByTokens++
			if first {
				u.FirstCallAskTokens++
			}
			if asked {
				u.AskAnywhereTokens++
			}
		}
		if cheapCalls {
			u.CheaperByCalls++
			if first {
				u.FirstCallAskCalls++
			}
			if asked {
				u.AskAnywhereCalls++
			}
		}
		if !cheapTok {
			u.NotCheaper++
			if asked {
				u.NotCheaperAsked++
			}
		}
	}
	return u
}

// AskTable lists every ask_the_librarian call against the task's needed documents.
func AskTable(runs []Run) string {
	var b strings.Builder
	b.WriteString("| task | arm·trial | call | level | needed returned | needed missed | place | then the agent called | looked elsewhere | read a needed doc after |\n|---|---|---|---|---|---|---|---|---|---|\n")
	sorted := append([]Run(nil), runs...)
	sort.SliceStable(sorted, func(i, j int) bool { return sorted[i].Task < sorted[j].Task })
	for _, r := range sorted {
		for _, a := range r.Derived.Asks {
			fmt.Fprintf(&b, "| %s | %s·%d | #%d | %s | %s | %s | %d | %s | %v | %v |\n", r.Task, r.Arm, r.Trial, a.Seq, a.Level,
				strings.Join(a.Got, "<br>"), strings.Join(a.Missed, "<br>"), a.Place, strings.Join(a.LaterCalls, ","), a.LookedElsewhere, a.ReachedAfter)
		}
	}
	return b.String()
}

// StandingTable lists the replayed standing of every missed document.
func StandingTable(st []Standing) string {
	var b strings.Builder
	b.WriteString("| task | arm·trial | ask | librarian's search | needed document | where it stood | place among rows (of n) | read places | place in wide pool |\n|---|---|---|---|---|---|---|---|---|\n")
	for _, s := range st {
		fmt.Fprintf(&b, "| %s | %s·%d | #%d | %s | %s | %s | %d of %d | %d | %d |\n", s.Task, s.Arm, s.Trial, s.AskSeq,
			strings.ReplaceAll(s.Search, "|", "\\|"), s.Needed, s.Where, s.Place, s.Rows, s.ReadFirst, s.PoolPlace)
	}
	return b.String()
}

// SearchTable lists every search_files call against the needed documents: the other door to meaning.
func SearchTable(runs []Run) string {
	var b strings.Builder
	b.WriteString("| task | arm·trial | call | query | mode | rows | meaning contributed | needed returned | place |\n|---|---|---|---|---|---|---|---|---|\n")
	sorted := append([]Run(nil), runs...)
	sort.SliceStable(sorted, func(i, j int) bool { return sorted[i].Task < sorted[j].Task })
	for _, r := range sorted {
		for _, c := range r.Derived.Searches {
			fmt.Fprintf(&b, "| %s | %s·%d | #%d | %s | %s | %d | %v | %s | %d |\n", r.Task, r.Arm, r.Trial, c.Seq,
				strings.ReplaceAll(c.Query, "|", "\\|"), c.Mode, c.Rows, c.Semantic, strings.Join(c.Returned, "<br>"), c.Place)
		}
	}
	return b.String()
}

// HybridRuns counts, over a set's runs of one arm, those that made at least one search_files call in
// hybrid mode, and the calls.
func HybridRuns(runs []Run, arm Arm) (withHybrid, total, calls int) {
	for _, r := range runs {
		if r.Arm != arm {
			continue
		}
		total++
		n := 0
		for _, s := range r.Derived.Searches {
			if s.Mode == "hybrid" {
				n++
			}
		}
		if n > 0 {
			withHybrid++
		}
		calls += n
	}
	return
}
