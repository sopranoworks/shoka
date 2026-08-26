package libbench

// The question a trial asks, drawn at runtime — and the record of the ones that failed.
//
// `principles/gate-test-acceptance.md` §9 and §10, unmet since 2026-07-08:
//
//	 9. Search queries are randomized at runtime — not fixed strings the coder can
//	    tune against
//	10. Queries that fail are collected in a regression file and loaded as additional
//	    test cases on subsequent runs
//
// # What §9 is protecting against
//
// Every case carried ONE question, written into the source beside the corpus and the
// rubric by the same hand. Nothing stops that arrangement from being tuned until it
// passes: a phrase added to a corpus document, a word dropped from the question, a
// rubric alternative widened — each of them invisible in a green run, and each of them
// making the gate a statement about one string rather than about whether the product
// answers the question. §11's stop-word list and the "fuzzy tolerance" reverted with it
// (`819105e`, reverted `d9260e1`) are what that looks like when it happens.
//
// A single fixed question is also a much weaker measurement than it appears. "When was
// the build tool's setup procedure added to the project documentation?" shares four
// content words with the needle, so retrieval succeeds partly because the question was
// written next to the answer.
//
// # What is randomized, over what
//
// A case declares a FAMILY of phrasings of its own question (Paraphrased below). One is
// drawn per trial from a seed that is not written into the source:
//
//   - The seed is drawn at RUNTIME, from the clock, unless SHOKA_BENCH_QUESTION_SEED
//     names one — which exists so a run that found something can be repeated exactly.
//   - The seed and the drawn phrasing are both recorded on the TrialRecord, so a result
//     says what it asked and a reader can reproduce it. A randomization that cannot be
//     replayed is not a measurement, it is noise.
//   - A caller that needs one specific phrasing passes it (Config.Question). The moved
//     wiring gates do NOT do that: they run the WHOLE family and assert on every member,
//     which is stronger than a fixed string and still deterministic.
//
// # How a rubric element survives a question it did not know in advance
//
// Because no element is about the question. A subject element asks whether the answer
// carries what a particular corpus document says, and that document says the same thing
// however the question was phrased; the object elements read the provenance, the
// citations and the trace, which are facts about the run. What a phrasing CAN change is
// retrieval — whether the answering document is reached at all — and that is a property
// of the fixture, so it is measured rather than assumed:
// TestEveryPhrasingReachesTheDocumentsItsRubricIsAbout runs every phrasing of every
// family through the real retrieval path and requires each of the case's declared
// element subjects to be reached.
//
// That check is what makes adding a phrasing safe and makes tuning one hard: a phrasing
// bent towards the corpus still has to pass beside its siblings, and a corpus bent
// towards one phrasing breaks the others.

import (
	"encoding/json"
	"fmt"
	"hash/fnv"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Paraphrased is a Case that states more than one phrasing of its question.
//
// A case that does not implement it has a family of one — its Question() — and that is
// reported as such rather than silently read as randomized.
type Paraphrased interface {
	// Paraphrases are ALTERNATIVE phrasings of Question(), which is not repeated here.
	// Each must be a phrasing of the SAME question: it asks for the same fact, of the
	// same documents, and the case's rubric grades it unchanged.
	Paraphrases() []string
}

// QuestionFamily is every phrasing of a case's question, canonical one first.
func QuestionFamily(c Case) []string {
	out := []string{c.Question()}
	if p, ok := c.(Paraphrased); ok {
		out = append(out, p.Paraphrases()...)
	}
	return out
}

// DrawQuestion picks one phrasing of a case's question from a seed, and returns it with
// its index in the family.
//
// The seed is mixed with the case NAME so that one seed does not select the same
// position in every family — a sweep over eight cases at one seed would otherwise be
// eight first phrasings, which is a fixed string wearing a seed's clothes.
func DrawQuestion(c Case, seed uint64) (string, int) {
	fam := QuestionFamily(c)
	h := fnv.New64a()
	_, _ = h.Write([]byte(c.Name()))
	mixed := h.Sum64() ^ seed
	// A 64-bit multiplicative mix (splitmix64's finaliser), so adjacent seeds do not
	// select adjacent members.
	mixed ^= mixed >> 30
	mixed *= 0xbf58476d1ce4e5b9
	mixed ^= mixed >> 27
	mixed *= 0x94d049bb133111eb
	mixed ^= mixed >> 31
	i := int(mixed % uint64(len(fam)))
	return fam[i], i
}

// QuestionSeedEnv names the seed for a reproduction run. It is READ and never written:
// a seed a process sets for itself is the fixed string this criterion exists to remove.
const QuestionSeedEnv = "SHOKA_BENCH_QUESTION_SEED"

// RuntimeQuestionSeed is the seed a run draws with, and where it came from.
//
// From the clock unless the environment names one. Not from a package-level rand source:
// two trials in one process would then draw from a sequence, and a reader of one record
// could not repeat that record alone.
func RuntimeQuestionSeed() (uint64, string) {
	if v := strings.TrimSpace(os.Getenv(QuestionSeedEnv)); v != "" {
		if n, err := strconv.ParseUint(v, 0, 64); err == nil {
			return n, QuestionSeedEnv
		}
	}
	return uint64(time.Now().UnixNano()), "clock"
}

// --- §10: the regression file ------------------------------------------------------

// RegressionFile is where a question that failed is recorded, relative to the package.
//
// It is COMMITTED, and that is the criterion: "collected in a regression file and loaded
// as additional test cases on subsequent runs". A failure held only in a run's output is
// a failure the next run does not know about, and the whole point of drawing a phrasing
// at runtime is that some phrasing will one day be worse than the one the coder wrote.
// Recording it makes it a permanent member of that case's family.
const RegressionFile = "testdata/failed-questions.json"

// FailedQuestion is one recorded failure: which case, which phrasing, and what the run
// could say about it.
//
// It carries no rate and no count. `manifest/never.md`: a thing that happens on some runs
// and not others at temperature 0 is not a rare event, it is an undetermined one — so what
// is recorded is that this phrasing failed once, which is enough to make it a test case.
type FailedQuestion struct {
	Case     string `json:"case"`
	Question string `json:"question"`
	// Seed is the seed the phrasing was drawn with, so the run can be repeated.
	Seed uint64 `json:"seed"`
	// FirstSeen is the day it was recorded, as an operator would date it.
	FirstSeen string `json:"first_seen"`
	// Failed names the rubric elements that were false, sorted, so a reader knows what
	// went wrong without re-running it.
	Failed []string `json:"failed"`
}

// LoadRegressions reads the regression file. A missing file is an empty set and not an
// error: the file is created by the first failure, and a tree that has never recorded one
// is the ordinary state.
func LoadRegressions(dir string) ([]FailedQuestion, error) {
	data, err := os.ReadFile(filepath.Join(dir, RegressionFile))
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []FailedQuestion
	if err := json.Unmarshal(data, &out); err != nil {
		return nil, fmt.Errorf("%s: %w", RegressionFile, err)
	}
	return out, nil
}

// RecordRegression adds a failure to the file, in place, and reports whether it was new.
//
// Keyed on (case, question): the same phrasing failing again is the same test case, and a
// file that grew a row per run would be a counter, which is the thing that must not be
// recorded.
func RecordRegression(dir string, f FailedQuestion) (bool, error) {
	held, err := LoadRegressions(dir)
	if err != nil {
		return false, err
	}
	for _, h := range held {
		if h.Case == f.Case && h.Question == f.Question {
			return false, nil
		}
	}
	sort.Strings(f.Failed)
	held = append(held, f)
	sort.Slice(held, func(i, j int) bool {
		if held[i].Case != held[j].Case {
			return held[i].Case < held[j].Case
		}
		return held[i].Question < held[j].Question
	})
	data, err := json.MarshalIndent(held, "", "  ")
	if err != nil {
		return false, err
	}
	path := filepath.Join(dir, RegressionFile)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return false, err
	}
	return true, os.WriteFile(path, append(data, '\n'), 0o644)
}

// RegressionQuestions is the recorded phrasings for one case, which subsequent runs load
// as additional members of its family.
func RegressionQuestions(held []FailedQuestion, caseName string) []string {
	var out []string
	for _, h := range held {
		if h.Case == caseName {
			out = append(out, h.Question)
		}
	}
	sort.Strings(out)
	return out
}

// FailedElements is the rubric elements a grade recorded as false, sorted. It is what a
// regression row records, so the row says what went wrong rather than only that something
// did.
func FailedElements(g Grade) []string {
	var out []string
	for k, v := range g.Details {
		if !v {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}
