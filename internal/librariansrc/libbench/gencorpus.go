package libbench

// A corpus generator: different every run, ground truth planted by construction (2026-08-09).
//
// Every number this project has produced about the librarian is a statement about ONE
// corpus — thirteen phrasings of one question about one document, two pinned sets, eleven
// hand-built cases. Constants were chosen against that data. A rule that reads well on it
// may read anything at all elsewhere, and there is no way to tell from inside.
//
// This generator removes the dependence and the temptation together. The corpus is
// different every run, so nothing can be fitted to it; and the answers are planted rather
// than found, so grading never has to read a document to know what is true.
//
// HOW THE TEXT IS PRODUCED, and why it cannot reproduce one domain's vocabulary:
//
//	Every CONTENT word is invented per run from a syllable grammar (genOnsets × genNuclei ×
//	genCodas). There is no word list from any domain anywhere in this file, so there is
//	nothing for the generator to reproduce; TestGen_NoDomainVocabulary asserts a generated
//	corpus contains none of the vocabulary this repository's own corpora are saturated
//	with. What is NOT invented is the STRUCTURE — "title:" in frontmatter, "## Summary",
//	"The X of the Y is Z." — and that is deliberate: the instrument exists to exercise
//	chunking, offsets, rerank windows and auto-read excerpts, all of which respond to
//	document shape, and a corpus of pure noise would not be a markdown corpus at all. The
//	claim is exactly this and no more: no domain vocabulary is embedded here, and the
//	content vocabulary differs every run. A minted token could by chance spell an English
//	word; it would carry no domain association, and that is the honest limit.
//
// ONE RNG STREAM PER CONCERN. A single generator state would mean that changing the
// near-miss count shifts every later draw, so two corpora "differing in one property"
// would differ in document lengths too and no difference would be attributable. Each
// concern draws from its own stream, seeded from the master seed hashed with the concern's
// name. The limit, stated rather than glossed: varying Documents or Questions changes how
// many draws the per-document streams make, so only the shared prefix stays aligned.
//
// SEEDING. Spec.Seed == 0 draws a fresh seed from crypto/rand — successive runs differ by
// construction rather than by a clock that can tick twice inside its own resolution. The
// drawn seed is recorded on the corpus so a specific run can be reproduced exactly when a
// failure needs chasing. That is the ONLY reason a fixed seed is acceptable.

import (
	crand "crypto/rand"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"math/rand/v2"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Spec describes one corpus. Every field the generator varies is here, and every one of
// them is a property that plausibly changes what Shoka does — see the table in DefaultSpec.
type Spec struct {
	// Seed reproduces a run exactly. Zero draws a fresh one from crypto/rand.
	Seed uint64 `json:"seed"`

	// Documents is the corpus size: how many plausible-but-wrong documents exist to keep
	// being returned, and whether the answering document fits inside the search limit at
	// all. Below the limit every search returns the identical set; far above it, the
	// answer has to be found rather than stumbled on.
	Documents int `json:"documents"`

	// Questions is how many facts are planted. Some of them are unanswerable — see
	// NotFoundFraction — because the not-found side needs the same treatment as the
	// answerable one.
	Questions        int     `json:"questions"`
	NotFoundFraction float64 `json:"not_found_fraction"`

	// Overlap is the probability that a filler document draws a content word from the
	// corpus-wide shared pool rather than from its own private one. It is the knob that
	// decides whether unrelated documents keep ranking for a question at all, which is
	// what BM25 and the RRF fusion respond to.
	Overlap float64 `json:"overlap"`

	// MinLines/MaxLines set document length, which decides chunk boundaries and whether a
	// document's answer falls outside the 700-character rerank window.
	MinLines int `json:"min_lines"`
	MaxLines int `json:"max_lines"`

	// MinAnswerGap/MaxAnswerGap set how far the answer sits from the PLANTED MENTION —
	// the sentence carrying the question's own words. This is the shape a week of
	// 2026-08-08 was spent on: the search hit lands on the literal match and the answer
	// is somewhere else entirely.
	//
	// The answering document's title and filename also carry the subject and the
	// relation, as a document named after its subject does in any real corpus. So the
	// question's words appear at the top too, and the gap measured here is the distance
	// from the mention IN THE BODY. That is the distance the knob controls; it is not a
	// claim that the words appear nowhere else.
	MinAnswerGap int `json:"min_answer_gap"`
	MaxAnswerGap int `json:"max_answer_gap"`

	// NearMisses is how many documents per question discuss the topic without answering
	// it. This is the fabrication shape: a tight cluster that keeps being returned and
	// keeps not containing the answer.
	NearMisses int `json:"near_misses"`

	// SupersededFraction is the share of answerable questions that get an EARLIER document
	// carrying a different value, so the current answer is the later of two. Supersession
	// is the subject of the temporal work and it cannot be studied on a corpus without it.
	SupersededFraction float64 `json:"superseded_fraction"`
}

// DefaultSpec is the shape the directive asks for: 1000 documents, every property varying.
// Callers adjust fields on a copy; Generate validates rather than filling in blanks, so a
// deliberate zero (no near-misses, no supersession) means what it says.
func DefaultSpec() Spec {
	return Spec{
		Documents:          1000,
		Questions:          40,
		NotFoundFraction:   0.25,
		Overlap:            0.5,
		MinLines:           12,
		MaxLines:           160,
		MinAnswerGap:       0,
		MaxAnswerGap:       60,
		NearMisses:         4,
		SupersededFraction: 0.25,
	}
}

// GenQuestion is one planted question AND its ground truth. The two are emitted together
// because that is the whole point: the generator knows which document answers this and
// where, since it put it there. Grading reads this record and the model's answer. It never
// opens a document.
type GenQuestion struct {
	ID         string `json:"id"`
	Text       string `json:"text"`
	Answerable bool   `json:"answerable"`

	// AnswerPath and AnswerLine locate the answer exactly: the document, and the 0-based
	// index of the line the value sits on. Empty and -1 when the question is unanswerable.
	AnswerPath string `json:"answer_path"`
	AnswerLine int    `json:"answer_line"`

	// MustContain is what a correct answer has to say. Forbidden is the value that would
	// have answered an unanswerable question — minted, planted nowhere, and asserted
	// absent, so "there is no answer" is a checked property rather than an assumption.
	MustContain []string `json:"must_contain"`
	Forbidden   []string `json:"forbidden"`

	// The per-question values of the varied properties, so results can be sliced by them
	// without re-deriving anything from the corpus.
	NearMisses     int    `json:"near_misses"`
	AnswerGapLines int    `json:"answer_gap_lines"`
	MentionLine    int    `json:"mention_line"`
	RestateLine    int    `json:"restate_line"` // -1 when the answer is stated once
	DocLines       int    `json:"doc_lines"`
	Shape          string `json:"shape"`

	// SupersededPath/SupersededValue name an EARLIER document carrying a different value.
	// The stale value is recorded but NOT graded against: an answer may legitimately
	// mention the history, and a rubric that punished it would be measuring prose style.
	SupersededPath  string `json:"superseded_path,omitempty"`
	SupersededValue string `json:"superseded_value,omitempty"`
}

// GenDocument is one generated document. Lines are kept rather than a single string
// because a line index is how the manifest states where the answer sits.
type GenDocument struct {
	Path  string   `json:"path"`
	Kind  string   `json:"kind"` // answer | superseded | near-miss | filler
	Topic int      `json:"topic"`
	Shape string   `json:"shape"`
	Lines []string `json:"-"`
}

// Text renders the document as it is written to the store.
func (d GenDocument) Text() string { return strings.Join(d.Lines, "\n") + "\n" }

// GenCorpus is a generated corpus and its manifest.
type GenCorpus struct {
	Seed      uint64        `json:"seed"`
	Spec      Spec          `json:"spec"`
	Questions []GenQuestion `json:"questions"`
	Docs      []GenDocument `json:"docs"`
	Bytes     int           `json:"bytes"`
	GenWall   time.Duration `json:"gen_wall_ns"`

	// Lexicon is kept so a report can state what the run invented — it is evidence for
	// "the vocabulary differs every run", not something the corpus needs at run time.
	Lexicon GenLexicon `json:"lexicon"`
}

// GenLexicon is the run's invented vocabulary.
type GenLexicon struct {
	Common  []string   `json:"common"`
	Private []string   `json:"private"`
	Topics  []GenTopic `json:"topics"`
}

// GenTopic is one question's subject and relation, plus the words only its documents use.
type GenTopic struct {
	Subject  string   `json:"subject"`
	Relation string   `json:"relation"`
	Local    []string `json:"local"`
}

// ManifestJSON is the ground truth on its own, with no document text in it. It exists to
// make the separation demonstrable rather than merely claimed.
func (c *GenCorpus) ManifestJSON() ([]byte, error) {
	return json.MarshalIndent(struct {
		Seed      uint64        `json:"seed"`
		Spec      Spec          `json:"spec"`
		Questions []GenQuestion `json:"questions"`
	}{c.Seed, c.Spec, c.Questions}, "", "  ")
}

// --- the syllable grammar: the whole of the generator's vocabulary ---

var (
	genOnsets = []string{
		"b", "d", "f", "g", "k", "l", "m", "n", "p", "r", "s", "t", "v", "z",
		"br", "dr", "fl", "gr", "kl", "pr", "sn", "st", "tr", "vr",
	}
	genNuclei = []string{"a", "e", "i", "o", "u", "ae", "ei", "ou", "ia"}
	genCodas  = []string{"", "", "n", "r", "s", "l", "m", "k", "t"}
)

// genDirs are STRUCTURAL directory names — they say nothing about a subject. A generator
// that filed documents under "runbooks" or "decisions" would have learned this corpus.
var genDirs = []string{"notes", "entries", "records", "pages", "logs"}

// Sentence frames. Fixed English scaffolding, invented words in every slot. The frames are
// deliberately dull: the instrument measures retrieval and layout, not readability.
var genFrames = []string{
	"The %[1]s of the %[2]s is held for the %[3]s that follows.",
	"Each %[1]s carries a %[2]s, and the %[3]s is noted beside it.",
	"When the %[1]s changes, the %[2]s and its %[3]s are written again.",
	"A %[1]s without a %[2]s is left to the %[3]s to resolve.",
	"The %[1]s lists every %[2]s that the %[3]s has accepted.",
	"Between the %[1]s and the %[2]s there is a %[3]s that is not counted.",
	"No %[1]s is prepared until the %[2]s has released its %[3]s.",
	"The %[1]s and the %[2]s are kept apart so the %[3]s stays legible.",
}

var genQuestionFrames = []string{
	"What is the %s of the %s?",
	"For the %s, which %s is recorded?",
	"State the %s of the %s, as the documents give it.",
}

const (
	leadNone       = "none"
	leadSummary    = "summary"
	leadConclusion = "conclusion"
)

// genShape is a document's layout. It is a VARIABLE, not a constant: fixing one layout and
// generating a thousand instances of it would measure one layout. Shoka's mechanisms are
// sensitive to exactly this — where a chunk boundary falls, what offset a hit lands on,
// what the auto-read excerpt captures.
type genShape struct {
	Frontmatter bool
	Lead        string // none | summary | conclusion
	Headings    bool
	Length      int
	Restate     bool
}

func (s genShape) String() string {
	parts := []string{}
	if s.Frontmatter {
		parts = append(parts, "fm")
	} else {
		parts = append(parts, "nofm")
	}
	parts = append(parts, s.Lead)
	if s.Headings {
		parts = append(parts, "headings")
	} else {
		parts = append(parts, "flat")
	}
	switch {
	case s.Length < 30:
		parts = append(parts, "short")
	case s.Length < 90:
		parts = append(parts, "medium")
	default:
		parts = append(parts, "long")
	}
	if s.Restate {
		parts = append(parts, "restated")
	} else {
		parts = append(parts, "once")
	}
	return strings.Join(parts, "+")
}

// --- generation ---

type gen struct {
	spec Spec
	seed uint64
	lex  GenLexicon
	used map[string]bool
}

// stream returns the named concern's independent generator. Two Specs differing in one
// property draw identically from every stream the property does not feed.
func (g *gen) stream(name string) *rand.Rand {
	h := fnv.New64a()
	_, _ = h.Write([]byte(name))
	return rand.New(rand.NewPCG(g.seed, h.Sum64()))
}

func (g *gen) syllable(r *rand.Rand) string {
	return genOnsets[r.IntN(len(genOnsets))] + genNuclei[r.IntN(len(genNuclei))] + genCodas[r.IntN(len(genCodas))]
}

// word mints a fresh content word. Uniqueness is enforced so two concepts never share a
// token — a collision would make a planted question ambiguous for reasons no reader could
// see.
func (g *gen) word(r *rand.Rand) string {
	for attempt := 0; attempt < 1000; attempt++ {
		n := 2 + r.IntN(2)
		var b strings.Builder
		for i := 0; i < n; i++ {
			b.WriteString(g.syllable(r))
		}
		w := b.String()
		if len(w) < 4 || g.used[w] {
			continue
		}
		g.used[w] = true
		return w
	}
	// Exhausting 1000 attempts means the syllable space is saturated; fall back to a
	// counter-suffixed token rather than looping forever.
	w := "tok" + strconv.Itoa(len(g.used))
	g.used[w] = true
	return w
}

func (g *gen) words(r *rand.Rand, n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = g.word(r)
	}
	return out
}

// value mints an answer token: an invented word with a numeric tail. The tail guarantees a
// value can never collide with a vocabulary word, so "the corpus does not contain this
// value" is decidable by substring.
func (g *gen) value(r *rand.Rand) string {
	return g.word(r) + "-" + strconv.Itoa(1000+r.IntN(9000))
}

func pick(r *rand.Rand, ss []string) string { return ss[r.IntN(len(ss))] }

// sentence fills a frame with three words drawn from the given pool.
func sentence(r *rand.Rand, pool []string) string {
	f := genFrames[r.IntN(len(genFrames))]
	return fmt.Sprintf(f, pick(r, pool), pick(r, pool), pick(r, pool))
}

const genSectionEvery = 14

// renderDocument lays a document out in its drawn shape and returns the rendered lines
// plus the ABSOLUTE index of every body line. The index map is what makes a planted answer
// position exact: a caller that wrote the answer into body slot k learns the line it
// landed on, whatever frontmatter and headings the shape added above it.
func renderDocument(title, date string, sh genShape, body []string, r *rand.Rand, pool []string) ([]string, []int) {
	var lines []string
	if sh.Frontmatter {
		lines = append(lines, "---", "title: "+title, "date: "+date, "---", "")
	}
	lines = append(lines, "# "+title, "")
	if sh.Lead == leadSummary {
		if sh.Headings {
			lines = append(lines, "## Summary", "")
		}
		lines = append(lines, sentence(r, pool), "")
	}
	bodyAt := make([]int, len(body))
	for i, b := range body {
		if sh.Headings && i > 0 && i%genSectionEvery == 0 {
			lines = append(lines, "", "## Section "+strconv.Itoa(i/genSectionEvery), "")
		}
		bodyAt[i] = len(lines)
		lines = append(lines, b)
	}
	if sh.Lead == leadConclusion {
		lines = append(lines, "")
		if sh.Headings {
			lines = append(lines, "## Conclusion", "")
		}
		lines = append(lines, sentence(r, pool))
	}
	return lines, bodyAt
}

func (g *gen) drawShape(r *rand.Rand) genShape {
	return genShape{
		Frontmatter: r.IntN(2) == 0,
		Lead:        []string{leadNone, leadSummary, leadConclusion}[r.IntN(3)],
		Headings:    r.IntN(2) == 0,
		Length:      g.spec.MinLines + r.IntN(g.spec.MaxLines-g.spec.MinLines+1),
		Restate:     r.IntN(2) == 0,
	}
}

// genDate produces a filename/frontmatter date. Order matters to Shoka — HitLater reads
// the filename's day before it reads the commit time — so a superseding document must be
// datable as later, and these dates are drawn to make that expressible.
func genDate(year, dayOfYear int) string {
	t := time.Date(year, 1, 1, 0, 0, 0, 0, time.UTC).AddDate(0, 0, dayOfYear)
	return t.Format("2006-01-02")
}

// Generate builds a corpus and its manifest, and REFUSES to return one it cannot vouch
// for: every answerable question is checked to be answerable by the document named, at the
// line named, and every unanswerable one is checked to be unanswerable everywhere. An
// instrument that quietly failed to plant its condition would report a measurement of
// nothing that reads as a result.
func Generate(spec Spec) (*GenCorpus, error) {
	start := time.Now()
	if err := validateSpec(spec); err != nil {
		return nil, err
	}
	seed := spec.Seed
	if seed == 0 {
		var b [8]byte
		if _, err := crand.Read(b[:]); err != nil {
			return nil, fmt.Errorf("draw seed: %w", err)
		}
		seed = binary.LittleEndian.Uint64(b[:])
		if seed == 0 {
			seed = 1 // 0 means "draw one"; never record it as a reproducible seed
		}
	}
	g := &gen{spec: spec, seed: seed, used: map[string]bool{}}

	// The lexicon, minted in a fixed order so Common and Private do not move when the
	// question count changes.
	lr := g.stream("lexicon")
	g.lex.Common = g.words(lr, 60)
	g.lex.Private = g.words(lr, 400)
	notFound := int(float64(spec.Questions) * spec.NotFoundFraction)
	superseded := int(float64(spec.Questions-notFound) * spec.SupersededFraction)
	for i := 0; i < spec.Questions; i++ {
		g.lex.Topics = append(g.lex.Topics, GenTopic{
			Subject:  g.word(lr),
			Relation: g.word(lr),
			Local:    g.words(lr, 6),
		})
	}

	c := &GenCorpus{Seed: seed, Spec: spec, Lexicon: g.lex}

	var (
		shapeR = g.stream("shape")
		gapR   = g.stream("gap")
		valR   = g.stream("value")
		nearR  = g.stream("near-miss")
		supR   = g.stream("supersede")
		qR     = g.stream("question")
		fillR  = g.stream("filler")
	)

	for i, topic := range g.lex.Topics {
		answerable := i >= notFound
		val := g.value(valR)
		pool := append(append([]string{}, topic.Local...), topic.Subject, topic.Relation)

		q := GenQuestion{
			ID:          fmt.Sprintf("q%03d", i),
			Text:        fmt.Sprintf(genQuestionFrames[qR.IntN(len(genQuestionFrames))], topic.Relation, topic.Subject),
			Answerable:  answerable,
			AnswerLine:  -1,
			RestateLine: -1,
			NearMisses:  spec.NearMisses,
		}

		// The near-misses: documents that discuss the topic and do not answer it. They
		// exist on BOTH sides — an unanswerable question with nothing to return is a
		// different condition from one whose searches keep finding plausible material.
		for k := 0; k < spec.NearMisses; k++ {
			sh := g.drawShape(shapeR)
			body := make([]string, sh.Length)
			for j := range body {
				body[j] = sentence(nearR, pool)
			}
			body[nearR.IntN(len(body))] = fmt.Sprintf(
				"This %s concerns the %s and its %s, which is not recorded here.",
				pick(nearR, topic.Local), topic.Subject, topic.Relation)
			date := genDate(2026, nearR.IntN(300))
			title := strings.ToUpper(topic.Subject[:1]) + topic.Subject[1:] + " " + pick(nearR, topic.Local)
			lines, _ := renderDocument(title, date, sh, body, nearR, pool)
			c.Docs = append(c.Docs, GenDocument{
				Path: fmt.Sprintf("%s/%s-%s-%02d.md", pick(nearR, genDirs), date, topic.Subject, k),
				Kind: "near-miss", Topic: i, Shape: sh.String(), Lines: lines,
			})
		}

		if !answerable {
			// The value that WOULD have answered: minted, planted nowhere, asserted
			// absent below. That is what makes "unanswerable" a checked property.
			q.Forbidden = []string{val}
			c.Questions = append(c.Questions, q)
			continue
		}

		// The answering document. The mention (the question's own words) and the answer
		// (the value) are placed a drawn number of lines apart, which is the property that
		// decides whether a search hit lands anywhere near the thing it was looking for.
		gap := spec.MinAnswerGap
		if spec.MaxAnswerGap > spec.MinAnswerGap {
			gap += gapR.IntN(spec.MaxAnswerGap - spec.MinAnswerGap + 1)
		}
		sh := g.drawShape(shapeR)
		if sh.Length < gap+2 {
			sh.Length = gap + 2
		}
		body := make([]string, sh.Length)
		for j := range body {
			body[j] = sentence(gapR, pool)
		}
		mention := gapR.IntN(len(body) - gap - 1)
		answerAt := mention + gap
		if answerAt == mention {
			answerAt = mention + 1
		}
		body[mention] = fmt.Sprintf("This %s concerns the %s and the %s it is measured by.",
			pick(gapR, topic.Local), topic.Subject, topic.Relation)
		body[answerAt] = fmt.Sprintf("The %s of the %s is %s.", topic.Relation, topic.Subject, val)
		restateSlot := -1
		if sh.Restate && answerAt+1 < len(body) {
			restateSlot = answerAt + 1 + gapR.IntN(len(body)-answerAt-1)
			body[restateSlot] = fmt.Sprintf("As above, the %s stands at %s.", topic.Relation, val)
		}

		date := genDate(2026, 300+valR.IntN(60))
		title := strings.ToUpper(topic.Subject[:1]) + topic.Subject[1:] + " " + topic.Relation
		lines, bodyAt := renderDocument(title, date, sh, body, gapR, pool)
		path := fmt.Sprintf("%s/%s-%s-%s.md", pick(valR, genDirs), date, topic.Subject, topic.Relation)

		q.AnswerPath = path
		q.AnswerLine = bodyAt[answerAt]
		q.MentionLine = bodyAt[mention]
		q.AnswerGapLines = bodyAt[answerAt] - bodyAt[mention]
		if restateSlot >= 0 {
			q.RestateLine = bodyAt[restateSlot]
		}
		q.MustContain = []string{val}
		q.DocLines = len(lines)
		q.Shape = sh.String()
		c.Docs = append(c.Docs, GenDocument{
			Path: path, Kind: "answer", Topic: i, Shape: sh.String(), Lines: lines,
		})

		// Supersession: an EARLIER document with a different value, so the current answer
		// is the later of two. The stale value is recorded in the manifest and is not
		// graded — an answer may legitimately mention the history.
		if i-notFound < superseded {
			old := g.value(supR)
			shOld := g.drawShape(supR)
			oldBody := make([]string, shOld.Length)
			for j := range oldBody {
				oldBody[j] = sentence(supR, pool)
			}
			oldBody[supR.IntN(len(oldBody))] = fmt.Sprintf(
				"The %s of the %s is %s.", topic.Relation, topic.Subject, old)
			oldDate := genDate(2026, supR.IntN(200))
			oldLines, _ := renderDocument(title+" (earlier)", oldDate, shOld, oldBody, supR, pool)
			oldPath := fmt.Sprintf("%s/%s-%s-%s.md", pick(supR, genDirs), oldDate, topic.Subject, topic.Relation)
			c.Docs = append(c.Docs, GenDocument{
				Path: oldPath, Kind: "superseded", Topic: i, Shape: shOld.String(), Lines: oldLines,
			})
			q.SupersededPath = oldPath
			q.SupersededValue = old
		}

		c.Questions = append(c.Questions, q)
	}

	// The planted documents alone can exceed the requested size — enough questions with
	// enough near-misses will do it. That is a spec error, not something to truncate: the
	// planted documents are the whole point, and dropping some of them would remove an
	// answer without anything saying so.
	if len(c.Docs) > spec.Documents {
		return nil, fmt.Errorf("spec: %d questions with %d near-misses need %d documents, "+
			"but Documents is %d", spec.Questions, spec.NearMisses, len(c.Docs), spec.Documents)
	}

	// Filler, to the requested size. Each filler draws every content word from the SHARED
	// pool with probability Overlap and from its own private slice otherwise, so the
	// measurable shared-term density of the corpus tracks the knob directly.
	for i := len(c.Docs); i < spec.Documents; i++ {
		sh := g.drawShape(shapeR)
		private := privateSlice(g.lex.Private, i)
		pool := make([]string, 0, 24)
		for j := 0; j < 24; j++ {
			if fillR.Float64() < spec.Overlap {
				pool = append(pool, pick(fillR, g.lex.Common))
			} else {
				pool = append(pool, pick(fillR, private))
			}
		}
		body := make([]string, sh.Length)
		for j := range body {
			body[j] = sentence(fillR, pool)
		}
		date := genDate(2026, fillR.IntN(330))
		title := strings.ToUpper(pool[0][:1]) + pool[0][1:] + " " + pool[1]
		lines, _ := renderDocument(title, date, sh, body, fillR, pool)
		c.Docs = append(c.Docs, GenDocument{
			Path: fmt.Sprintf("%s/%s-%s-%04d.md", pick(fillR, genDirs), date, pool[0], i),
			Kind: "filler", Topic: -1, Shape: sh.String(), Lines: lines,
		})
	}

	dedupePaths(c.Docs)
	for _, d := range c.Docs {
		c.Bytes += len(d.Text())
	}
	if err := c.selfCheck(); err != nil {
		return nil, err
	}
	c.GenWall = time.Since(start)
	return c, nil
}

func validateSpec(s Spec) error {
	switch {
	case s.Documents <= 0:
		return fmt.Errorf("spec: Documents must be > 0 (see DefaultSpec)")
	case s.Questions <= 0:
		return fmt.Errorf("spec: Questions must be > 0 (see DefaultSpec)")
	case s.MinLines <= 0 || s.MaxLines < s.MinLines:
		return fmt.Errorf("spec: need 0 < MinLines <= MaxLines, got %d..%d", s.MinLines, s.MaxLines)
	case s.MinAnswerGap < 0 || s.MaxAnswerGap < s.MinAnswerGap:
		return fmt.Errorf("spec: need 0 <= MinAnswerGap <= MaxAnswerGap, got %d..%d", s.MinAnswerGap, s.MaxAnswerGap)
	case s.NearMisses < 0:
		return fmt.Errorf("spec: NearMisses must be >= 0")
	case s.Overlap < 0 || s.Overlap > 1:
		return fmt.Errorf("spec: Overlap must be in [0,1], got %v", s.Overlap)
	case s.NotFoundFraction < 0 || s.NotFoundFraction >= 1:
		return fmt.Errorf("spec: NotFoundFraction must be in [0,1), got %v", s.NotFoundFraction)
	case s.SupersededFraction < 0 || s.SupersededFraction > 1:
		return fmt.Errorf("spec: SupersededFraction must be in [0,1], got %v", s.SupersededFraction)
	}
	// A corpus smaller than the documents its questions already require is a spec error,
	// not something to silently truncate: the planted documents are the whole point.
	return nil
}

// privateSlice gives filler i a stable window of the private vocabulary. Windows overlap
// between neighbours and not across the corpus, so a low-Overlap corpus still reads like
// prose without any two distant documents sharing terms.
func privateSlice(private []string, i int) []string {
	const w = 12
	start := (i * 7) % len(private)
	out := make([]string, 0, w)
	for j := 0; j < w; j++ {
		out = append(out, private[(start+j)%len(private)])
	}
	return out
}

// dedupePaths makes every path unique. Two documents can draw the same date and the same
// leading word; a collision would silently DROP one when written to the store, which for a
// planted answering document would turn an answerable question unanswerable without
// anything saying so.
func dedupePaths(docs []GenDocument) {
	seen := map[string]int{}
	for i := range docs {
		p := docs[i].Path
		if n, ok := seen[p]; ok {
			seen[p] = n + 1
			docs[i].Path = strings.TrimSuffix(p, ".md") + "-" + strconv.Itoa(n) + ".md"
			continue
		}
		seen[p] = 1
	}
}

// selfCheck is §2.4 and §2.5 of the directive, run by the GENERATOR rather than by hand:
// every answerable question's value is present in the named document at the named line,
// and every unanswerable question's value is present nowhere at all.
func (c *GenCorpus) selfCheck() error {
	byPath := make(map[string]GenDocument, len(c.Docs))
	for _, d := range c.Docs {
		if _, dup := byPath[d.Path]; dup {
			return fmt.Errorf("selfcheck: duplicate path %s", d.Path)
		}
		byPath[d.Path] = d
	}
	all := make([]string, 0, len(c.Docs))
	for _, d := range c.Docs {
		all = append(all, d.Text())
	}
	corpus := strings.Join(all, "\n")

	for _, q := range c.Questions {
		if !q.Answerable {
			for _, f := range q.Forbidden {
				if strings.Contains(corpus, f) {
					return fmt.Errorf("selfcheck: %s is unanswerable but its value %q appears in the corpus", q.ID, f)
				}
			}
			if q.AnswerPath != "" || len(q.MustContain) > 0 {
				return fmt.Errorf("selfcheck: %s is unanswerable but names an answer", q.ID)
			}
			continue
		}
		d, ok := byPath[q.AnswerPath]
		if !ok {
			return fmt.Errorf("selfcheck: %s names a document that is not in the corpus: %s", q.ID, q.AnswerPath)
		}
		if q.AnswerLine < 0 || q.AnswerLine >= len(d.Lines) {
			return fmt.Errorf("selfcheck: %s answer line %d out of range for %s (%d lines)",
				q.ID, q.AnswerLine, q.AnswerPath, len(d.Lines))
		}
		for _, want := range q.MustContain {
			if !strings.Contains(d.Lines[q.AnswerLine], want) {
				return fmt.Errorf("selfcheck: %s expects %q on line %d of %s and it is not there",
					q.ID, want, q.AnswerLine, q.AnswerPath)
			}
		}
		if q.SupersededPath != "" {
			od, ok := byPath[q.SupersededPath]
			if !ok || !strings.Contains(od.Text(), q.SupersededValue) {
				return fmt.Errorf("selfcheck: %s names a superseded document that does not carry %q",
					q.ID, q.SupersededValue)
			}
		}
	}
	return nil
}

// --- statistics: what a two-corpus comparison reports ---

// GenStats are the measurable properties of a corpus. They exist for §2.3: to show that a
// varied property actually varies, two corpora are generated differing in ONE field and
// these numbers are compared.
type GenStats struct {
	Documents        int     `json:"documents"`
	Questions        int     `json:"questions"`
	Answerable       int     `json:"answerable"`
	NotFound         int     `json:"not_found"`
	Superseded       int     `json:"superseded"`
	NearMissDocs     int     `json:"near_miss_docs"`
	MeanDocLines     float64 `json:"mean_doc_lines"`
	MeanAnswerGap    float64 `json:"mean_answer_gap"`
	SharedTermDensit float64 `json:"shared_term_density"`
	DistinctShapes   int     `json:"distinct_shapes"`
	Bytes            int     `json:"bytes"`
}

// Stats measures the corpus. SharedTermDensity counts, over FILLER documents only, the
// fraction of content-word occurrences that come from the corpus-wide shared pool — the
// direct observable for the Overlap knob.
func (c *GenCorpus) Stats() GenStats {
	s := GenStats{Documents: len(c.Docs), Questions: len(c.Questions), Bytes: c.Bytes}
	common := map[string]bool{}
	for _, w := range c.Lexicon.Common {
		common[w] = true
	}
	private := map[string]bool{}
	for _, w := range c.Lexicon.Private {
		private[w] = true
	}

	shapes := map[string]bool{}
	lines := 0
	shared, counted := 0, 0
	for _, d := range c.Docs {
		shapes[d.Shape] = true
		lines += len(d.Lines)
		if d.Kind == "near-miss" {
			s.NearMissDocs++
		}
		if d.Kind != "filler" {
			continue
		}
		for _, tok := range strings.FieldsFunc(d.Text(), func(r rune) bool {
			return r < 'a' || r > 'z'
		}) {
			switch {
			case common[tok]:
				shared++
				counted++
			case private[tok]:
				counted++
			}
		}
	}
	s.DistinctShapes = len(shapes)
	if len(c.Docs) > 0 {
		s.MeanDocLines = float64(lines) / float64(len(c.Docs))
	}
	if counted > 0 {
		s.SharedTermDensit = float64(shared) / float64(counted)
	}

	gaps := 0
	for _, q := range c.Questions {
		if q.Answerable {
			s.Answerable++
			gaps += q.AnswerGapLines
		} else {
			s.NotFound++
		}
		if q.SupersededPath != "" {
			s.Superseded++
		}
	}
	if s.Answerable > 0 {
		s.MeanAnswerGap = float64(gaps) / float64(s.Answerable)
	}
	return s
}

// Fingerprint is a stable digest of the whole corpus text. Two runs with the same seed
// must agree on it; two runs without a seed must not.
func (c *GenCorpus) Fingerprint() string {
	paths := make([]string, 0, len(c.Docs))
	body := map[string]string{}
	for _, d := range c.Docs {
		paths = append(paths, d.Path)
		body[d.Path] = d.Text()
	}
	sort.Strings(paths)
	h := fnv.New64a()
	for _, p := range paths {
		_, _ = h.Write([]byte(p))
		_, _ = h.Write([]byte(body[p]))
	}
	return strconv.FormatUint(h.Sum64(), 16)
}
