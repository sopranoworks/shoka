package agenttrial

// What is recorded per task, from the trace and by machine (directive section 3). Nothing here reads
// the prose of an answer to score it: a document is reached when the agent READ it (a read_file on its
// path), was SHOWN it (its path is in a tool result) or NAMED it (its path appears in the final text),
// and those three are string comparisons against paths.

import (
	"encoding/json"
	"sort"
	"strings"
	"time"
)

// The tool names this harness knows how to read the results of. They are the product's names.
const (
	ToolAsk       = "ask_the_librarian"
	ToolSearch    = "search_files"
	ToolRead      = "read_file"
	ToolList      = "list_files"
	ToolProjects  = "list_projects"
	ToolSummary   = "read_summary"
	ToolListSince = "list_files_since"
)

// Arm names the toolset a task ran with. Both arms run the same model and the same prompt.
type Arm string

const (
	// ArmWith is the full toolset.
	ArmWith Arm = "with-ask"
	// ArmWithout is the full toolset minus ask_the_librarian.
	ArmWithout Arm = "without-ask"
	// ArmPassages is the full toolset, with ask_the_librarian returning the passages the librarian read
	// and no composed answer (the server's librarian.return_passages; a second server over the same data).
	ArmPassages Arm = "passages-ask"
)

// DocRef is one document a tool result named, and where.
type DocRef struct {
	Path string `json:"path"`
	// Place is the 1-based position in the result's own order.
	Place int `json:"place"`
	// Kind says what the result called it: match | source | reference | file | read.
	Kind string `json:"kind"`
	// Status is a reference's status (read | listed | false), or a match's label (exact | semantic | both).
	Status string `json:"status,omitempty"`
	// Resembles is a semantic match's similarity, when the result carried one.
	Resembles *float64 `json:"resembles,omitempty"`
}

// Call is one tool call the agent made.
type Call struct {
	Seq         int             `json:"seq"`
	Turn        int             `json:"turn"`
	Tool        string          `json:"tool"`
	Input       json.RawMessage `json:"input"`
	StartedAt   time.Time       `json:"started_at"`
	EndedAt     time.Time       `json:"ended_at"`
	MS          int64           `json:"ms"`
	IsError     bool            `json:"is_error"`
	ResultChars int             `json:"result_chars"`
	Docs        []DocRef        `json:"docs,omitempty"`
	// Ask is set on an ask_the_librarian call.
	Ask *AskResult `json:"ask,omitempty"`
	// Result is the result text as the agent saw it, kept for the report and for replay.
	Result string `json:"result,omitempty"`
}

// AskResult is the part of an ask_the_librarian result that says what it returned.
type AskResult struct {
	Sources    []DocRef `json:"sources"`
	References []DocRef `json:"references"`
	Uncited    bool     `json:"uncited,omitempty"`
	NotFound   bool     `json:"searched_and_not_found,omitempty"`
	Unindexed  int      `json:"unindexed,omitempty"`
	Kind       string   `json:"kind,omitempty"`
	AnswerLen  int      `json:"answer_chars"`
	// Passages and PassageChars are what a passages result carried (zero for a composing one).
	Passages     int `json:"passages,omitempty"`
	PassageChars int `json:"passage_chars,omitempty"`
	// ClosingMS is how long the librarian's model took over the closing reply a passages run generates
	// and does not return, read from the server's log by time; filled after the run. -1 when not logged.
	ClosingMS int64 `json:"closing_reply_ms,omitempty"`
	// Searches are the queries the librarian's own model issued while answering, read from the server's
	// debug log by time; filled after the run.
	Searches []string `json:"librarian_searches,omitempty"`
}

// Usage is the model's token accounting for a run, summed over its requests.
type Usage struct {
	Requests      int `json:"requests"`
	InputTokens   int `json:"input_tokens"`
	OutputTokens  int `json:"output_tokens"`
	CacheCreation int `json:"cache_creation_input_tokens"`
	CacheRead     int `json:"cache_read_input_tokens"`
}

// Total is every token the run was charged for or read from cache, in or out.
func (u Usage) Total() int { return u.InputTokens + u.OutputTokens + u.CacheCreation + u.CacheRead }

// Run is one task in one arm.
type Run struct {
	Task    string    `json:"task"`
	Set     string    `json:"set"`
	Arm     Arm       `json:"arm"`
	Trial   int       `json:"trial"`
	Model   string    `json:"model"`
	Started time.Time `json:"started"`
	WallMS  int64     `json:"wall_ms"`
	Turns   int       `json:"turns"`
	Stop    string    `json:"stop"` // end_turn | turn_cap | error
	Err     string    `json:"error,omitempty"`
	Usage   Usage     `json:"usage"`
	Calls   []Call    `json:"calls"`
	Final   string    `json:"final"`

	Derived Derived `json:"derived"`
}

// Derived is everything computed from the trace by Analyze.
type Derived struct {
	FirstTool string `json:"first_tool,omitempty"`
	AskCalls  int    `json:"ask_calls"`
	// Read, Shown and Named are the needed documents reached by each route.
	ReadNeeded  []string `json:"read_needed,omitempty"`
	ShownNeeded []string `json:"shown_needed,omitempty"`
	NamedNeeded []string `json:"named_needed,omitempty"`
	// Reached: a needed document was read, or named in the final text.
	Reached        bool `json:"reached"`
	ReachedBearing bool `json:"reached_bearing"`
	// Asks is one entry per ask_the_librarian call.
	Asks []AskOutcome `json:"asks,omitempty"`
	// Searches is one entry per search_files call: search_files with mode "hybrid" also returns
	// semantically similar files, so it is the other door to meaning, and what it returned is recorded
	// the same way.
	Searches []SearchOutcome `json:"searches,omitempty"`
}

// SearchOutcome is one search_files call set against the task's needed documents.
type SearchOutcome struct {
	Seq   int    `json:"seq"`
	Query string `json:"query"`
	Mode  string `json:"mode"`
	// Rows is how many matches came back (0 for an error result, which names nothing).
	Rows int `json:"rows"`
	// Semantic is true when a match was labelled semantic or both: meaning contributed to the result.
	Semantic bool `json:"semantic"`
	// Returned are the needed documents among the matches; Place is the 1-based place of the first.
	Returned []string `json:"needed_returned,omitempty"`
	Place    int      `json:"place,omitempty"`
	IsError  bool     `json:"is_error,omitempty"`
}

// Level is how well a semantic search call returned what the task needed.
type Level string

const (
	// LevelYes: a needed document is among the sources the librarian read.
	LevelYes Level = "yes"
	// LevelPartly: a needed document came back, but only listed (its name, not its text).
	LevelPartly Level = "partly"
	// LevelNo: no needed document came back.
	LevelNo Level = "no"
)

// AskOutcome is one ask_the_librarian call set against the task's needed documents.
type AskOutcome struct {
	Seq   int      `json:"seq"`
	Query string   `json:"query"`
	Level Level    `json:"level"`
	Got   []string `json:"needed_returned,omitempty"`
	// Missed are the needed documents the call did not return.
	Missed []string `json:"needed_missed,omitempty"`
	// Place is the 1-based place of the first needed document among the call's references, or among its
	// sources when it had none; 0 when none came back.
	Place int `json:"place,omitempty"`
	// LaterCalls are the tools the agent called after this call, in order.
	LaterCalls []string `json:"later_calls,omitempty"`
	// LookedElsewhere: the call fell short of LevelYes and the agent made another non-ask call afterwards.
	LookedElsewhere bool `json:"looked_elsewhere"`
	// ReachedAfter: a needed document was read by a later call.
	ReachedAfter bool `json:"reached_after"`
	// ReadsAfter is how many read_file calls the agent made after this call returned.
	ReadsAfter int `json:"reads_after"`
}

// Analyze fills Derived from the calls and the final text.
func (r *Run) Analyze(t Task) {
	d := Derived{}
	needed := pathSet(t.Needed)
	bearing := pathSet(t.Bearing)
	read := map[string]bool{}
	shown := map[string]bool{}
	for i := range r.Calls {
		c := &r.Calls[i]
		if i == 0 {
			d.FirstTool = c.Tool
		}
		if c.Tool == ToolAsk {
			d.AskCalls++
		}
		for _, dr := range c.Docs {
			if needed[NormPath(dr.Path)] || bearing[NormPath(dr.Path)] {
				shown[NormPath(dr.Path)] = true
			}
		}
		if c.Tool == ToolRead && !c.IsError {
			var in struct {
				Path string `json:"path"`
			}
			_ = json.Unmarshal(c.Input, &in)
			if p := NormPath(in.Path); p != "" && (needed[p] || bearing[p]) {
				read[p] = true
			}
		}
	}
	named := map[string]bool{}
	finalNorm := strings.ReplaceAll(r.Final, "\\", "/")
	for p := range bearing {
		if strings.Contains(finalNorm, p) {
			named[p] = true
		}
	}
	d.ReadNeeded = keysIn(read, needed)
	d.ShownNeeded = keysIn(shown, needed)
	d.NamedNeeded = keysIn(named, needed)
	d.Reached = len(d.ReadNeeded) > 0 || len(d.NamedNeeded) > 0
	d.ReachedBearing = len(read) > 0 || len(named) > 0

	for i := range r.Calls {
		c := &r.Calls[i]
		if c.Tool != ToolSearch {
			continue
		}
		var in struct {
			Query string `json:"query"`
			Mode  string `json:"mode"`
		}
		_ = json.Unmarshal(c.Input, &in)
		if in.Mode == "" {
			in.Mode = "exact"
		}
		so := SearchOutcome{Seq: c.Seq, Query: in.Query, Mode: in.Mode, Rows: len(c.Docs), IsError: c.IsError}
		got := map[string]bool{}
		for _, dr := range c.Docs {
			if dr.Status == "semantic" || dr.Status == "both" {
				so.Semantic = true
			}
			if p := NormPath(dr.Path); needed[p] {
				got[p] = true
				if so.Place == 0 {
					so.Place = dr.Place
				}
			}
		}
		so.Returned = keysIn(got, needed)
		d.Searches = append(d.Searches, so)
	}

	for i := range r.Calls {
		c := &r.Calls[i]
		if c.Tool != ToolAsk || c.Ask == nil {
			continue
		}
		var in struct {
			Question string `json:"question"`
		}
		_ = json.Unmarshal(c.Input, &in)
		o := AskOutcome{Seq: c.Seq, Query: in.Question}
		o.Level, o.Got, o.Missed, o.Place = judgeAsk(c.Ask, t.Needed)
		for _, later := range r.Calls[i+1:] {
			o.LaterCalls = append(o.LaterCalls, later.Tool)
			if later.Tool == ToolRead {
				o.ReadsAfter++
			}
			if later.Tool != ToolAsk {
				if o.Level != LevelYes {
					o.LookedElsewhere = true
				}
				if later.Tool == ToolRead && !later.IsError {
					var lin struct {
						Path string `json:"path"`
					}
					_ = json.Unmarshal(later.Input, &lin)
					if needed[NormPath(lin.Path)] {
						o.ReachedAfter = true
					}
				}
			}
		}
		d.Asks = append(d.Asks, o)
	}
	r.Derived = d
}

// judgeAsk sets one ask result against the needed documents: yes when the librarian READ a needed
// document, partly when it only listed one, no otherwise.
func judgeAsk(a *AskResult, needed []string) (Level, []string, []string, int) {
	want := pathSet(needed)
	got := map[string]bool{}
	read := false
	place := 0
	for i, s := range a.Sources {
		if p := NormPath(s.Path); want[p] {
			got[p] = true
			read = true
			if place == 0 {
				place = i + 1
			}
		}
	}
	listed := false
	for i, ref := range a.References {
		p := NormPath(ref.Path)
		if !want[p] {
			continue
		}
		got[p] = true
		if ref.Status == "read" {
			read = true
		} else {
			listed = true
		}
		if place == 0 || (len(a.Sources) == 0 && i+1 < place) {
			place = i + 1
		}
	}
	var gotList, missed []string
	for _, n := range needed {
		if got[NormPath(n)] {
			gotList = append(gotList, n)
		} else {
			missed = append(missed, n)
		}
	}
	switch {
	case read:
		return LevelYes, gotList, missed, place
	case listed:
		return LevelPartly, gotList, missed, place
	}
	return LevelNo, nil, missed, 0
}

func pathSet(ps []string) map[string]bool {
	m := make(map[string]bool, len(ps))
	for _, p := range ps {
		m[NormPath(p)] = true
	}
	return m
}

func keysIn(m, within map[string]bool) []string {
	var out []string
	for p := range m {
		if within[p] {
			out = append(out, p)
		}
	}
	sort.Strings(out)
	return out
}
