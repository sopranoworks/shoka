package agenttrial

// The tables (directive section 4): per task, and per set in total. A set's rows are never merged with
// another set's. Nothing here is a verdict on a model; every cell is a count, a place or a string
// compare from the trace.

import (
	"fmt"
	"sort"
	"strings"
)

// Pair is a task's three arms, each the trials that ran.
type Pair struct {
	Task     Task
	With     []Run
	Without  []Run
	Passages []Run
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
		switch r.Arm {
		case ArmWith:
			p.With = append(p.With, r)
		case ArmPassages:
			p.Passages = append(p.Passages, r)
		default:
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

// TaskTable is the per-task comparison of the three arms: without ask_the_librarian / with it composing /
// with it returning passages. Each cell is the mean over the task's trials.
func TaskTable(pairs []Pair) string {
	var b strings.Builder
	b.WriteString("| task | reached without · composing · passages | calls without / composing / passages | tokens without / composing / passages | wall s without / composing / passages | ask calls composing / passages | first tool (composing · passages) |\n|---|---|---|---|---|---|---|\n")
	for _, p := range pairs {
		fmt.Fprintf(&b, "| %s | %d/%d · %d/%d · %d/%d | %.1f / %.1f / %.1f | %.0f / %.0f / %.0f | %.1f / %.1f / %.1f | %.1f / %.1f | %s · %s |\n",
			p.Task.ID, reachedN(p.Without), len(p.Without), reachedN(p.With), len(p.With), reachedN(p.Passages), len(p.Passages),
			mean(p.Without, calls), mean(p.With, calls), mean(p.Passages, calls),
			mean(p.Without, tokens), mean(p.With, tokens), mean(p.Passages, tokens),
			mean(p.Without, wallS), mean(p.With, wallS), mean(p.Passages, wallS),
			mean(p.With, askCalls), mean(p.Passages, askCalls),
			firstTools(p.With), firstTools(p.Passages))
	}
	return b.String()
}

func askCalls(r Run) float64 { return float64(r.Derived.AskCalls) }

// askToolS is the seconds the run spent inside ask_the_librarian: the sum of its ask calls' durations.
func askToolS(r Run) float64 {
	var ms int64
	for _, c := range r.Calls {
		if c.Tool == ToolAsk {
			ms += c.MS
		}
	}
	return float64(ms) / 1000
}

// askChars is the characters the run's ask_the_librarian calls returned to the agent: the tool results'
// text, as the agent received it.
func askChars(r Run) float64 {
	n := 0
	for _, c := range r.Calls {
		if c.Tool == ToolAsk {
			n += c.ResultChars
		}
	}
	return float64(n)
}

// readsAfterAsk is how many read_file calls the run made after an ask_the_librarian call returned
// (summed over its ask calls' later reads, each read counted once: after the first ask).
func readsAfterAsk(r Run) float64 {
	seenAsk := false
	n := 0
	for _, c := range r.Calls {
		if c.Tool == ToolAsk {
			seenAsk = true
			continue
		}
		if seenAsk && c.Tool == ToolRead {
			n++
		}
	}
	return float64(n)
}

func anyRun(runs []Run, f func(Run) float64) bool {
	for _, r := range runs {
		if f(r) > 0 {
			return true
		}
	}
	return false
}

// AskCostTable is the two ask_the_librarian arms side by side per task: the time inside the tool, the
// characters the calls returned to the agent, and whether the agent read documents after the tool
// returned.
func AskCostTable(pairs []Pair) string {
	var b strings.Builder
	b.WriteString("| task | composing: ask calls | tool s | chars returned | of it answer chars | read_file after ask | passages: ask calls | tool s | chars returned | of it passage chars | read_file after ask |\n|---|---|---|---|---|---|---|---|---|---|---|\n")
	for _, p := range pairs {
		ans := mean(p.With, func(r Run) float64 {
			n := 0
			for _, c := range r.Calls {
				if c.Ask != nil {
					n += c.Ask.AnswerLen
				}
			}
			return float64(n)
		})
		pc := mean(p.Passages, func(r Run) float64 {
			n := 0
			for _, c := range r.Calls {
				if c.Ask != nil {
					n += c.Ask.PassageChars
				}
			}
			return float64(n)
		})
		fmt.Fprintf(&b, "| %s | %.1f | %.1f | %.0f | %.0f | %.1f (%v) | %.1f | %.1f | %.0f | %.0f | %.1f (%v) |\n", p.Task.ID,
			mean(p.With, askCalls), mean(p.With, askToolS), mean(p.With, askChars), ans, mean(p.With, readsAfterAsk), anyRun(p.With, readsAfterAsk),
			mean(p.Passages, askCalls), mean(p.Passages, askToolS), mean(p.Passages, askChars), pc, mean(p.Passages, readsAfterAsk), anyRun(p.Passages, readsAfterAsk))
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

// ArmTotals is one arm's total over a set's tasks.
type ArmTotals struct {
	Runs, Reached       int
	Calls, Tokens       float64
	Wall, AskTool       float64
	AskChars            float64 // characters the ask calls returned to the agent
	AskCalls, AskErrors int     // ask_the_librarian calls, and those that came back as an error result
	TasksAsked          int     // tasks where the arm called ask_the_librarian at least once
	TasksReadAfter      int
}

// Totals is the set's total over its tasks, per arm.
type Totals struct {
	Tasks                   int
	Without, With, Passages ArmTotals
}

func totalOf(a *ArmTotals, runs []Run) {
	asked, readAfter := false, false
	for _, r := range runs {
		a.Runs++
		if r.Derived.Reached {
			a.Reached++
		}
		a.Calls += calls(r)
		a.Tokens += tokens(r)
		a.Wall += wallS(r)
		a.AskTool += askToolS(r)
		a.AskChars += askChars(r)
		for _, c := range r.Calls {
			if c.Tool == ToolAsk {
				a.AskCalls++
				if c.IsError {
					a.AskErrors++
				}
			}
		}
		if r.Derived.AskCalls > 0 {
			asked = true
		}
		if r.Derived.AskCalls > 0 && readsAfterAsk(r) > 0 {
			readAfter = true
		}
	}
	if asked {
		a.TasksAsked++
	}
	if readAfter {
		a.TasksReadAfter++
	}
}

// Sum totals a set's pairs.
func Sum(pairs []Pair) Totals {
	var t Totals
	for _, p := range pairs {
		t.Tasks++
		totalOf(&t.Without, p.Without)
		totalOf(&t.With, p.With)
		totalOf(&t.Passages, p.Passages)
	}
	return t
}

// TotalsTable renders Totals as a row per arm.
func TotalsTable(t Totals) string {
	var b strings.Builder
	b.WriteString("| arm | runs | reached a needed document | calls | tokens | wall s | seconds inside ask_the_librarian | chars returned by ask calls | ask calls | of them errors | tasks that called ask | tasks that read_file after an ask |\n|---|---|---|---|---|---|---|---|---|---|---|---|\n")
	for _, r := range []struct {
		name string
		a    ArmTotals
		ask  bool
	}{{"without ask_the_librarian", t.Without, false}, {"with it composing", t.With, true}, {"with it returning passages", t.Passages, true}} {
		if !r.ask {
			fmt.Fprintf(&b, "| %s | %d | %d | %.0f | %.0f | %.0f | - | - | - | - | - | - |\n", r.name, r.a.Runs, r.a.Reached, r.a.Calls, r.a.Tokens, r.a.Wall)
			continue
		}
		fmt.Fprintf(&b, "| %s | %d | %d | %.0f | %.0f | %.0f | %.0f | %.0f | %d | %d | %d | %d |\n", r.name, r.a.Runs, r.a.Reached, r.a.Calls, r.a.Tokens, r.a.Wall, r.a.AskTool, r.a.AskChars, r.a.AskCalls, r.a.AskErrors, r.a.TasksAsked, r.a.TasksReadAfter)
	}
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

// UptakeOf computes Uptake for the composing arm against the arm without ask_the_librarian.
func UptakeOf(pairs []Pair) Uptake {
	return uptakeOf(pairs, func(p Pair) []Run { return p.With })
}

// UptakeOfPassages computes Uptake for the passages arm against the arm without ask_the_librarian.
func UptakeOfPassages(pairs []Pair) Uptake {
	return uptakeOf(pairs, func(p Pair) []Run { return p.Passages })
}

func uptakeOf(pairs []Pair, arm func(Pair) []Run) Uptake {
	var u Uptake
	for _, p0 := range pairs {
		p := p0
		p.With = arm(p0)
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
