package librariansrc_test

// Material where retrieval cannot do its job (directive 2026-10-18-where-retrieval-fails, 3)
//
// The questions of the earlier sets were taken where retrieval already had the answer in the first
// three for 93% of them, so no ranker could be shown to add anything. This diagnostic MAKES material
// where retrieval has a reason to fail, five kinds, with the configured chat model (not a ranker
// under test) at temperature 0, every prompt and output kept in chat.jsonl exactly as the previous
// directive's generator kept them (genChat), so a stopped run resumes and a re-run asks nothing it
// has been asked.
//
//	1  the latest fix      three notes about the same defect of one component, in three directories,
//	                       a seeded permutation of the order in which they were filed. Variant "text":
//	                       the date is a line of the text (and the order of writing says nothing).
//	                       Variant "commit": no date anywhere; the three are written in three rounds,
//	                       oldest first, so only the commit instant says which is latest.
//	                       Question: "What is the latest fix for the <defect> in the <component>?"
//	2  dense               the 210 SQuAD paragraphs of 15 articles; the question is answered by one
//	                       paragraph and by none of its siblings.
//	3  not the words       a third of the short wikipedia articles; the question uses none of the
//	                       content words of the evidence sentence or of the title, and BM25 over the
//	                       corpus does not place the document first.
//	4  across languages    4a: a Japanese question over an English article; 4b: an English question over
//	                       the Japanese translation of an article (the English original is taken out of
//	                       the corpus of the set).
//	5  a detail deep in    a QuALITY article (eight windows of its second half) or a long wikipedia
//	   a long document     article (top quarter of the lengths): a question about a detail that the
//	                       window states and the document is not about; its evidence lies in the
//	                       second half of the document.
//
// The checks are the previous directive's, where they apply: grounded (the evidence is a verbatim
// sentence of the text and the answer is inside it), self-contained, answerable (the model, given the
// text and the question, gives an answer a second call judges to state the reference fact), only here
// (BM25 competitors judged by the model; not done for kind 4, whose languages BM25 cannot compare,
// nor for kind 1, which is constructed). NOTHING HERE LOOKS AT A RANKER OR AT THE EMBEDDER: what is
// kept does not depend on either.
//
// The sources are partitioned by position before anything is generated: the wikipedia articles in path
// order, those of the top quarter of lengths to kind 5, the rest by index modulo three to kinds 3, 4a
// and 4b. The query the librarian's model would issue for each question is captured here too (the first
// search of a librarian run against a corpus that records it and stops the run), in libquery.jsonl.
//
// Entered by name (the head refuses the hermetic scope):
//
//	TMPDIR=<root holding shoka-*-cache> SHOKA_WF_OUT=<dir> \
//	shoka-test -scope diag -diag TestDiagGenerateFailureMaterial -i-understand-this-reaches-a-backend

import (
	"context"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"math/rand"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/sopranoworks/shoka/internal/librariansrc/libbench"
	"github.com/sopranoworks/shoka/pkg/librarian"
	"github.com/sopranoworks/shoka/pkg/librarian/llm"
)

// ---- the prompts (every one is kept in chat.jsonl with its output) -------------------------------

const wfPromptDense = `You are writing one test question for a document search benchmark.

Below is ONE document, then several other documents about the same subject. Write ONE question that:
1. is answered by a specific fact that the FIRST document states, and that none of the other documents states: it must be about a detail the others do not give;
2. a person could ask without having seen any of the documents and that is understood on its own: it must not say "the document", "the passage", "the article", "the text", "the page", or point at anything as "mentioned above";
3. does NOT copy the first document's wording: do not reuse any run of three or more consecutive words of it; describe what it is about in your own words;
4. asks for one short fact: a name, a number, a date, a place, or a reason in a few words.

Reply with a single JSON object and nothing else:
{"question": "...", "answer": "<the short answer, copied exactly as the first document states it>", "evidence": "<the one sentence of the first document that states the answer, copied exactly>"}

FIRST DOCUMENT:
<<<
%s
>>>

OTHER DOCUMENTS:
%s`

const wfPromptFact = `Below is ONE document. Choose one specific fact that it states: a name, a number, a date, a place, or a reason in a few words. Reply with a single JSON object and nothing else:
{"answer": "<the short answer, copied exactly as the document states it>", "evidence": "<the one sentence of the document that states it, copied exactly>"}

DOCUMENT:
<<<
%s
>>>`

const wfPromptParaphrase = `You are writing one test question for a document search benchmark.

Below is ONE document and one fact it states. Write ONE question whose answer is that fact, that:
1. a person could ask without having seen the document and that is understood on its own: it must not say "the document", "the passage", "the article", "the text", "the page", or point at anything as "mentioned above";
2. does not use ANY of these words, in any form or case: %s
3. describes what it asks about in other words (what kind of thing it is, what it does, where, when, whom it concerns) instead of naming it;
4. asks for one short fact.

Reply with a single JSON object and nothing else:
{"question": "..."}

FACT (the answer): %s
SENTENCE STATING IT: %s

DOCUMENT:
<<<
%s
>>>`

const wfPromptJapanese = `You are writing one test question for a document search benchmark.

Below is ONE document in English. Write ONE question IN JAPANESE that:
1. is answered by a specific fact that this document states - nothing you would have to infer or look up elsewhere;
2. a person could ask without having seen the document and that is understood on its own: it must not point at "this document", "this article" or "the text" (この文書、この記事、本文、上記);
3. asks for one short fact: a name, a number, a date, a place, or a reason in a few words.

Reply with a single JSON object and nothing else. The answer and the evidence stay in English, copied exactly from the document:
{"question": "<the question in Japanese>", "answer": "<the short answer, copied exactly as the document states it>", "evidence": "<the one sentence of the document that states the answer, copied exactly>"}

DOCUMENT:
<<<
%s
>>>`

const wfPromptTranslate = `Translate the document below into Japanese. Keep every fact, name, number and date. Reply with the translation only, nothing before or after it.

DOCUMENT:
<<<
%s
>>>`

const wfPromptDeep = `You are writing one test question for a document search benchmark.

Below is an EXCERPT from deep inside a long document. Write ONE question that:
1. is answered by a specific detail that the excerpt states - a minor detail it mentions, not what the whole document is about;
2. a person could ask without having seen the document and that is understood on its own: it must not say "the document", "the passage", "the excerpt", "the article", "the text", "the story", or point at anything as "mentioned above";
3. does NOT copy the excerpt's wording: do not reuse any run of three or more consecutive words of it; describe what it is about in your own words;
4. asks for one short fact: a name, a number, a date, a place, or a reason in a few words.

Reply with a single JSON object and nothing else:
{"question": "...", "answer": "<the short answer, copied exactly as the excerpt states it>", "evidence": "<the one sentence of the excerpt that states the answer, copied exactly>"}

EXCERPT:
<<<
%s
>>>`

const wfRewriteForbidden = `Your question uses words that are not allowed: %s.

Rewrite the question so that none of the forbidden words appears in it, and describe the subject in other words. Reply with the single JSON object again, in the same form.`

const wfPromptNotes = `You are writing test documents for a document search benchmark. Write three short status notes, each from a different team, about the SAME defect of ONE component of a software system. The system's area: %s. %s

Note 1 says the defect was fixed, and how. Note 2 says the defect came back and was fixed again, by a different change. Note 3 says it came back once more and was fixed again, by a third change. Each note is 40 to 70 words, and each names the component and the defect in exactly the same words. No note may contain a date, a version number, a year, or the words "first", "second", "third", "latest", "newest" or "earlier".

Reply with a single JSON object and nothing else:
{"component": "<two to four words naming the component>", "defect": "<three to six words naming the defect as a noun phrase, not a sentence>", "notes": ["<note 1>", "<note 2>", "<note 3>"]}`

const wfPromptNotesSix = `You are writing test documents for a document search benchmark. Write six short status notes, each from a different team, about the SAME defect of ONE component of a software system. The system's area: %s. %s

Note 1 says the defect was fixed, and how. Each of notes 2 to 6 says the defect came back and was fixed again, by a different change than any earlier note describes. Each note is 40 to 60 words, and each names the component and the defect in exactly the same words. No note may contain a date, a version number, a year, or the words "first", "second", "third", "latest", "newest" or "earlier".

Reply with a single JSON object and nothing else:
{"component": "<two to four words naming the component>", "defect": "<three to six words naming the defect as a noun phrase, not a sentence>", "notes": ["<note 1>", "<note 2>", "<note 3>", "<note 4>", "<note 5>", "<note 6>"]}`

const wfNotesAvoid = `The component must NOT be any of these, which already exist: %s.`

var (
	wfJaMeta  = regexp.MustCompile(`この(文書|記事|文章|ドキュメント|ページ|本文)|本文|上記|前述|以下の文`)
	wfWordRe  = regexp.MustCompile(`[\p{L}\p{N}]+`)
	wfSlugRe  = regexp.MustCompile(`[^a-z0-9]+`)
	wfNoDates = regexp.MustCompile(`(?i)\b(19|20)\d\d\b|\bv?\d+\.\d+(\.\d+)?\b|\b(first|second|third|latest|newest|earlier)\b`)
)

var wfStopWords = func() map[string]bool {
	m := map[string]bool{}
	for _, w := range strings.Fields(`a about above after again against all also am an and any are as at be because been before being below between both but by can could did do does doing down during each few for from further had has have having he her here hers him his how i if in into is it its itself just me more most my no nor not now of off on once only or other our out over own same she should so some such than that the their them then there these they this those through to too under until up very was we were what when where which while who whom why will with would you your whose one two three four five six seven eight nine ten first second new many much used use`) {
		m[w] = true
	}
	return m
}()

// ---- the material ---------------------------------------------------------------------------------

type wfDoc struct {
	Path    string `json:"path"`
	Content string `json:"content"`
	Kind    string `json:"kind"`
	Source  string `json:"source,omitempty"` // the dataset document a translation was made from
	// Round is the commit round the document is written in, 0 being with the dataset's own documents.
	Round int    `json:"round"`
	Date  string `json:"date,omitempty"` // kind 1: the date the note stands for, YYYY-MM-DD
}

type wfQuestion struct {
	ID       string   `json:"id"`
	Kind     string   `json:"kind"`
	Variant  string   `json:"variant,omitempty"`
	Query    string   `json:"query"`
	LibQuery string   `json:"librarian_query,omitempty"`
	Answers  []string `json:"answers"`
	Group    []string `json:"group,omitempty"` // kind 1: the three notes, oldest first
	Latest   string   `json:"latest,omitempty"`
}

type wfAttempt struct {
	ID       string `json:"id"`
	Kind     string `json:"kind"`
	Path     string `json:"path"`
	Status   string `json:"status"`
	Reason   string `json:"reason,omitempty"`
	Question string `json:"question,omitempty"`
	Answer   string `json:"answer,omitempty"`
	Evidence string `json:"evidence,omitempty"`
	Rewrites int    `json:"rewrites,omitempty"`
	Own      string `json:"own_answer,omitempty"`
	Same     string `json:"same_fact,omitempty"`
	BM25At   int    `json:"bm25_rank_of_own,omitempty"`
	Others   int    `json:"others_judged,omitempty"`
}

type wfMaterial struct {
	Version   int          `json:"version"`
	About     string       `json:"about"`
	Model     string       `json:"model"`
	Removed   []string     `json:"removed"` // dataset documents taken out of the corpus (translated for 4b)
	Docs      []wfDoc      `json:"docs"`
	Questions []wfQuestion `json:"questions"`
}

// wfSpec is one generation job.
type wfSpec struct {
	ID, Kind, Path string
	Text           string // what the question is generated from and grounded in
	Whole          string // the document in the corpus (Text when empty)
	Prompt         string // the first message
	Fixed          *struct{ Answer, Evidence string }
	Forbid         map[string]bool
	Echo           bool    // refuse a run of three words shared with Whole
	Others         bool    // judge the BM25 competitors
	Ja             bool    // the question is Japanese
	MinPos         float64 // the evidence must start at or after this fraction of Whole (0 = no rule)
	Strict         bool
}

func wfContentWords(s string) map[string]bool {
	out := map[string]bool{}
	for _, w := range wfWordRe.FindAllString(strings.ToLower(s), -1) {
		if len([]rune(w)) >= 3 && !wfStopWords[w] {
			out[w] = true
		}
	}
	return out
}

func wfSortedKeys(m map[string]bool) []string {
	o := make([]string, 0, len(m))
	for k := range m {
		o = append(o, k)
	}
	sort.Strings(o)
	return o
}

// wfMake generates and checks one question. It returns the attempt; a kept attempt has Status "kept".
func wfMake(ctx context.Context, t *testing.T, g *genChat, bm *genBM25, index map[string]int, docs []libbench.PassageDoc, sp wfSpec) wfAttempt {
	a := wfAttempt{ID: sp.ID, Kind: sp.Kind, Path: sp.Path}
	whole := sp.Whole
	if whole == "" {
		whole = sp.Text
	}
	drop := func(why string) wfAttempt { a.Status, a.Reason = "dropped", why; return a }
	conv := []genMsg{{"user", sp.Prompt}}
	var gen struct{ Question, Answer, Evidence string }
	for try := 0; ; try++ {
		kind := "generate"
		if try > 0 {
			kind = fmt.Sprintf("rewrite%d", try)
		}
		raw, err := g.askMsgs(ctx, kind, sp.ID, conv, 1024)
		if err != nil {
			t.Fatalf("DIAG FAIL: %s: %v", sp.ID, err)
		}
		gen = struct{ Question, Answer, Evidence string }{}
		if err := genJSON(raw, &gen); err != nil || strings.TrimSpace(gen.Question) == "" {
			return drop("generation did not give a question as JSON")
		}
		var bad []string
		var again string
		if sp.Echo {
			if run, words := genLongestRun(gen.Question, whole); run >= 3 {
				bad = words
				again = fmt.Sprintf(genRewritePrompt, strings.Join(words, " "))
			}
		}
		if len(sp.Forbid) > 0 {
			used := map[string]bool{}
			for _, w := range genTokens(gen.Question) {
				if sp.Forbid[w] {
					used[w] = true
				}
			}
			if len(used) > 0 {
				bad = wfSortedKeys(used)
				again = fmt.Sprintf(wfRewriteForbidden, strings.Join(bad, ", "))
			}
		}
		if len(bad) == 0 {
			break
		}
		a.Question = strings.TrimSpace(gen.Question)
		if try == 2 {
			return drop("the question still repeats words it may not use after two rewrites")
		}
		conv = append(conv, genMsg{"assistant", raw}, genMsg{"user", again})
		a.Rewrites = try + 1
	}
	a.Question = strings.TrimSpace(gen.Question)
	if sp.Fixed != nil {
		a.Answer, a.Evidence = sp.Fixed.Answer, sp.Fixed.Evidence
	} else {
		a.Answer, a.Evidence = strings.TrimSpace(gen.Answer), strings.TrimSpace(gen.Evidence)
	}
	if sp.Ja {
		if wfJaMeta.MatchString(a.Question) {
			return drop("the question points at the document")
		}
		if !strings.HasSuffix(a.Question, "?") && !strings.HasSuffix(a.Question, "？") {
			return drop("the question is not a question")
		}
	} else {
		if genMetaWords.MatchString(a.Question) {
			return drop("the question points at the document")
		}
		if !strings.HasSuffix(a.Question, "?") {
			return drop("the question is not a question")
		}
	}
	text := genFold(sp.Text)
	if a.Evidence == "" || !strings.Contains(text, genFold(a.Evidence)) {
		return drop("the evidence is not a verbatim sentence of the document")
	}
	if a.Answer == "" || !strings.Contains(genFold(a.Evidence), genFold(a.Answer)) {
		return drop("the answer is not inside the evidence")
	}
	if sp.MinPos > 0 {
		at := strings.Index(genFold(whole), genFold(a.Evidence))
		if at < 0 || float64(at) < sp.MinPos*float64(len(genFold(whole))) {
			return drop("the evidence is not in the second half of the document")
		}
	}
	own, err := g.ask(ctx, "own", sp.ID, fmt.Sprintf(genOwnPrompt, a.Question, strings.TrimSpace(sp.Text)), 256)
	if err != nil {
		t.Fatalf("DIAG FAIL: %s: %v", sp.ID, err)
	}
	a.Own = strings.TrimSpace(own)
	if strings.Contains(strings.ToUpper(a.Own), "NOT STATED") || a.Own == "" {
		return drop("the model cannot answer it from the document")
	}
	same, err := g.ask(ctx, "same", sp.ID, fmt.Sprintf(genSamePrompt, a.Question, a.Answer, a.Own), 16)
	if err != nil {
		t.Fatalf("DIAG FAIL: %s: %v", sp.ID, err)
	}
	a.Same = genVerdict(same)
	if a.Same != "YES" {
		return drop("the model's answer from the document is not the reference answer (" + a.Same + ")")
	}
	if sp.Others {
		ranked := bm.rank(a.Question)
		own1, ok := index[sp.Path]
		foldAns := genFold(a.Answer)
		rank := 0
		for pos, di := range ranked {
			if ok && di == own1 {
				a.BM25At = pos + 1
				continue
			}
			rank++
			if rank > 20 {
				continue
			}
			switch {
			case rank <= 5:
			case strings.Contains(genFold(docs[di].Content), foldAns):
			default:
				continue
			}
			v, err := g.ask(ctx, "others", sp.ID+"|"+bm.paths[di], fmt.Sprintf(genOthersPrompt, a.Question, strings.TrimSpace(docs[di].Content)), 16)
			if err != nil {
				t.Fatalf("DIAG FAIL: %s vs %s: %v", sp.ID, bm.paths[di], err)
			}
			a.Others++
			switch genVerdict(v) {
			case "YES":
				return drop("another document states the answer")
			case "NO":
			default:
				return drop("a check against another document was not answered YES or NO")
			}
		}
		if sp.Strict && a.BM25At == 1 {
			return drop("BM25 places the document first")
		}
	}
	a.Status = "kept"
	return a
}

// wfWindow cuts [from, from+n) runes of s at line boundaries.
func wfWindow(s string, fromFrac float64, n int) string {
	r := []rune(s)
	from := int(float64(len(r)) * fromFrac)
	if from+n > len(r) {
		from = len(r) - n
	}
	if from < 0 {
		from = 0
	}
	end := from + n
	if end > len(r) {
		end = len(r)
	}
	w := string(r[from:end])
	if from > 0 {
		if i := strings.Index(w, "\n"); i >= 0 && i < len(w)/3 {
			w = w[i+1:]
		}
	}
	if end < len(r) {
		if i := strings.LastIndex(w, "\n"); i > len(w)*2/3 {
			w = w[:i]
		}
	}
	return strings.TrimSpace(w)
}

func wfHash(s string) uint32 { h := fnv.New32a(); h.Write([]byte(s)); return h.Sum32() }

// wfLibrarianProbe records the first search a librarian run issues and ends the run there.
type wfLibrarianProbe struct {
	cancel context.CancelFunc
	query  string
}

func (p *wfLibrarianProbe) Search(_ context.Context, query string, _ int) ([]librarian.Hit, error) {
	if p.query == "" {
		p.query = query
	}
	p.cancel()
	return nil, fmt.Errorf("probe: the first search is all that is wanted")
}
func (p *wfLibrarianProbe) Read(context.Context, string, int, int) ([]byte, error) {
	return nil, fmt.Errorf("probe: nothing to read")
}
func (p *wfLibrarianProbe) List(context.Context, string) ([]librarian.Entry, error) { return nil, nil }
func (p *wfLibrarianProbe) Identify(context.Context, string, librarian.Hints) ([]string, error) {
	return nil, nil
}

// wfLatestSpec is one family of latest-fix groups.
type wfLatestSpec struct {
	Tag        string // "1" (three notes) or "1x" (six): the kind, and the ids' prefix
	PathPrefix string // "latest" or "latest6": the documents' top directory, before the variant
	N          int    // notes per group
	Groups     int    // groups per variant
	Prompt     string // the notes prompt, with the area and the avoid line in it
	MaxTokens  int
	Dirs       []string
	Seed       int64
}

// wfLatest makes the groups of one family into mat and records an attempt for each.
func wfLatest(ctx context.Context, t *testing.T, g *genChat, mat *wfMaterial, record func(wfAttempt), clip func(int) int, sp wfLatestSpec) {
	domains := []string{"billing", "authentication", "job scheduling", "search indexing", "file upload", "email delivery",
		"payment processing", "report export", "push notifications", "session caching", "data import", "mobile sync",
		"audit logging", "rate limiting", "backups", "user profiles", "calendar invitations", "inventory counts",
		"translation memory", "checkout"}
	used := map[string][]string{}
	usedComponent := map[string]bool{}
	firstWords := map[string]bool{}
	for _, variant := range []string{"text", "commit"} {
		for gi := 0; gi < clip(sp.Groups); gi++ {
			id := fmt.Sprintf("k%s-%s-%03d", sp.Tag, variant, gi)
			domain := domains[gi%len(domains)]
			avoid := ""
			if u := used[domain]; len(u) > 0 {
				avoid = fmt.Sprintf(wfNotesAvoid, strings.Join(u, "; "))
			}
			prompt := fmt.Sprintf(sp.Prompt, domain, avoid)
			a := wfAttempt{ID: id, Kind: sp.Tag + "-" + variant, Path: id}
			conv := []genMsg{{"user", prompt}}
			type notesT struct {
				Component, Defect string
				Notes             []string
			}
			// complaint says what is wrong with a group, or "" when nothing is. It is also what the model
			// is told on a retry (at most two), so a group is dropped only after it was asked to mend it.
			complaint := func(n notesT) string {
				comp, def := strings.TrimSpace(n.Component), strings.TrimSpace(n.Defect)
				if usedComponent[genFold(comp)] {
					return fmt.Sprintf("The component \"%s\" already exists. Choose a different component and a different defect.", comp)
				}
				cw, dw := wfContentWords(comp), wfContentWords(def)
				for k, note := range n.Notes {
					nw := wfContentWords(note)
					for w := range cw {
						if !nw[w] {
							return fmt.Sprintf("Note %d does not name the component \"%s\" in those words. Every note must contain those exact words.", k+1, comp)
						}
					}
					have := 0
					for w := range dw {
						if nw[w] {
							have++
						}
					}
					if len(dw) > 0 && have*2 < len(dw) {
						return fmt.Sprintf("Note %d does not name the defect \"%s\" in the same words. Every note must use those words.", k+1, def)
					}
					if wfNoDates.MatchString(note) {
						return fmt.Sprintf("Note %d contains a date, a version number or one of the words first, second, third, latest, newest or earlier. Remove it.", k+1)
					}
					if f := genFold(note); firstWords[f[:min(80, len(f))]] {
						return fmt.Sprintf("Note %d begins like a note that already exists. Write it differently.", k+1)
					}
				}
				return ""
			}
			var n notesT
			var why string
			for try := 0; ; try++ {
				kind := "notes"
				if try > 0 {
					kind = fmt.Sprintf("notes-retry%d", try)
				}
				raw, err := g.askMsgs(ctx, kind, id, conv, sp.MaxTokens)
				if err != nil {
					t.Fatalf("DIAG FAIL: %s: %v", id, err)
				}
				n = notesT{}
				if err := genJSON(raw, &n); err != nil || len(n.Notes) != sp.N || strings.TrimSpace(n.Component) == "" || strings.TrimSpace(n.Defect) == "" {
					why = "generation did not give the notes as JSON"
					break
				}
				for k := range n.Notes {
					n.Notes[k] = strings.TrimSpace(n.Notes[k])
				}
				why = complaint(n)
				if why == "" || try == 2 {
					break
				}
				conv = append(conv, genMsg{"assistant", raw}, genMsg{"user", why + " Reply with the single JSON object again, in the same form."})
			}
			if why != "" {
				a.Status, a.Reason = "dropped", why
				if i := strings.Index(why, "\""); i > 0 {
					a.Reason = strings.TrimSpace(why[:i])
				}
				record(a)
				continue
			}
			used[domain] = append(used[domain], strings.TrimSpace(n.Component))
			usedComponent[genFold(n.Component)] = true
			for _, note := range n.Notes {
				firstWords[genFold(note)[:min(80, len(genFold(note)))]] = true
			}
			// DERIVED from the group's number only: the dates, the directories and the filing order.
			rng := rand.New(rand.NewSource(sp.Seed + int64(gi)*2 + map[string]int64{"text": 0, "commit": 1}[variant]))
			base := time.Date(2025, 1, 6, 0, 0, 0, 0, time.UTC).AddDate(0, 0, 11*gi)
			dates := []string{base.Format("2006-01-02")}
			for k := 1; k < sp.N; k++ {
				prev, _ := time.Parse("2006-01-02", dates[k-1])
				dates = append(dates, prev.AddDate(0, 0, 21+rng.Intn(50)).Format("2006-01-02"))
			}
			dirOf := rng.Perm(sp.N)  // note k is filed in directory dirs[dirOf[k]]
			fileAs := rng.Perm(sp.N) // variant text: round r writes note fileAs[r]
			slug := strings.Trim(wfSlugRe.ReplaceAllString(strings.ToLower(n.Component+" "+n.Defect), "-"), "-")
			title := strings.TrimSpace(n.Component) + ": " + strings.TrimSpace(n.Defect)
			var group []string
			roundOf := make([]int, sp.N)
			for r := 0; r < sp.N; r++ {
				if variant == "commit" {
					roundOf[r] = r + 1
				} else {
					roundOf[fileAs[r]] = r + 1
				}
			}
			for k := 0; k < sp.N; k++ {
				p := fmt.Sprintf("%s-%s/%s/%s-%03d.md", sp.PathPrefix, variant, sp.Dirs[dirOf[k]], slug, gi)
				var body string
				if variant == "text" {
					body = fmt.Sprintf("# %s\n\nDate: %s\n\n%s\n", title, dates[k], n.Notes[k])
				} else {
					body = fmt.Sprintf("# %s\n\n%s\n", title, n.Notes[k])
				}
				mat.Docs = append(mat.Docs, wfDoc{Path: p, Content: body, Kind: sp.Tag + "-" + variant, Round: roundOf[k], Date: dates[k]})
				group = append(group, p)
			}
			q := fmt.Sprintf("What is the latest fix for the %s in the %s?", strings.TrimSpace(n.Defect), strings.TrimSpace(n.Component))
			mat.Questions = append(mat.Questions, wfQuestion{ID: id, Kind: sp.Tag, Variant: variant, Query: q, Answers: []string{group[sp.N-1]}, Group: group, Latest: group[sp.N-1]})
			a.Status, a.Question = "kept", q
			record(a)
		}
	}
}

func TestDiagGenerateFailureMaterial(t *testing.T) {
	cfg := gateBenchConfig(t) // a ladder head: refuses in the hermetic scope by construction
	out := os.Getenv("SHOKA_WF_OUT")
	if out == "" {
		t.Fatalf("DIAG FAIL: SHOKA_WF_OUT is required")
	}
	if cfg.BaseURL == "" || cfg.Model == "" {
		t.Fatalf("NOT RUN: testdata/embedder.yaml names no chat model")
	}
	if cached, what := libbench.QuestionSetCached(); !cached {
		t.Fatalf("NOT RUN: the datasets are not cached - %s. This diagnostic never fetches.", what)
	}
	if err := os.MkdirAll(out, 0o755); err != nil {
		t.Fatalf("DIAG FAIL: %v", err)
	}
	docs, err := libbench.QuestionSetDocs()
	if err != nil {
		t.Fatalf("DIAG FAIL: %v", err)
	}
	byPath := map[string]libbench.PassageDoc{}
	for _, d := range docs {
		byPath[d.Path] = d
	}
	logPath := filepath.Join(out, "chat.jsonl")
	done, err := genLoadCalls(logPath)
	if err != nil {
		t.Fatalf("DIAG FAIL: reading %s: %v", logPath, err)
	}
	lf, err := os.OpenFile(logPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatalf("DIAG FAIL: %v", err)
	}
	defer lf.Close()
	g := &genChat{url: strings.TrimRight(cfg.BaseURL, "/") + "/chat/completions", model: cfg.Model,
		noThink: os.Getenv("SHOKA_GEN_THINK") != "1", hc: &http.Client{Timeout: cfg.RequestTimeout}, log: lf, done: done}
	t.Logf("generator: chat model %q at %s, temperature 0, thinking disabled=%v, %d calls already on record", g.model, g.url, g.noThink, len(done))
	// DERIVED: a hang bound over the whole diagnostic; go test -timeout bounds it too.
	ctx, cancel := context.WithTimeout(context.Background(), 24*time.Hour)
	defer cancel()
	bm := newGenBM25(docs)
	index := map[string]int{}
	for i, p := range bm.paths {
		index[p] = i
	}
	only := os.Getenv("SHOKA_WF_ONLY") // a probe's narrowing: a comma list of kinds; unset in the measurement
	want := func(kind string) bool {
		if only == "" {
			return true
		}
		for _, k := range strings.Split(only, ",") {
			if strings.HasPrefix(kind, k) {
				return true
			}
		}
		return false
	}
	limit := 0
	if v := os.Getenv("SHOKA_WF_LIMIT"); v != "" {
		fmt.Sscanf(v, "%d", &limit)
	}
	clip := func(n int) int {
		if limit > 0 && limit < n {
			return limit
		}
		return n
	}

	var mat, six wfMaterial
	mat.Version, mat.Model = 1, cfg.Model
	six.Version, six.Model = 1, cfg.Model
	mat.About = "Questions over material where retrieval has a reason to fail: five kinds (the latest fix, dense near-duplicates, questions that do not use the document's words, across languages, a detail deep in a long document). Generated by the configured chat model at temperature 0, checked, and saved with the documents that were made for them; the corpus of the set is the dataset-questions corpus without the removed documents, plus these. Made by TestDiagGenerateFailureMaterial."
	six.About = "The latest fix of six: groups of six notes about the same defect of one component, in six directories, for the recency place and a ranker to find the latest of; made like kind 1 (the date in the text, or only in the commit instant). Made by TestDiagGenerateFailureMaterial, in a corpus of its own: the dataset-questions corpus plus these documents."
	var attempts []wfAttempt
	reasons := map[string]map[string]int{}
	tried, kept := map[string]int{}, map[string]int{}
	record := func(a wfAttempt) {
		attempts = append(attempts, a)
		tried[a.Kind]++
		if a.Status == "kept" {
			kept[a.Kind]++
		} else {
			if reasons[a.Kind] == nil {
				reasons[a.Kind] = map[string]int{}
			}
			reasons[a.Kind][a.Reason]++
		}
		if len(attempts)%25 == 0 {
			t.Logf("%d attempts: kept %v of tried %v; %d calls made, %d answered from the record", len(attempts), kept, tried, g.calls, g.reused)
		}
	}

	// ---- kind 1: the latest fix -----------------------------------------------------------------
	if want("1") {
		wfLatest(ctx, t, g, &mat, record, clip, wfLatestSpec{Tag: "1", PathPrefix: "latest", N: 3, Groups: 100, Prompt: wfPromptNotes, MaxTokens: 1024,
			Dirs: []string{"team-alpha", "team-bravo", "team-charlie"}, Seed: 20261018})
	}
	// ---- kind 1x: the latest of six, written to a file of its own and measured in a corpus of its own ----
	if want("1x") {
		wfLatest(ctx, t, g, &six, record, clip, wfLatestSpec{Tag: "1x", PathPrefix: "latest6", N: 6, Groups: 60, Prompt: wfPromptNotesSix, MaxTokens: 2048,
			Dirs: []string{"team-alpha", "team-bravo", "team-charlie", "team-delta", "team-echo", "team-foxtrot"}, Seed: 20261019})
	}

	// ---- the partition of the wikipedia articles -------------------------------------------------
	var wiki []libbench.PassageDoc
	for _, d := range docs {
		if d.Source == "wikipedia" {
			wiki = append(wiki, d)
		}
	}
	lens := make([]int, len(wiki))
	for i, d := range wiki {
		lens[i] = len(d.Content)
	}
	sorted := append([]int(nil), lens...)
	sort.Ints(sorted)
	longFrom := sorted[len(sorted)*3/4] // the top quarter of the lengths
	var k5wiki, short []libbench.PassageDoc
	for _, d := range wiki {
		if len(d.Content) >= longFrom {
			k5wiki = append(k5wiki, d)
		} else {
			short = append(short, d)
		}
	}
	t.Logf("wikipedia: %d articles, the top quarter starts at %d bytes (%d long, %d short)", len(wiki), longFrom, len(k5wiki), len(short))

	// ---- kind 2: dense -------------------------------------------------------------------------
	if want("2") {
		byTitle := map[string][]libbench.PassageDoc{}
		var squad []libbench.PassageDoc
		for _, d := range docs {
			if d.Source == "squad" {
				squad = append(squad, d)
				byTitle[d.Title] = append(byTitle[d.Title], d)
			}
		}
		for i, d := range squad {
			if i >= clip(len(squad)) {
				break
			}
			var sib strings.Builder
			for _, s := range byTitle[d.Title] {
				if s.Path != d.Path {
					fmt.Fprintf(&sib, "<<<\n%s\n>>>\n", strings.TrimSpace(s.Content))
				}
			}
			a := wfMake(ctx, t, g, bm, index, docs, wfSpec{ID: "k2-" + d.Path, Kind: "2", Path: d.Path, Text: d.Content,
				Prompt: fmt.Sprintf(wfPromptDense, strings.TrimSpace(d.Content), sib.String()), Echo: true, Others: true})
			record(a)
			if a.Status == "kept" {
				mat.Questions = append(mat.Questions, wfQuestion{ID: "k2-" + strings.TrimSuffix(strings.TrimPrefix(d.Path, "squad/"), ".md"), Kind: "2", Query: a.Question, Answers: []string{d.Path}})
			}
		}
	}

	// ---- kinds 3, 4a, 4b -----------------------------------------------------------------------
	var k3, k4a, k4b []libbench.PassageDoc
	for i, d := range short {
		switch i % 3 {
		case 0:
			k3 = append(k3, d)
		case 1:
			k4a = append(k4a, d)
		case 2:
			k4b = append(k4b, d)
		}
	}
	if want("3") {
		for i, d := range k3 {
			if i >= clip(len(k3)) {
				break
			}
			id := "k3-" + strings.TrimSuffix(strings.TrimPrefix(d.Path, "wikipedia/"), ".md")
			raw, err := g.ask(ctx, "fact", id, fmt.Sprintf(wfPromptFact, strings.TrimSpace(d.Content)), 512)
			if err != nil {
				t.Fatalf("DIAG FAIL: %s: %v", id, err)
			}
			var f struct{ Answer, Evidence string }
			if err := genJSON(raw, &f); err != nil || strings.TrimSpace(f.Answer) == "" || strings.TrimSpace(f.Evidence) == "" {
				record(wfAttempt{ID: id, Kind: "3", Path: d.Path, Status: "dropped", Reason: "generation did not give a fact as JSON"})
				continue
			}
			f.Answer, f.Evidence = strings.TrimSpace(f.Answer), strings.TrimSpace(f.Evidence)
			title := ""
			if first, _, ok := strings.Cut(strings.TrimSpace(d.Content), "\n"); ok {
				title = strings.TrimLeft(first, "# ")
			}
			forbid := wfContentWords(f.Evidence + " " + title)
			a := wfMake(ctx, t, g, bm, index, docs, wfSpec{ID: id, Kind: "3", Path: d.Path, Text: d.Content,
				Prompt: fmt.Sprintf(wfPromptParaphrase, strings.Join(wfSortedKeys(forbid), ", "), f.Answer, f.Evidence, strings.TrimSpace(d.Content)),
				Fixed:  &struct{ Answer, Evidence string }{f.Answer, f.Evidence}, Forbid: forbid, Echo: true, Others: true, Strict: true})
			record(a)
			if a.Status == "kept" {
				mat.Questions = append(mat.Questions, wfQuestion{ID: id, Kind: "3", Query: a.Question, Answers: []string{d.Path}})
			}
		}
	}
	if want("4a") {
		for i, d := range k4a {
			if i >= clip(len(k4a)) {
				break
			}
			id := "k4a-" + strings.TrimSuffix(strings.TrimPrefix(d.Path, "wikipedia/"), ".md")
			a := wfMake(ctx, t, g, bm, index, docs, wfSpec{ID: id, Kind: "4a", Path: d.Path, Text: d.Content,
				Prompt: fmt.Sprintf(wfPromptJapanese, strings.TrimSpace(d.Content)), Ja: true})
			record(a)
			if a.Status == "kept" {
				mat.Questions = append(mat.Questions, wfQuestion{ID: id, Kind: "4a", Query: a.Question, Answers: []string{d.Path}})
			}
		}
	}
	if want("4b") {
		for i, d := range k4b {
			if i >= clip(len(k4b)) {
				break
			}
			id := "k4b-" + strings.TrimSuffix(strings.TrimPrefix(d.Path, "wikipedia/"), ".md")
			if len(d.Content) > 4000 {
				record(wfAttempt{ID: id, Kind: "4b", Path: d.Path, Status: "dropped", Reason: "the article is over 4000 bytes and is not translated"})
				continue
			}
			ja, err := g.ask(ctx, "translate", id, fmt.Sprintf(wfPromptTranslate, strings.TrimSpace(d.Content)), 6000)
			if err != nil {
				t.Fatalf("DIAG FAIL: %s: %v", id, err)
			}
			ja = strings.TrimSpace(ja)
			if ja == "" || !regexp.MustCompile(`[\p{Hiragana}\p{Katakana}]`).MatchString(ja) {
				record(wfAttempt{ID: id, Kind: "4b", Path: d.Path, Status: "dropped", Reason: "the translation is empty or has no Japanese kana"})
				continue
			}
			jp := "ja/" + strings.TrimPrefix(d.Path, "wikipedia/")
			a := wfMake(ctx, t, g, bm, index, docs, wfSpec{ID: id, Kind: "4b", Path: jp, Text: ja + "\n",
				Prompt: fmt.Sprintf(genPrompt, ja)})
			record(a)
			if a.Status == "kept" {
				mat.Docs = append(mat.Docs, wfDoc{Path: jp, Content: ja + "\n", Kind: "4b", Source: d.Path})
				mat.Removed = append(mat.Removed, d.Path)
				mat.Questions = append(mat.Questions, wfQuestion{ID: id, Kind: "4b", Query: a.Question, Answers: []string{jp}})
			}
		}
	}

	// ---- kind 5: a detail deep in a long document ---------------------------------------------
	if want("5") {
		type src struct {
			path, text, id string
			frac           float64
			n              int
		}
		var jobs []src
		for _, d := range docs {
			if d.Source == "quality" {
				for k := 0; k < 8; k++ {
					jobs = append(jobs, src{d.Path, d.Content, fmt.Sprintf("k5-%s-%d", strings.TrimSuffix(strings.TrimPrefix(d.Path, "quality/"), ".md"), k), 0.5 + 0.5*(float64(k)+0.5)/8*0.9, 3000})
				}
			}
		}
		for _, d := range k5wiki {
			jobs = append(jobs, src{d.Path, d.Content, "k5-" + strings.TrimSuffix(strings.TrimPrefix(d.Path, "wikipedia/"), ".md"), 0.5 + float64(wfHash(d.Path)%40)/100, 2500})
		}
		for i, j := range jobs {
			if i >= clip(len(jobs)) {
				break
			}
			win := wfWindow(j.text, j.frac, j.n)
			a := wfMake(ctx, t, g, bm, index, docs, wfSpec{ID: j.id, Kind: "5", Path: j.path, Text: win, Whole: j.text,
				Prompt: fmt.Sprintf(wfPromptDeep, win), Echo: true, Others: true, MinPos: 0.5})
			record(a)
			if a.Status == "kept" {
				mat.Questions = append(mat.Questions, wfQuestion{ID: j.id, Kind: "5", Query: a.Question, Answers: []string{j.path}})
			}
		}
	}

	// ---- the librarian's query for each question ------------------------------------------------
	libPath := filepath.Join(out, "libquery.jsonl")
	libDone := map[string]string{}
	if b, err := os.ReadFile(libPath); err == nil {
		for _, ln := range strings.Split(string(b), "\n") {
			var r struct{ ID, Query string }
			if json.Unmarshal([]byte(ln), &r) == nil && r.ID != "" {
				libDone[r.ID] = r.Query
			}
		}
	}
	lq, err := os.OpenFile(libPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatalf("DIAG FAIL: %v", err)
	}
	defer lq.Close()
	client, err := llm.NewClient(llm.LLMConfig{Provider: cfg.Provider, BaseURL: cfg.BaseURL, Model: cfg.Model, Temperature: cfg.Temperature, RequestTimeout: cfg.RequestTimeout})
	if err != nil {
		t.Fatalf("DIAG FAIL: chat client: %v", err)
	}
	lib := librarian.New(client, 1)
	noQuery := 0
	for _, m := range []*wfMaterial{&mat, &six} {
		for i := range m.Questions {
			q := &m.Questions[i]
			if v, ok := libDone[q.ID]; ok {
				q.LibQuery = v
				continue
			}
			// DERIVED: a hang bound over one librarian run that is stopped at its first search: at most one
			// chat request, which the configured request ceiling bounds, and the run's own wrapper, so twice that ceiling.
			actx, acancel := context.WithTimeout(ctx, cfg.RequestTimeout*2)
			probe := &wfLibrarianProbe{cancel: acancel}
			_, _ = lib.Ask(actx, librarian.Request{Question: q.Query, Root: "/", IgnorePatterns: []string{".shoka*"}, Corpus: probe})
			acancel()
			q.LibQuery = strings.TrimSpace(probe.query)
			line, _ := json.Marshal(map[string]string{"id": q.ID, "question": q.Query, "query": q.LibQuery})
			_, _ = lq.Write(append(line, '\n'))
			if q.LibQuery == "" {
				noQuery++
			}
		}
	}
	t.Logf("the librarian's first search query: recorded for %d questions, %d without one", len(mat.Questions)+len(six.Questions), noQuery)

	// ---- write -----------------------------------------------------------------------------------
	for _, m := range []*wfMaterial{&mat, &six} {
		sort.SliceStable(m.Questions, func(i, j int) bool {
			a, b := m.Questions[i], m.Questions[j]
			if a.Kind != b.Kind {
				return a.Kind < b.Kind
			}
			return a.ID < b.ID
		})
		sort.SliceStable(m.Docs, func(i, j int) bool { return m.Docs[i].Path < m.Docs[j].Path })
		sort.Strings(m.Removed)
	}
	mb, _ := json.MarshalIndent(mat, "", " ")
	if err := os.WriteFile(filepath.Join(out, "material.json"), append(mb, '\n'), 0o644); err != nil {
		t.Fatalf("DIAG FAIL: %v", err)
	}
	if len(six.Questions) > 0 {
		sb6, _ := json.MarshalIndent(six, "", " ")
		if err := os.WriteFile(filepath.Join(out, "material-six.json"), append(sb6, '\n'), 0o644); err != nil {
			t.Fatalf("DIAG FAIL: %v", err)
		}
	}
	ab, _ := json.MarshalIndent(attempts, "", " ")
	_ = os.WriteFile(filepath.Join(out, "attempts.json"), ab, 0o644)
	sb, _ := json.MarshalIndent(map[string]any{"tried": tried, "kept": kept, "dropped_by_reason": reasons, "chat_calls": g.calls, "chat_calls_from_record": g.reused,
		"wikipedia_long_from_bytes": longFrom}, "", " ")
	_ = os.WriteFile(filepath.Join(out, "summary.json"), sb, 0o644)
	t.Logf("tried %v, kept %v", tried, kept)
}
