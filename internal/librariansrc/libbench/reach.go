package libbench

// The check this package makes: for a question with known answering documents, were they among
// the rows semantic search returned for it, and at what place.
//
// RunReach builds the case's corpus exactly as every other fixture here is built, puts the
// question to the search the way the product's ask_the_librarian does (librarian.Search - the
// search tool's own dispatch, once, with the question), and reads the answer off the rows by
// machine. Nothing in it is written by a model and no prose is graded.

import (
	"context"
	"time"

	"github.com/sopranoworks/shoka/pkg/librarian"
)

// ReachRow is one row of the search's result: its place in the ranking (1-based), the document,
// the marker it was handed and whether its text is a read of the document or only the snippet
// the row matched with.
type ReachRow struct {
	Place  int    `json:"place"`
	Path   string `json:"path"`
	Marker string `json:"marker"`
	Status string `json:"status"` // read | listed
	Chars  int    `json:"chars"`
}

// Standing is where one document the case names stands among the rows: Place is its 1-based
// place, or 0 when it is not among them, and Status is the row's.
type Standing struct {
	Path   string `json:"path"`
	Place  int    `json:"place"`
	Status string `json:"status,omitempty"`
}

// ReachRecord is the record of one check.
type ReachRecord struct {
	Config           Config `json:"config"`
	Case             string `json:"case"`
	Question         string `json:"question"`
	QuestionSeed     uint64 `json:"question_seed"`
	QuestionSeedFrom string `json:"question_seed_from"`

	// Corpus is the fixture this check ran on, stated per check rather than assumed from the
	// case name.
	Corpus TrialCorpus `json:"corpus"`

	Rows []ReachRow `json:"rows"`
	// Needed is where each document that answers the question stands, in the case's order.
	Needed []Standing `json:"needed"`
	// Decoys is where each document that resembles the answer stands.
	Decoys []Standing `json:"decoys,omitempty"`

	// Unindexed is how many documents the meaning half of the search did not hold.
	Unindexed int `json:"unindexed,omitempty"`
	// Rerank is what the check's search did with the ranking judge: how often it was asked, how
	// often it would not answer, and the last cause. See judgewatch.go.
	Rerank JudgeOutcome `json:"rerank"`
	// Degraded, DegradeNotice and DegradeCause are the search's own degrade facts: whether the
	// meaning half ran, the reader-facing notice, and the derivation's own error behind it.
	Degraded      bool   `json:"degraded,omitempty"`
	DegradeNotice string `json:"degrade_notice,omitempty"`
	DegradeCause  string `json:"degrade_cause,omitempty"`

	WallMS   int64  `json:"wall_ms"`
	Excluded bool   `json:"excluded"` // environmental (setup, backend, timeout) - not a result
	Error    string `json:"error"`
}

// Reached reports whether every document the case names as answering the question is among the
// rows. A check that was excluded reached nothing.
func (r ReachRecord) Reached() bool {
	if r.Excluded || len(r.Needed) == 0 {
		return false
	}
	for _, n := range r.Needed {
		if n.Place == 0 {
			return false
		}
	}
	return true
}

// Missed are the needed documents that are not among the rows.
func (r ReachRecord) Missed() []string {
	var out []string
	for _, n := range r.Needed {
		if n.Place == 0 {
			out = append(out, n.Path)
		}
	}
	return out
}

// RunReach builds the case's corpus, asks the search its question and reads where the needed
// documents stand. A failure of the environment (the corpus would not build, the index would
// not finish, the endpoint went away) is recorded Excluded rather than scored as a miss.
func RunReach(ctx context.Context, cfg Config, c Case) ReachRecord {
	return RunReachWithStandIn(ctx, cfg, c, StandIn{})
}

// RunReachWithStandIn is RunReach with the model-facing dependencies supplied (StandIn).
func RunReachWithStandIn(ctx context.Context, cfg Config, c Case, in StandIn) ReachRecord {
	rec := ReachRecord{Config: cfg, Case: c.Name()}
	rec.Question, rec.QuestionSeed, rec.QuestionSeedFrom = trialQuestion(cfg, c)

	env, err := buildTrialEnv(ctx, cfg, c, in)
	if err != nil {
		return reachExcluded(rec, err.Error())
	}
	defer env.close()
	rec.Corpus = env.manifest
	if err := env.installJudge(cfg, in); err != nil {
		return reachExcluded(rec, "judge: "+err.Error())
	}
	return env.reach(ctx, rec, c)
}

// reach asks the question of an environment that is already built and fills the record.
func (e *trialEnv) reach(ctx context.Context, rec ReachRecord, c Case) ReachRecord {
	root, err := e.s.ProjectPath(benchNS, benchProject)
	if err != nil {
		return reachExcluded(rec, "project path: "+err.Error())
	}
	start := time.Now()
	found, serr := librarian.Search(ctx, librarian.Request{
		Question:       rec.Question,
		Root:           root,
		IgnorePatterns: []string{".shoka*"},
		Corpus:         e.corpus,
	})
	rec.WallMS = time.Since(start).Milliseconds()
	if serr != nil {
		return reachExcluded(rec, "search: "+serr.Error())
	}
	rec.Unindexed = found.Unindexed
	for i, p := range found.Passages {
		rec.Rows = append(rec.Rows, ReachRow{
			Place: i + 1, Path: p.Path, Marker: p.Marker, Status: string(p.Status), Chars: len(p.Text),
		})
	}
	rec.Needed = standings(rec.Rows, c.Needed())
	rec.Decoys = standings(rec.Rows, c.Decoys())
	rec.Rerank = e.judge.Outcome()
	if degraded, notice, cause := e.corpus.DegradedLastSearch(); degraded {
		rec.Degraded, rec.DegradeNotice = degraded, notice
		if cause != nil {
			rec.DegradeCause = cause.Error()
		}
	}
	return rec
}

// standings is where each named document stands among the rows.
func standings(rows []ReachRow, paths []string) []Standing {
	var out []Standing
	for _, p := range paths {
		s := Standing{Path: p}
		for _, r := range rows {
			if r.Path == p {
				s.Place, s.Status = r.Place, r.Status
				break
			}
		}
		out = append(out, s)
	}
	return out
}

func reachExcluded(rec ReachRecord, why string) ReachRecord {
	rec.Excluded = true
	rec.Error = why
	return rec
}
