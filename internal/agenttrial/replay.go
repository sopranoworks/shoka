package agenttrial

// Where a missed document stood (directive section 3): for an ask_the_librarian call that did not
// return a needed document, the queries the librarian's own model issued while answering are read from
// the server's debug log by time, and each is put to the store's search through the door the librarian
// uses (SearchFilesForAnswer), which reports the ranked rows and the places the answer says to read.
// Then the needed document's place is read off:
//
//	read          it is among the places the answer reads without being asked
//	listed        it is among the rows, below the read places
//	outside rows  it is not among the rows the bounded answer carries
//
// and, for a document outside the rows, a second search with no judge and a wide limit says whether
// it is in the candidate pool at all (below the cut) or not (outside the candidates).
//
// This is a REPLAY, not a record: the search is asked again, after the run, of the same store with the
// same configuration. The librarian's later searches carry a list of documents already read, which
// this cannot know; a replay of those is the first-time answer. The report says so where it matters.

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
	"strings"
	"time"

	"github.com/sopranoworks/shoka/internal/librariansrc/libbench"
	"github.com/sopranoworks/shoka/internal/storage"
	"github.com/sopranoworks/shoka/pkg/librarian"
	"github.com/sopranoworks/shoka/pkg/search"
)

// LibrarianSearch is one search the librarian's model issued, read from the server's log.
type LibrarianSearch struct {
	At    time.Time
	Query string
}

// ReadLibrarianSearches reads the "librarian: tool call" lines of the server's JSON debug log for the
// librarian's search tool. The input is logged cut at 200 characters, so a longer query is read cut.
func ReadLibrarianSearches(logPath string) ([]LibrarianSearch, error) {
	f, err := os.Open(logPath)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []LibrarianSearch
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 16<<20)
	for sc.Scan() {
		line := sc.Bytes()
		if !strings.Contains(string(line), "librarian: tool call") {
			continue
		}
		var rec struct {
			Time  time.Time `json:"time"`
			Msg   string    `json:"msg"`
			Tool  string    `json:"tool"`
			Input string    `json:"input"`
		}
		if json.Unmarshal(line, &rec) != nil || rec.Msg != "librarian: tool call" || rec.Tool != "search" {
			continue
		}
		var in struct {
			Query string `json:"query"`
		}
		if json.Unmarshal([]byte(rec.Input), &in) != nil || in.Query == "" {
			continue
		}
		out = append(out, LibrarianSearch{At: rec.Time, Query: in.Query})
	}
	return out, sc.Err()
}

// Window is what the server's librarian did with its context window, read from its debug log: the window
// the ladder derived at startup and the steps the in-call correction then took, in order.
type Window struct {
	Tokens  int
	Source  string
	Derived bool // false: no "context window derived" line
	// Steps are the corrections the product made while answering: each is a budget it asked at, the
	// refusal or empty answer that followed, and the smaller budget it asked again at.
	Steps []WindowStep
	// Learned is the window in force at the end of the log, and its source: the last step's, else the derived.
	Learned       int
	LearnedSource string
}

// WindowStep is one "asking again with less" line, or the line that records a retry that answered.
type WindowStep struct {
	Msg        string
	From, To   int
	ToSource   string
	Reason     string
	AtFloorEnd bool // "no answer at any budget down to the floor"
}

// ReadWindow reads the window lines of the server's log.
func ReadWindow(logPath string) (Window, error) {
	f, err := os.Open(logPath)
	if err != nil {
		return Window{}, err
	}
	defer f.Close()
	var w Window
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 16<<20)
	for sc.Scan() {
		line := sc.Bytes()
		if !strings.Contains(string(line), "librarian: ") {
			continue
		}
		var rec struct {
			Msg        string `json:"msg"`
			Tokens     int    `json:"tokens"`
			Source     string `json:"source"`
			Budget     int    `json:"budget_tokens"`
			Next       int    `json:"next_tokens"`
			NextSource string `json:"next_source"`
			To         int    `json:"to_tokens"`
			From       int    `json:"from_tokens"`
			Reason     string `json:"reason"`
			Floor      int    `json:"floor_tokens"`
		}
		if json.Unmarshal(line, &rec) != nil {
			continue
		}
		switch rec.Msg {
		case "librarian: context window derived":
			w.Tokens, w.Source, w.Derived = rec.Tokens, rec.Source, true
			w.Learned, w.LearnedSource = rec.Tokens, rec.Source
		case "librarian: no answer at this budget; asking again with less":
			w.Steps = append(w.Steps, WindowStep{Msg: rec.Msg, From: rec.Budget, To: rec.Next, ToSource: rec.NextSource, Reason: rec.Reason})
			w.Learned, w.LearnedSource = rec.Next, rec.NextSource
		case "librarian: answered after reducing the budget; capping it for this backend":
			w.Steps = append(w.Steps, WindowStep{Msg: rec.Msg, From: rec.From, To: rec.To, ToSource: "capped", Reason: rec.Reason})
		case "librarian: no answer at any budget down to the floor":
			w.Steps = append(w.Steps, WindowStep{Msg: rec.Msg, From: rec.Floor, To: rec.Floor, Reason: rec.Reason, AtFloorEnd: true})
		}
	}
	return w, sc.Err()
}

// AttachSearches sets each ask call's librarian searches: those whose log time falls inside the call.
func AttachSearches(runs []Run, searches []LibrarianSearch) {
	for ri := range runs {
		for ci := range runs[ri].Calls {
			c := &runs[ri].Calls[ci]
			if c.Tool != ToolAsk || c.Ask == nil {
				continue
			}
			for _, s := range searches {
				if !s.At.Before(c.StartedAt) && !s.At.After(c.EndedAt) {
					c.Ask.Searches = append(c.Ask.Searches, s.Query)
				}
			}
		}
	}
}

// Standing is where one needed document stood for one librarian search.
type Standing struct {
	Task      string `json:"task"`
	Arm       Arm    `json:"arm"`
	Trial     int    `json:"trial"`
	AskSeq    int    `json:"ask_seq"`
	Question  string `json:"question"`
	Search    string `json:"librarian_search"`
	Needed    string `json:"needed"`
	Rows      int    `json:"rows"`
	Place     int    `json:"place"`    // 1-based among the rows; 0 = outside the rows
	InReading bool   `json:"in_read"`  // among the places read without being asked
	ReadFirst int    `json:"read_cut"` // how many places are read
	Where     string `json:"where"`    // read | listed | below the cut | outside the candidates | search error
	PoolPlace int    `json:"pool_place,omitempty"`
	Err       string `json:"error,omitempty"`
}

// Replay asks the store, for every ask call that fell short, what its librarian searches ranked.
//
// Two stores are opened one after the other over the same data (a store holds its databases open, so two
// cannot be open at once): the first is configured as the server is, judge included, and answers the
// searches; the second has no judge and answers the pool probe.
func Replay(ctx context.Context, openJudged, openFused func() (*storage.FSGitStorage, error), runs []Run, tasks map[string]Task) ([]Standing, error) {
	s, err := openJudged()
	if err != nil {
		return nil, err
	}
	out := []Standing{}
	places := librarian.AutoReadPlaces()
	limit := libbench.RankLimit()
	type pending struct {
		st   Standing
		task Task
		q    string
	}
	var later []pending
	for _, r := range runs {
		t := tasks[r.Task]
		for _, c := range r.Calls {
			if c.Tool != ToolAsk || c.Ask == nil {
				continue
			}
			var in struct {
				Question string `json:"question"`
				Band     string `json:"band"`
			}
			_ = json.Unmarshal(c.Input, &in)
			lvl, _, missed, _ := judgeAsk(c.Ask, t.Needed)
			if lvl == LevelYes {
				continue
			}
			for _, q := range c.Ask.Searches {
				res, err := s.SearchFilesForAnswer(ctx, t.Namespace, t.Project, q, "content", limit, "", "", search.Band(in.Band), places, nil)
				read := map[int]bool{}
				for _, i := range res.Reading {
					read[i] = true
				}
				for _, n := range missed {
					st := Standing{Task: r.Task, Arm: r.Arm, Trial: r.Trial, AskSeq: c.Seq, Question: in.Question, Search: q, Needed: n,
						Rows: len(res.Matches), ReadFirst: len(res.Reading)}
					if err != nil {
						st.Where, st.Err = "search error", err.Error()
						out = append(out, st)
						continue
					}
					for i, m := range res.Matches {
						if NormPath(m.Path) == NormPath(n) {
							st.Place, st.InReading = i+1, read[i]
							break
						}
					}
					switch {
					case st.Place > 0 && st.InReading:
						st.Where = "read"
					case st.Place > 0:
						st.Where = "listed"
					default:
						st.Where = "outside the rows"
						later = append(later, pending{st: st, task: t, q: q})
						continue
					}
					out = append(out, st)
				}
			}
		}
	}
	_ = s.Close()
	// The pool probe: no judge, a wide limit.
	if len(later) > 0 {
		f, err := openFused()
		if err != nil {
			return out, err
		}
		defer f.Close()
		for _, p := range later {
			st := p.st
			res, err := f.SearchFilesForAnswer(ctx, p.task.Namespace, p.task.Project, p.q, "content", 5000, "", "", search.Band(""), 0, nil)
			if err != nil {
				st.Where, st.Err = "outside the rows", err.Error()
				out = append(out, st)
				continue
			}
			st.Where = "outside the candidates"
			for i, m := range res.Matches {
				if NormPath(m.Path) == NormPath(st.Needed) {
					st.PoolPlace, st.Where = i+1, "below the cut"
					break
				}
			}
			out = append(out, st)
		}
	}
	return out, nil
}
