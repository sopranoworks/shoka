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
// than found, so a check never has to read a document to know what is true.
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
// EVERY CONDITION IS A SUBSET OF ONE CORPUS (2026-08-09). The varied properties are drawn
// PER DOCUMENT and PER QUESTION and recorded on the record they belong to, so comparing
// across a condition is a group-by over one run's rows rather than a second corpus, a second
// 685-second index pass, and a second set of documents sharing nothing with the first. Two
// axes were corpus-wide constants until this pass — the shared-vocabulary level, applied to
// filler alone and recorded nowhere, and the near-miss count, identical on every question —
// and they are OverlapLevels and NearMissLevels now: the spec states the distribution, the
// record states the value.
//
// Discrete assignments are BALANCED (a shuffled cycle) rather than independently drawn, so a
// condition's count is a property of the spec and not of the seed. With independent draws the
// counts were binomial and a condition could come out empty by luck at the sizes the gate can
// afford, which is the difference between a condition being present and being present in
// name only. Conditions() reports the census; the run report's SliceBy reads it back.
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
	"math"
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

	// OverlapLevels are the shared-vocabulary levels a DOCUMENT may draw: the probability
	// that one of its content words comes from the corpus-wide shared pool rather than from
	// its own. It is the knob that decides whether unrelated documents keep ranking for a
	// question at all, which is what BM25 and the RRF fusion respond to.
	//
	// It is a LIST rather than a number because a single number makes the knob a property of
	// the corpus: measuring across it means a second corpus, a second index, and a second
	// set of documents sharing nothing with the first. As levels, every value is present in
	// one corpus at once and a result groups by GenDocument.Overlap.
	OverlapLevels []float64 `json:"overlap_levels"`

	// MinLines/MaxLines set document length, which decides chunk boundaries and whether a
	// document's answer falls outside the 700-character rerank window.
	MinLines int `json:"min_lines"`
	MaxLines int `json:"max_lines"`

	// HeadingsLevels are the values the HEADINGS facet may draw — whether a document has
	// `## Section` headings below its title — balanced over the documents like every other
	// facet. Nil or empty is the default, both values: half the documents with headings,
	// half a title over an unbroken body.
	//
	// It is a LEVEL LIST for the same reason OverlapLevels is, and it exists because the
	// facet decides a document's CHUNKING since chunking.RuleVersion 4 (2026-09-06): a
	// document with headings is chunked by them, and a document without is one section,
	// which the splitter divides at its paragraphs. A pin that holds its background to one
	// population in the embedding space states one value here, as it states one document
	// length; nothing else changes what the facet does.
	HeadingsLevels []bool `json:"headings_levels"`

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

	// NearMissLevels are the near-miss counts a QUESTION may draw: how many documents
	// discuss its topic without answering it. This is the fabrication shape — a tight
	// cluster that keeps being returned and keeps not containing the answer — and, as with
	// OverlapLevels, it is a list so every level is present in one corpus.
	//
	// A level of 0 is a real condition and not a degenerate one: a question whose searches
	// return nothing plausible is a different test from one whose searches keep returning
	// material that stops short. For an UNANSWERABLE question it also means the topic
	// appears in no document at all, which is checked rather than merely permitted.
	NearMissLevels []int `json:"near_miss_levels"`

	// SupersededFraction is the share of answerable questions that get an EARLIER document
	// carrying a different value, so the current answer is the later of two. Supersession
	// is the subject of the temporal work and it cannot be studied on a corpus without it.
	SupersededFraction float64 `json:"superseded_fraction"`

	// The three axes of the supersession factorial. Each is a LEVEL LIST for the same
	// reason OverlapLevels and NearMissLevels are: every level is then present in ONE
	// corpus, and a difference between levels is not confounded with the difference
	// between two corpora, two indexes and two document populations.
	//
	// SupersededDateRelations decides whether the pair can be separated by filename day at
	// all (SupDateEarlier) or only by commit time (SupDateSameDay, the measured case).
	// SupersededRetractions decides whether a document explicitly says the earlier value
	// no longer holds. SupersededBalances decides whether documents restating each value
	// are balanced or whether the superseded value has the majority.
	//
	// Empty lists mean "the pre-existing behaviour": earlier dates, no retraction, no
	// restating documents — so a spec written before this existed generates what it did.
	SupersededDateRelations []string `json:"superseded_date_relations,omitempty"`
	SupersededRetractions   []bool   `json:"superseded_retractions,omitempty"`
	SupersededBalances      []string `json:"superseded_balances,omitempty"`

	// The redundancy factorial: the condition DIVERSIFICATION addresses, which no corpus
	// measured before 2026-08-11 contained. RedundancyFraction is the share of answerable
	// questions drawn into it; the three level lists are its axes. All empty / zero means
	// the pre-existing behaviour, and a Spec written before this generates exactly what it
	// did — including the recorded supersession seeds, which mint no qualifier and so leave
	// the shared word table untouched.
	//
	// A factorial question asks for TWO facts, in every cell, so `whole` and `split` differ
	// in the DOCUMENTS and not in the question. See genredundancy.go.
	RedundancyFraction     float64  `json:"redundancy_fraction,omitempty"`
	RedundancyDuplication  []string `json:"redundancy_duplication,omitempty"`
	RedundancyCompleteness []string `json:"redundancy_completeness,omitempty"`
	RedundancyProximity    []string `json:"redundancy_proximity,omitempty"`
	// RedundancyDuplicates is how many correct documents state the group's fact in a
	// `duplicated` cell. Four or five is what the directive asks for; below two the level
	// is indistinguishable from `single` and the spec is rejected.
	RedundancyDuplicates int `json:"redundancy_duplicates,omitempty"`
	// RedundancyIdenticalCopies is how many BYTE-IDENTICAL copies a RedDupIdentical cell
	// plants. It is separate from RedundancyDuplicates because the two levels answer
	// different questions and are expected to run at different sizes: paraphrases test
	// whether similarity is noticed, identical copies test what happens when the candidate
	// pool is mostly one document.
	RedundancyIdenticalCopies int `json:"redundancy_identical_copies,omitempty"`

	// RedundancyHost is WHERE the complementary fact lives — a fourth axis, added
	// 2026-08-12 after three sweeps found the complement at fused rank 1 whatever was done
	// to the group. `own` is the pre-existing behaviour (a document about the subject);
	// `foreign` puts the same statement inside a document about a DIFFERENT subject. Empty
	// means `own`, so a Spec written before this generates what it did.
	RedundancyHost []string `json:"redundancy_host,omitempty"`
	// RedundancyComplementFiller is how many EXTRA body lines the complement's host
	// document carries beyond its drawn shape. It dilutes: a longer document is penalised
	// by BM25's length normalisation and its chunks average in more unrelated text.
	RedundancyComplementFiller int `json:"redundancy_complement_filler,omitempty"`
	// RedundancyComplementDecoys is how many documents are planted that discuss the
	// subject's QUALIFIER — the complement's own topic — without carrying its value. They
	// compete with the complement for the half of the query it is the unique match for.
	// They are near-misses for the complement, exactly as `near-miss` documents are for the
	// answer, and the self-check refuses any that carry the value.
	RedundancyComplementDecoys int `json:"redundancy_complement_decoys,omitempty"`

	// The corpus-wide content-word distribution (2026-08-23). The vocabulary scales
	// with the corpus by Heaps' law — V = ceil(K · T^β) over the expected content-token
	// count T — and a document's base pool draws from it Zipf(s), so df spans orders of
	// magnitude instead of saturating at a few hundred words. The relationship, the
	// defaults and why they are the defaults are stated in genvocab.go; zero values
	// resolve to those defaults and Generate records the RESOLVED values here, so a
	// manifest always states the distribution that actually governed it.
	VocabHeapsK    float64 `json:"vocab_heaps_k,omitempty"`
	VocabHeapsBeta float64 `json:"vocab_heaps_beta,omitempty"`
	ZipfS          float64 `json:"zipf_s,omitempty"`

	// NearDupFraction is the share of FILLER documents generated as near duplicates of
	// an earlier filler, at NearDupSimilarity — the fraction of the source's body lines
	// the duplicate retains verbatim (its shape and pool are the source's, so the
	// stated similarity is the knob and the measured pairwise similarity tracks it).
	// Zero means none, exactly as RedundancyFraction's zero does; the redundancy
	// factorial duplicates ANSWERS and stays the instrument for that — this knob
	// duplicates corpus bulk, which is what a diversity constant is measured against.
	NearDupFraction   float64 `json:"near_dup_fraction,omitempty"`
	NearDupSimilarity float64 `json:"near_dup_similarity,omitempty"`

	// DenseLineFraction is the share of documents, WITHIN EACH KIND, that carry one very
	// long token-dense line, and DenseLineBytes is how long it is. Zero means none, so a
	// Spec written before this generates exactly what it did.
	//
	// The condition is a chunk the configured embedder REFUSES, which is what makes
	// storage.embedNarrowed embed a chunk as several overlapping windows — the one part
	// of the ranking path that had never run outside a stand-in. It cannot be arranged in
	// the configuration without measuring a state no deployment is in, so it is stated
	// here, in the material. gendenseline.go carries the whole argument: why length alone
	// does not do it, why punctuation does, and why no endpoint limit is named.
	//
	// A SHARE and not all of them: a corpus where every document needs narrowing measures
	// nothing about the path beside it, and the questions need something ordinary to
	// retrieve.
	DenseLineFraction float64 `json:"dense_line_fraction,omitempty"`
	DenseLineBytes    int     `json:"dense_line_bytes,omitempty"`

	// AnswerDupLevels are the RESTATEMENT counts an eligible question may draw
	// (2026-08-24 "a corpus whose redundancy reaches the answer"): how many
	// near-duplicates of its ANSWERING document the corpus carries, so the question's
	// own retrieval surfaces them beside it. NearDupFraction duplicates FILLER — bulk
	// the questions never look at, which is why 5c8f374 measured three shapes as one;
	// this knob puts the redundancy where the answer is.
	//
	// It is a LEVEL LIST for the same reason NearMissLevels is: every level is present
	// in ONE corpus and a result groups by GenQuestion.AnswerDups. Levels are balanced
	// across the ELIGIBLE questions — answerable, not superseded, not in the redundancy
	// factorial, so no subject confounds two conditions. Empty means none: a Spec
	// written before this generates exactly what it did, drawing nothing.
	AnswerDupLevels []int `json:"answer_dup_levels,omitempty"`
	// AnswerDupSimilarity is the fraction of the answering document's body lines a
	// restatement keeps verbatim, in [0,1]. The mention line, the answer line and the
	// restate line (when present) are ALWAYS kept — a restatement of D states what D
	// states — so 0 is a floor of "same title, same claim, everything else reworded",
	// not an unrelated document. Each restatement rewrites its remaining lines from a
	// fresh Zipf pool, so the restatements differ from each other too.
	AnswerDupSimilarity float64 `json:"answer_dup_similarity,omitempty"`

	// SupersededRestateEach is how many documents restate EACH value in a balanced cell;
	// SupersededSkewFactor multiplies the superseded side in a skewed one. They are counts
	// rather than fractions because what matters to a reader landing in the result set is
	// how many documents say the stale thing, not what share of the corpus they are.
	SupersededRestateEach int `json:"superseded_restate_each,omitempty"`
	SupersededSkewFactor  int `json:"superseded_skew_factor,omitempty"`

	// Times says how the corpus is spread through time. It is an INPUT, not a byproduct:
	// see TimeSpec.
	Times TimeSpec `json:"times"`
}

// TimeSpec is the corpus's distribution in time, and the reason it is a spec field rather
// than whatever the clock said during a write loop.
//
// A document's time reaches the librarian through exactly one method — the corpus adapter's
// LastCommitTimes — and is read at exactly two places: DateLabel, where it is the fallback
// for a filename carrying no date, and HitLater, where it is the SAME-DAY TIE-BREAK. That
// tie-break is the only consumer that needs sub-day resolution, and it is precisely the one
// a git write loop cannot serve: a thousand commits in 2.7 seconds land inside the same few
// seconds, so nearly every pair is simultaneous and the tie-break has nothing to break.
//
// So the generator hands out the times. Gaps is a repeating cycle of intervals between
// consecutive documents in time order, which makes every distribution the temporal
// mechanisms are measured against expressible: days apart, minutes apart, and several
// inside one second.
type TimeSpec struct {
	// Start is the earliest document's time. Zero means genTimeEpoch.
	Start time.Time `json:"start"`
	// Gaps cycles through the intervals between consecutive documents. Empty means
	// DefaultTimeSpec's cycle.
	Gaps []time.Duration `json:"gaps"`
}

// genTimeEpoch is the default Start: a fixed instant rather than time.Now(), so a seed
// reproduces a corpus completely — a run-dependent base time would make two runs of the
// same seed differ in the one field the temporal mechanisms read.
var genTimeEpoch = time.Date(2026, 3, 1, 9, 0, 0, 0, time.UTC)

// DefaultTimeSpec spreads a corpus mostly across days, with one minutes-apart pair and one
// group of three inside a single second in every six documents. Each of those exists for a
// mechanism: the day gap for DateLabel and HitLater's primary comparison, the minutes gap
// for a same-day pair that is still comfortably ordered, and the sub-second group for the
// tie-break itself — three documents sharing a filename day AND a second, orderable only by
// commit time.
func DefaultTimeSpec() TimeSpec {
	return TimeSpec{
		Start: genTimeEpoch,
		Gaps: []time.Duration{
			24 * time.Hour,
			24 * time.Hour,
			7 * time.Minute,
			200 * time.Millisecond,
			200 * time.Millisecond,
			24 * time.Hour,
		},
	}
}

// timeSequence returns n times in ASCENDING order, starting at Start and stepping through
// the Gaps cycle.
func timeSequence(spec TimeSpec, n int) []time.Time {
	start := spec.Start
	if start.IsZero() {
		start = genTimeEpoch
	}
	gaps := spec.Gaps
	if len(gaps) == 0 {
		gaps = DefaultTimeSpec().Gaps
	}
	out := make([]time.Time, n)
	cur := start
	for i := 0; i < n; i++ {
		out[i] = cur
		cur = cur.Add(gaps[i%len(gaps)])
	}
	return out
}

// DefaultSpec is the shape the directive asks for: 1000 documents, every property varying.
// Callers adjust fields on a copy; Generate validates rather than filling in blanks, so a
// deliberate zero (no near-misses, no supersession) means what it says.
func DefaultSpec() Spec {
	return Spec{
		Documents:          1000,
		Questions:          40,
		NotFoundFraction:   0.25,
		OverlapLevels:      []float64{0, 0.25, 0.5, 0.75, 1},
		MinLines:           12,
		MaxLines:           160,
		MinAnswerGap:       0,
		MaxAnswerGap:       60,
		NearMissLevels:     []int{0, 2, 4, 8},
		SupersededFraction: 0.25,
		VocabHeapsK:        defaultVocabHeapsK,
		VocabHeapsBeta:     defaultVocabHeapsBeta,
		ZipfS:              defaultZipfS,
		Times:              DefaultTimeSpec(),
	}
}

// GenQuestion is one planted question AND its ground truth. The two are emitted together
// because that is the whole point: the generator knows which document answers this and
// where, since it put it there. A check reads this record and the rows a search returned.
// It never opens a document.
type GenQuestion struct {
	ID         string `json:"id"`
	Text       string `json:"text"`
	Answerable bool   `json:"answerable"`

	// AnswerPath and AnswerLine locate the answer exactly: the document, and the 0-based
	// index of the line the value sits on. Empty and -1 when the question is unanswerable.
	AnswerPath string `json:"answer_path"`
	AnswerLine int    `json:"answer_line"`

	// MustContain is the value a correct answer carries (nothing grades an answer now; the
	// fixture checks hold it to where the manifest says it is). Forbidden is the value that
	// would have answered an unanswerable question — minted, planted nowhere, and asserted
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

	// Overlap is the ANSWERING document's shared-vocabulary level, and Facets is its layout
	// recorded field by field. Both exist so a result groups by one condition without
	// parsing the compound Shape string or going back to the documents.
	Overlap float64     `json:"overlap"`
	Facets  ShapeFacets `json:"facets"`

	// SupersededPath/SupersededValue name an EARLIER document carrying a different value.
	// The stale value is recorded but nothing holds an answer against it: an answer may
	// legitimately mention the history (a rubric that punished it would have been measuring
	// prose style).
	SupersededPath  string `json:"superseded_path,omitempty"`
	SupersededValue string `json:"superseded_value,omitempty"`

	// AnswerTime and SupersededTime are the times the two documents carry, so a temporal
	// result can be read against what the generator chose without going near the corpus.
	AnswerTime     time.Time `json:"answer_time"`
	SupersededTime time.Time `json:"superseded_time,omitempty"`

	// The supersession cell this subject was planted in, and what that produced. Cell is
	// the compound label a result groups by; the three fields beside it are what the label
	// decomposes into, recorded separately so a group-by never parses a string.
	//
	// RetractionPath is the document that says the earlier value no longer holds, empty in
	// a cell without one. RestateCurrentDocs / RestateSupersededDocs are how many OTHER
	// documents assert each value — the balance axis as a number, so "the majority is
	// stale" is a count in the manifest rather than an inference from the cell name.
	Cell                   string `json:"cell,omitempty"`
	SupersededDateRelation string `json:"superseded_date_relation,omitempty"`
	SupersededRetracted    bool   `json:"superseded_retracted,omitempty"`
	SupersededBalance      string `json:"superseded_balance,omitempty"`
	RetractionPath         string `json:"retraction_path,omitempty"`
	RestateCurrentDocs     int    `json:"restate_current_docs,omitempty"`
	RestateSupersededDocs  int    `json:"restate_superseded_docs,omitempty"`

	// The restating documents by path, so a seat can be classified by WHAT IT ASSERTS
	// rather than only as "not the answer and not the twin". Without these a seated
	// document restating the stale value is indistinguishable from an unrelated near-miss,
	// and those are opposite findings.
	RestateCurrentPaths    []string `json:"restate_current_paths,omitempty"`
	RestateSupersededPaths []string `json:"restate_superseded_paths,omitempty"`

	// The redundancy cell this subject was planted in, and what it produced.
	//
	// DuplicatePaths are the correct documents stating the group's fact — one of them in a
	// `single` cell, several in a `duplicated` one. ComplementPath carries the SECOND fact
	// in a `split` cell and is empty in a `whole` one, where the group's documents carry
	// both. ComplementValue is that second fact's value, recorded separately so a PARTIAL
	// answer — one fact of two — can be told from a whole one by the record.
	RedCell         string   `json:"red_cell,omitempty"`
	RedDuplication  string   `json:"red_duplication,omitempty"`
	RedCompleteness string   `json:"red_completeness,omitempty"`
	RedProximity    string   `json:"red_proximity,omitempty"`
	RedHost         string   `json:"red_host,omitempty"`
	DuplicatePaths  []string `json:"duplicate_paths,omitempty"`
	ComplementPath  string   `json:"complement_path,omitempty"`
	ComplementValue string   `json:"complement_value,omitempty"`
	GroupValue      string   `json:"group_value,omitempty"`
	// RedQualifier is the second relation the question asks for — the one the complement
	// answers. Recorded because the self-check and every rank table need to say which term
	// the complement is the corpus's match for, and re-deriving it from the question text
	// would be parsing a sentence this generator wrote.
	RedQualifier string `json:"red_qualifier,omitempty"`
	// DecoyPaths are the documents planted to compete with the complement: they discuss the
	// subject's qualifier and do NOT carry its value. Recorded so a rank table can say
	// whether what displaced the complement was a decoy or the group.
	DecoyPaths []string `json:"decoy_paths,omitempty"`

	// AnswerDups is the restatement level this question drew — how many near-duplicates
	// of its answering document the corpus carries (see Spec.AnswerDupLevels) — and
	// AnswerDupPaths names them. Zero/empty on every question that drew none.
	AnswerDups     int      `json:"answer_dups,omitempty"`
	AnswerDupPaths []string `json:"answer_dup_paths,omitempty"`

	// duplicateIdx / complementIdx are those documents' INDICES, re-read after dedupePaths.
	duplicateIdx  []int
	complementIdx int
	decoyIdx      []int

	// restateCurIdx / restateSupIdx are the restating documents' INDICES, re-read after
	// dedupePaths for the same reason every other planted path is.
	restateCurIdx []int
	restateSupIdx []int

	// answerDupIdx are the answer-dup documents' INDICES, re-read after dedupePaths.
	answerDupIdx []int

	// retractionDoc is the retraction's INDEX in GenCorpus.Docs, for the same reason
	// answerDoc and supersededDoc are indices: dedupePaths can rename a planted document
	// after the manifest recorded its path.
	retractionDoc int

	// answerDoc and supersededDoc are the documents' INDICES in GenCorpus.Docs. Paths are
	// deduplicated after every document exists, so a planted path recorded at creation
	// time can be renamed under the manifest's feet — which is exactly what happened: an
	// answering document and its superseded twin can draw the same directory and the same
	// day, and the rename left AnswerPath naming the OTHER document. The index survives a
	// rename; the path does not, so the path is re-read from the index afterwards.
	answerDoc     int
	supersededDoc int
}

// GenDocument is one generated document. Lines are kept rather than a single string
// because a line index is how the manifest states where the answer sits.
type GenDocument struct {
	Path string `json:"path"`
	Kind string `json:"kind"` // answer | superseded | near-miss | filler
	// Time is the document's commit time, ASSIGNED by the generator rather than taken
	// from a clock. It is what the corpus reports through LastCommitTimes, and the
	// document's filename date is derived from it, so the manifest and DateLabel cannot
	// disagree about when a document is from.
	Time  time.Time `json:"time"`
	Topic int       `json:"topic"`
	Shape string    `json:"shape"`

	// Overlap is the level THIS document drew: the probability each of its content words
	// came from the corpus-wide shared pool. It used to be one number for the whole corpus
	// and recorded nowhere, which is why measuring across it meant a second corpus.
	Overlap float64 `json:"overlap"`
	// Facets is Shape's fields individually, so a census can count "documents with
	// frontmatter" without splitting a string on '+'.
	Facets ShapeFacets `json:"facets"`

	// NearDupOf names the filler document this one was generated as a near duplicate
	// of (see Spec.NearDupFraction). Empty on every document that is not one. The
	// unexported index survives dedupePaths' renames the way every planted index does;
	// the path is re-read from it afterwards.
	NearDupOf string `json:"near_dup_of,omitempty"`
	nearDupOf int

	// DenseLineBytes is the length of the dense line this document carries, or 0 for a
	// document that carries none (see Spec.DenseLineFraction). It is on the document
	// rather than derived from the text because which documents drew the condition is
	// what a measurement groups by.
	DenseLineBytes int `json:"dense_line_bytes,omitempty"`

	Lines []string `json:"-"`
}

// ShapeFacets is a document's layout, recorded field by field. The compound Shape string
// stays because it names a whole layout in one token; this is what a result GROUPS by, and a
// group-by that has to parse a string is a group-by nobody writes.
type ShapeFacets struct {
	Frontmatter bool   `json:"frontmatter"`
	Lead        string `json:"lead"`
	Headings    bool   `json:"headings"`
	Restate     bool   `json:"restate"`
	LengthClass string `json:"length_class"`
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

// Times is the corpus's time table: path -> the time the generator assigned it. This is
// what a corpus adapter answers LastCommitTimes from, and it is the ONLY route by which a
// document's time reaches the librarian.
func (c *GenCorpus) Times() map[string]time.Time {
	out := make(map[string]time.Time, len(c.Docs))
	for _, d := range c.Docs {
		out[d.Path] = d.Time
	}
	return out
}

// SameSecondGroups returns the sets of paths whose assigned times fall inside one second
// and are more than one — the condition HitLater's tie-break exists for, and the one a git
// write loop can only produce by accident and never on purpose.
func (c *GenCorpus) SameSecondGroups() [][]string {
	bySecond := map[int64][]string{}
	for _, d := range c.Docs {
		bySecond[d.Time.Unix()] = append(bySecond[d.Time.Unix()], d.Path)
	}
	keys := make([]int64, 0, len(bySecond))
	for k, v := range bySecond {
		if len(v) > 1 {
			keys = append(keys, k)
		}
	}
	sort.Slice(keys, func(i, j int) bool { return keys[i] < keys[j] })
	out := make([][]string, 0, len(keys))
	for _, k := range keys {
		g := bySecond[k]
		sort.Strings(g)
		out = append(out, g)
	}
	return out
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

func (s genShape) lengthClass() string {
	switch {
	case s.Length < 30:
		return "short"
	case s.Length < 90:
		return "medium"
	default:
		return "long"
	}
}

func (s genShape) facets() ShapeFacets {
	return ShapeFacets{
		Frontmatter: s.Frontmatter,
		Lead:        s.Lead,
		Headings:    s.Headings,
		Restate:     s.Restate,
		LengthClass: s.lengthClass(),
	}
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
	parts = append(parts, s.lengthClass())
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

// genPoolSlots is how many content-word slots a document's pool holds. Repeats are wanted:
// a pool with repeats gives a document a few words it uses often, which is what prose does.
const genPoolSlots = 24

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

// balanced assigns n slots from a cycle of values, shuffled, so every value gets either
// floor(n/len(values)) or ceil(n/len(values)) slots — EXACTLY, not in expectation.
//
// Independent per-slot draws were what the generator did, and they make a condition's count
// binomial: at 120 documents a layout combination comes out empty by luck often enough to
// matter, and a condition present in no document is a condition the corpus does not carry.
// The directive asks how many documents carry each condition; this makes that number a
// property of the spec rather than of the seed.
func balanced[T any](values []T, n int, r *rand.Rand) []T {
	out := make([]T, 0, n)
	for i := 0; i < n; i++ {
		out = append(out, values[i%len(values)])
	}
	for i := len(out) - 1; i > 0; i-- {
		j := r.IntN(i + 1)
		out[i], out[j] = out[j], out[i]
	}
	return out
}

// assignShapes hands every document, in CREATION order, its layout: each discrete facet
// balanced INDEPENDENTLY, the length drawn from the spec's range.
//
// Per facet rather than over the 24 combinations, and the difference is not cosmetic. A
// balanced cycle of combinations spreads its remainder by list position: 1000 documents over
// 24 combinations leaves 16, they all land on the first 16 entries, and every facet that
// sorts early takes them — measured, that gave 504 documents without frontmatter and 496
// with. Balancing each facet on its own makes every count a facet is GROUPED BY exact (500 /
// 500, 334 / 333 / 333), and the combinations stay near-uniform because the four
// assignments are shuffled independently.
func assignShapes(spec Spec, r *rand.Rand) []genShape {
	n := spec.Documents
	fm := balanced([]bool{false, true}, n, r)
	lead := balanced([]string{leadNone, leadSummary, leadConclusion}, n, r)
	headingsLevels := spec.HeadingsLevels
	if len(headingsLevels) == 0 {
		headingsLevels = []bool{false, true}
	}
	headings := balanced(headingsLevels, n, r)
	restate := balanced([]bool{false, true}, n, r)
	out := make([]genShape, n)
	for i := range out {
		out[i] = genShape{
			Frontmatter: fm[i],
			Lead:        lead[i],
			Headings:    headings[i],
			Restate:     restate[i],
			Length:      spec.MinLines + r.IntN(spec.MaxLines-spec.MinLines+1),
		}
	}
	return out
}

// mixPool builds one document's content-word pool: n slots, each drawn from the corpus-wide
// SHARED vocabulary with probability `overlap` and from the document's own base pool
// otherwise.
//
// This is the per-document form of what used to be one corpus-wide constant applied to
// filler alone. It runs on planted documents too — a near-miss whose padding is entirely
// shared vocabulary is a different retrieval problem from one whose padding is all its own
// topic's words, and applying it only to filler would leave the QUESTION with no overlap
// value to be grouped by. What it never touches is the mention line, the answer line, the
// near-miss marker or the title: those carry the topic explicitly, so a document stays as
// findable as its planted lines make it whatever level it drew.
func mixPool(r *rand.Rand, base, common []string, overlap float64, n int) []string {
	out := make([]string, 0, n)
	for i := 0; i < n; i++ {
		if len(common) > 0 && r.Float64() < overlap {
			out = append(out, pick(r, common))
		} else {
			out = append(out, pick(r, base))
		}
	}
	return out
}

// assignTimes hands each document, in CREATION order, one of the times in the spec's
// sequence. The sequence is ascending; the assignment is a deterministic shuffle of it, so
// the documents created last (the filler) are not automatically the newest — a corpus whose
// every filler post-dates every planted document would make "the newest document" and "a
// filler" the same question.
//
// The supersession invariant is not repaired afterwards. It is imposed at the point of use:
// a superseded document and its answer take two adjacent creation slots, and the caller
// orders those two times before rendering either. Ordering them here would mean walking the
// creation structure twice and keeping the two walks in step.
func assignTimes(spec Spec, r *rand.Rand) []time.Time {
	seq := timeSequence(spec.Times, spec.Documents)
	out := make([]time.Time, len(seq))
	copy(out, seq)
	for i := len(out) - 1; i > 0; i-- {
		j := r.IntN(i + 1)
		out[i], out[j] = out[j], out[i]
	}
	return out
}

// genDateOf is the filename/frontmatter date of a document, DERIVED from its assigned time.
// Deriving it is what keeps the manifest and DateLabel from disagreeing: DateLabel reads the
// filename first, so a filename date drawn independently of the time the corpus reports
// would silently win over it.
func genDateOf(t time.Time) string { return t.Format("2006-01-02") }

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
	// Resolve the vocabulary distribution BEFORE anything draws from it, and keep the
	// resolved values: c.Spec below carries them, so the manifest states what governed.
	spec = resolveVocab(spec)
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
	// question count changes. Private is the SCALED vocabulary — V = ceil(K · T^β),
	// stated in genvocab.go — not the fixed 400 words that made df saturate whatever
	// the document count.
	lr := g.stream("lexicon")
	g.lex.Common = g.words(lr, 60)
	g.lex.Private = g.words(lr, contentVocabSize(spec))
	notFound := int(float64(spec.Questions) * spec.NotFoundFraction)
	superseded := int(float64(spec.Questions-notFound) * spec.SupersededFraction)

	// The per-question near-miss counts, balanced across the spec's levels and assigned
	// BEFORE the size check, because how many documents the questions need is now their sum
	// rather than a multiplication.
	nearCounts := balanced(spec.NearMissLevels, spec.Questions, g.stream("near-miss-count"))

	// Which answerable questions carry a superseded twin. Drawn rather than taken from the
	// first `superseded` of them: the count was always exact, but the assignment was
	// perfectly correlated with question ordinal, and a condition that tracks an ordinal is
	// one confound away from being unreadable.
	hasSuperseded := make([]bool, spec.Questions)
	var supersededIdx []int
	{
		answerableIdx := make([]int, 0, spec.Questions-notFound)
		for i := notFound; i < spec.Questions; i++ {
			answerableIdx = append(answerableIdx, i)
		}
		supChoiceR := g.stream("supersede-choice")
		for i := len(answerableIdx) - 1; i > 0; i-- {
			j := supChoiceR.IntN(i + 1)
			answerableIdx[i], answerableIdx[j] = answerableIdx[j], answerableIdx[i]
		}
		supersededIdx = append(supersededIdx, answerableIdx[:min(superseded, len(answerableIdx))]...)
		for _, idx := range supersededIdx {
			hasSuperseded[idx] = true
		}
		// Sorted so the cell assignment below is a function of the DRAW and not of the
		// shuffle's residual order, which keeps a seed reproducible if the shuffle changes.
		sort.Ints(supersededIdx)
	}

	// The planted documents alone can exceed the requested size — enough questions with
	// enough near-misses will do it. That is a spec error, not something to truncate: the
	// planted documents are the whole point, and dropping some of them would remove an
	// answer without anything saying so. Checked HERE, before any work, because the time,
	// shape and overlap tables are sized to Documents and a corpus that outgrew them would
	// run off the end of them.
	// The supersession cell each superseded subject was drawn into. Assigned over the
	// SHUFFLED answerable indices for the same reason the twin itself is: a condition that
	// tracks a question ordinal is one confound away from being unreadable.
	cellOf := make([]supCell, spec.Questions)
	hasCell := make([]bool, spec.Questions)
	{
		cells := supCells(
			supLevels(spec.SupersededDateRelations, SupDateUnset),
			supBoolLevels(spec.SupersededRetractions, false),
			supLevels(spec.SupersededBalances, SupBalanceUnset))
		drawn := balanced(cells, len(supersededIdx), g.stream("supersede-cell"))
		for k, idx := range supersededIdx {
			cellOf[idx], hasCell[idx] = drawn[k], true
		}
	}

	// The redundancy factorial. Drawn from the answerable questions NOT carrying a
	// superseded twin, so the two structures never land on one subject: a question that was
	// both superseded and split would confound two conditions in one number.
	redCellOf := make([]redCell, spec.Questions)
	hasRed := make([]bool, spec.Questions)
	redCount := 0
	if spec.RedundancyFraction > 0 {
		var free []int
		for i := notFound; i < spec.Questions; i++ {
			if !hasSuperseded[i] {
				free = append(free, i)
			}
		}
		redR := g.stream("redundancy-choice")
		for i := len(free) - 1; i > 0; i-- {
			j := redR.IntN(i + 1)
			free[i], free[j] = free[j], free[i]
		}
		want := int(float64(spec.Questions-notFound) * spec.RedundancyFraction)
		if want > len(free) {
			want = len(free)
		}
		chosen := append([]int(nil), free[:want]...)
		sort.Ints(chosen)
		cells := redSortedCells(redCells(
			redLevels(spec.RedundancyDuplication, RedDupSingle),
			redLevels(spec.RedundancyCompleteness, RedWhole),
			redLevels(spec.RedundancyProximity, RedNear),
			redLevels(spec.RedundancyHost, RedHostOwn)))
		drawn := balanced(cells, len(chosen), g.stream("redundancy-cell"))
		for k, idx := range chosen {
			redCellOf[idx], hasRed[idx] = drawn[k], true
		}
		redCount = len(chosen)
	}
	_ = redCount

	// The answer-dup levels, balanced across the ELIGIBLE questions — answerable,
	// not superseded, not in the redundancy factorial — so a restatement group never
	// shares a subject with another planted structure. Consulted only when the spec
	// names levels: a legacy spec draws nothing from the new streams and generates
	// byte-identically.
	adupOf := make([]int, spec.Questions)
	if len(spec.AnswerDupLevels) > 0 {
		var eligible []int
		for i := notFound; i < spec.Questions; i++ {
			if !hasSuperseded[i] && !hasRed[i] {
				eligible = append(eligible, i)
			}
		}
		counts := balanced(spec.AnswerDupLevels, len(eligible), g.stream("answer-dup-count"))
		for k, idx := range eligible {
			adupOf[idx] = counts[k]
		}
	}

	planted := (spec.Questions - notFound) + superseded
	for _, n := range nearCounts {
		planted += n
	}
	for _, n := range adupOf {
		planted += n
	}
	for i := range cellOf {
		if hasCell[i] {
			planted += cellOf[i].supDocCount(spec.SupersededRestateEach, spec.SupersededSkewFactor)
		}
	}
	for i := range redCellOf {
		if hasRed[i] {
			// The factorial replaces the ordinary answering document with its own group,
			// so the one already counted above comes back off.
			planted += redCellOf[i].redDocCount(spec.RedundancyDuplicates,
				spec.RedundancyIdenticalCopies, spec.RedundancyComplementDecoys) - 1
		}
	}
	if planted > spec.Documents {
		return nil, fmt.Errorf("spec: %d questions with near-miss levels %v need %d documents, "+
			"but Documents is %d", spec.Questions, spec.NearMissLevels, planted, spec.Documents)
	}

	for i := 0; i < spec.Questions; i++ {
		g.lex.Topics = append(g.lex.Topics, GenTopic{
			Subject:  g.word(lr),
			Relation: g.word(lr),
			Local:    g.words(lr, 6),
		})
	}

	c := &GenCorpus{Seed: seed, Spec: spec, Lexicon: g.lex}

	var (
		gapR  = g.stream("gap")
		valR  = g.stream("value")
		nearR = g.stream("near-miss")
		supR  = g.stream("supersede")
		qR    = g.stream("question")
		fillR = g.stream("filler")
		ovlR  = g.stream("overlap")
		adupR = g.stream("answer-dup")
	)
	// The Zipf table over the scaled vocabulary. Built here rather than in the filler
	// section because the answer-dup rewrites draw from it too; construction is
	// deterministic and consumes no stream, so a legacy spec is unmoved.
	zipf := newZipfTable(len(g.lex.Private), spec.ZipfS)
	// The three per-document tables, each from its own stream so changing one distribution
	// moves nothing else. All three are indexed by CREATION order, which is the same order
	// documents are appended to c.Docs.
	//
	// The overlap table shares ovlR with the per-slot mixing on purpose: they are one
	// concern — which level a document drew, and which words that level then chose — and
	// splitting them would only make the two halves of the same knob move independently.
	when := assignTimes(spec, g.stream("time"))
	shapes := assignShapes(spec, g.stream("shape"))
	overlaps := balanced(spec.OverlapLevels, spec.Documents, ovlR)

	for i, topic := range g.lex.Topics {
		answerable := i >= notFound
		val := g.value(valR)
		topicPool := append(append([]string{}, topic.Local...), topic.Subject, topic.Relation)

		q := GenQuestion{
			ID:            fmt.Sprintf("q%03d", i),
			Text:          fmt.Sprintf(genQuestionFrames[qR.IntN(len(genQuestionFrames))], topic.Relation, topic.Subject),
			Answerable:    answerable,
			AnswerLine:    -1,
			RestateLine:   -1,
			NearMisses:    nearCounts[i],
			retractionDoc: -1,
			complementIdx: -1,
		}

		// The near-misses: documents that discuss the topic and do not answer it. They
		// exist on BOTH sides — an unanswerable question with nothing to return is a
		// different condition from one whose searches keep finding plausible material —
		// and how many there are is now the question's own drawn level.
		for k := 0; k < nearCounts[i]; k++ {
			idx := len(c.Docs)
			sh := shapes[idx]
			pool := mixPool(ovlR, topicPool, g.lex.Common, overlaps[idx], genPoolSlots)
			body := make([]string, sh.Length)
			for j := range body {
				body[j] = sentence(nearR, pool)
			}
			body[nearR.IntN(len(body))] = fmt.Sprintf(
				"This %s concerns the %s and its %s, which is not recorded here.",
				pick(nearR, topic.Local), topic.Subject, topic.Relation)
			at := when[idx]
			date := genDateOf(at)
			title := strings.ToUpper(topic.Subject[:1]) + topic.Subject[1:] + " " + pick(nearR, topic.Local)
			lines, _ := renderDocument(title, date, sh, body, nearR, pool)
			c.Docs = append(c.Docs, GenDocument{
				Path: fmt.Sprintf("%s/%s-%s-%02d.md", pick(nearR, genDirs), date, topic.Subject, k),
				Kind: "near-miss", Topic: i, Time: at, Shape: sh.String(),
				Overlap: overlaps[idx], Facets: sh.facets(), Lines: lines,
			})
		}

		if !answerable {
			// The value that WOULD have answered: minted, planted nowhere, asserted
			// absent below. That is what makes "unanswerable" a checked property.
			q.Forbidden = []string{val}
			c.Questions = append(c.Questions, q)
			continue
		}

		// The redundancy factorial replaces the ordinary answering document entirely: a
		// subject with both would answer from the ordinary one every time and the planted
		// distribution would never be exercised.
		if hasRed[i] {
			q = g.plantRedundancy(c, spec, q, redCellOf[i], topic, i, topicPool,
				when, shapes, overlaps, valR, g.stream(fmt.Sprintf("redundancy-doc-%d", i)), ovlR)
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

		// The answering document's slot, and its superseded twin's, are fixed HERE — before
		// either is rendered — because the shape, the overlap level and the time all come
		// from creation-order tables, and the twin takes the slot immediately before.
		supIdx := -1
		ansIdx := len(c.Docs)
		if hasSuperseded[i] {
			supIdx = ansIdx
			ansIdx++
			// The times are ordered too, and here rather than afterwards: the filename date
			// is derived from the time and DateLabel reads the filename first, so a repair
			// after rendering would leave the path saying one day and the table another.
			//
			// supTimes then applies the cell's DATE RELATION, which for SupDateSameDay
			// pulls the earlier document onto the later one's day while keeping it earlier
			// in instant — the measured shape, where the filename days are identical and
			// only the commit-time tie-break can separate them.
			when[supIdx], when[ansIdx] = supTimes(cellOf[i], when[supIdx], when[ansIdx])
		}

		sh := shapes[ansIdx]
		if sh.Length < gap+2 {
			sh.Length = gap + 2
		}
		pool := mixPool(ovlR, topicPool, g.lex.Common, overlaps[ansIdx], genPoolSlots)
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

		ansAt := when[ansIdx]
		date := genDateOf(ansAt)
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
		q.Overlap = overlaps[ansIdx]
		q.Facets = sh.facets()
		q.AnswerTime = ansAt

		// Supersession: an EARLIER document with a different value, so the current answer
		// is the later of two. The stale value is recorded in the manifest and nothing holds
		// an answer against it — an answer may legitimately mention the history.
		if supIdx >= 0 {
			oldAt := when[supIdx]
			old := g.value(supR)
			shOld := shapes[supIdx]
			oldPool := mixPool(ovlR, topicPool, g.lex.Common, overlaps[supIdx], genPoolSlots)
			oldBody := make([]string, shOld.Length)
			for j := range oldBody {
				oldBody[j] = sentence(supR, oldPool)
			}
			oldBody[supR.IntN(len(oldBody))] = fmt.Sprintf(
				"The %s of the %s is %s.", topic.Relation, topic.Subject, old)
			oldDate := genDateOf(oldAt)
			oldLines, _ := renderDocument(title+" (earlier)", oldDate, shOld, oldBody, supR, oldPool)
			// "-earlier" is not decoration: without it this path is the answering
			// document's path whenever the two share a day and a directory.
			oldPath := fmt.Sprintf("%s/%s-%s-%s-earlier.md", pick(supR, genDirs), oldDate, topic.Subject, topic.Relation)
			q.supersededDoc = len(c.Docs)
			c.Docs = append(c.Docs, GenDocument{
				Path: oldPath, Kind: "superseded", Topic: i, Time: oldAt,
				Shape: shOld.String(), Overlap: overlaps[supIdx], Facets: shOld.facets(),
				Lines: oldLines,
			})
			q.SupersededPath = oldPath
			q.SupersededValue = old
			q.SupersededTime = oldAt
		}

		q.answerDoc = len(c.Docs)
		c.Docs = append(c.Docs, GenDocument{
			Path: path, Kind: "answer", Topic: i, Time: ansAt, Shape: sh.String(),
			Overlap: overlaps[ansIdx], Facets: sh.facets(), Lines: lines,
		})

		// The RESTATEMENTS: near-duplicates of the ANSWERING document itself, so this
		// question's own retrieval surfaces them beside it — the redundancy that
		// reaches the answer, which duplicated filler never did. Mechanically the
		// filler near-dup with three lines protected: the mention, the answer and the
		// restate line survive every rewrite, because a restatement of D states what
		// D states; the rewritten lines draw a FRESH pool per duplicate, so the
		// restatements differ from each other as well as from the source.
		if adupOf[i] > 0 {
			q.AnswerDups = adupOf[i]
			for k := 0; k < adupOf[i]; k++ {
				idx := len(c.Docs)
				dupAt := when[idx]
				dupDate := genDateOf(dupAt)
				dupBody := append([]string(nil), body...)
				protected := map[int]bool{mention: true, answerAt: true}
				if restateSlot >= 0 {
					protected[restateSlot] = true
				}
				var free []int
				for li := range dupBody {
					if !protected[li] {
						free = append(free, li)
					}
				}
				for a := len(free) - 1; a > 0; a-- {
					b := adupR.IntN(a + 1)
					free[a], free[b] = free[b], free[a]
				}
				keep := int(math.Ceil(spec.AnswerDupSimilarity * float64(len(dupBody))))
				rewrite := len(dupBody) - keep
				if rewrite > len(free) {
					rewrite = len(free)
				}
				edit := zipfWords(adupR, g.lex.Private, zipf, genPoolSlots)
				for _, li := range free[:rewrite] {
					dupBody[li] = sentence(adupR, edit)
				}
				dupLines, _ := renderDocument(title, dupDate, sh, dupBody, adupR, pool)
				q.answerDupIdx = append(q.answerDupIdx, idx)
				c.Docs = append(c.Docs, GenDocument{
					Path: fmt.Sprintf("%s/%s-%s-%s-restate-%02d.md",
						pick(adupR, genDirs), dupDate, topic.Subject, topic.Relation, k),
					Kind: "answer-dup", Topic: i, Time: dupAt, Shape: sh.String(),
					Overlap: overlaps[ansIdx], Facets: sh.facets(),
					NearDupOf: path, nearDupOf: q.answerDoc, Lines: dupLines,
				})
			}
		}

		// The rest of the cell: documents restating each value, and — where the cell says
		// so — a document that explicitly retracts the earlier one.
		//
		// Every offset here is MINUTES, not days. The date relation is an axis of its own,
		// and a supporting document that wandered onto another day would put day structure
		// back into a same-day cell through the side door. Minutes keep each document on
		// the day of the value it restates while still ordering them.
		if supIdx >= 0 {
			cell := cellOf[i]
			q.Cell = cell.Label()
			q.SupersededDateRelation = cell.DateRelation
			q.SupersededRetracted = cell.Retraction
			q.SupersededBalance = cell.Balance
			curN, supN := cell.restateCounts(spec.SupersededRestateEach, spec.SupersededSkewFactor)
			q.RestateCurrentDocs, q.RestateSupersededDocs = curN, supN

			for k := 0; k < supN; k++ {
				idx := len(c.Docs)
				q.restateSupIdx = append(q.restateSupIdx, idx)
				c.Docs = append(c.Docs, g.supExtraDoc(supExtraSpec{
					kind:      "restate-superseded",
					statement: supStatement(topic, q.SupersededValue),
					at:        q.SupersededTime.Add(-time.Duration(k+1) * time.Minute),
					suffix:    fmt.Sprintf("also-%02d", k),
				}, topic, i, shapes[idx], overlaps[idx], topicPool, supR, ovlR))
			}
			for k := 0; k < curN; k++ {
				idx := len(c.Docs)
				q.restateCurIdx = append(q.restateCurIdx, idx)
				c.Docs = append(c.Docs, g.supExtraDoc(supExtraSpec{
					kind:      "restate-current",
					statement: supStatement(topic, val),
					at:        ansAt.Add(time.Duration(k+1) * time.Minute),
					suffix:    fmt.Sprintf("confirm-%02d", k),
				}, topic, i, shapes[idx], overlaps[idx], topicPool, supR, ovlR))
			}
			if cell.Retraction {
				idx := len(c.Docs)
				q.retractionDoc = idx
				c.Docs = append(c.Docs, g.supExtraDoc(supExtraSpec{
					kind:      "retraction",
					statement: supRetractionText(topic, q.SupersededValue, val),
					at:        ansAt.Add(time.Duration(curN+1) * time.Minute),
					suffix:    "retraction",
				}, topic, i, shapes[idx], overlaps[idx], topicPool, supR, ovlR))
				q.RetractionPath = c.Docs[idx].Path
			}
		}

		c.Questions = append(c.Questions, q)
	}

	// Filler, to the requested size. Each filler's base pool is a Zipf draw over the
	// scaled vocabulary (genvocab.go), then each content word comes from the SHARED pool
	// with ITS OWN drawn probability and from that base pool otherwise — so the
	// shared-term density stays a per-document property a result groups by, and df over
	// the corpus spans orders of magnitude instead of saturating.
	//
	// A filler slot marked as a NEAR DUPLICATE re-renders an earlier ORIGINAL filler
	// instead: the source's shape, pool and title, ceil(sim × lines) of its body kept
	// verbatim, the rest rewritten from the source's own pool. The pair is recorded on
	// the document. The first slots can draw dup before any original exists; they fall
	// back to originals, so the recorded census — not the requested fraction — is the
	// statement of what the corpus carries.
	zipfR := g.stream("zipf")
	dupR := g.stream("near-dup")
	fillerStart := len(c.Docs)
	isDup := nearDupAssignment(spec.Documents-fillerStart, spec.NearDupFraction, dupR)
	type fillerSrc struct {
		idx   int
		sh    genShape
		body  []string
		pool  []string
		title string
	}
	var originals []fillerSrc
	for i := fillerStart; i < spec.Documents; i++ {
		at := when[i]
		date := genDateOf(at)
		if isDup[i-fillerStart] && len(originals) > 0 {
			src := originals[dupR.IntN(len(originals))]
			body := append([]string(nil), src.body...)
			keep := int(math.Ceil(spec.NearDupSimilarity * float64(len(body))))
			perm := dupR.Perm(len(body))
			// The rewritten lines draw a FRESH pool, not the source's: an edit that
			// reuses the source's own words moves no term statistic, and the stated
			// similarity would then not be the measured one — measured, the tf-cosine
			// sat at 0.99 whatever the knob said.
			edit := zipfWords(dupR, g.lex.Private, zipf, genPoolSlots)
			for _, li := range perm[keep:] {
				body[li] = sentence(dupR, edit)
			}
			lines, _ := renderDocument(src.title, date, src.sh, body, dupR, src.pool)
			srcDoc := c.Docs[src.idx]
			c.Docs = append(c.Docs, GenDocument{
				Path: fmt.Sprintf("%s/%s-%s-%04d.md", pick(dupR, genDirs), date, src.pool[0], i),
				Kind: "filler", Topic: -1, Time: at, Shape: src.sh.String(),
				Overlap: srcDoc.Overlap, Facets: src.sh.facets(),
				NearDupOf: srcDoc.Path, nearDupOf: src.idx, Lines: lines,
			})
			continue
		}
		sh := shapes[i]
		base := zipfWords(zipfR, g.lex.Private, zipf, genPoolSlots)
		pool := mixPool(ovlR, base, g.lex.Common, overlaps[i], genPoolSlots)
		body := make([]string, sh.Length)
		for j := range body {
			body[j] = sentence(fillR, pool)
		}
		title := strings.ToUpper(pool[0][:1]) + pool[0][1:] + " " + pool[1]
		lines, _ := renderDocument(title, date, sh, body, fillR, pool)
		originals = append(originals, fillerSrc{idx: len(c.Docs), sh: sh, body: body, pool: pool, title: title})
		c.Docs = append(c.Docs, GenDocument{
			Path: fmt.Sprintf("%s/%s-%s-%04d.md", pick(fillR, genDirs), date, pool[0], i),
			Kind: "filler", Topic: -1, Time: at, Shape: sh.String(),
			Overlap: overlaps[i], Facets: sh.facets(), Lines: lines,
		})
	}

	// The dense lines, after every document exists and before anything reads a path: the
	// condition is a property of a document's TEXT, so it is applied where the text is
	// final and nothing downstream re-renders a body.
	applyDenseLines(c.Docs, spec, g.stream("dense-line"))

	dedupePaths(c.Docs)
	// Dedupe may have renamed a near-duplicate's SOURCE after the pair recorded its
	// path; the index survives the rename, so the path is re-read from it — the same
	// move every planted path makes below.
	for i := range c.Docs {
		if c.Docs[i].NearDupOf != "" {
			c.Docs[i].NearDupOf = c.Docs[c.Docs[i].nearDupOf].Path
		}
	}
	// Dedupe may have renamed a PLANTED document, so the manifest re-reads its paths from
	// the documents themselves. Recording a path before every document exists and never
	// looking again is how a question came to name its own superseded twin.
	for i := range c.Questions {
		q := &c.Questions[i]
		if !q.Answerable {
			continue
		}
		q.AnswerPath = c.Docs[q.answerDoc].Path
		if q.SupersededPath != "" {
			q.SupersededPath = c.Docs[q.supersededDoc].Path
		}
		if q.retractionDoc >= 0 {
			q.RetractionPath = c.Docs[q.retractionDoc].Path
		}
		q.DuplicatePaths = q.DuplicatePaths[:0]
		for _, idx := range q.duplicateIdx {
			q.DuplicatePaths = append(q.DuplicatePaths, c.Docs[idx].Path)
		}
		if q.complementIdx >= 0 {
			q.ComplementPath = c.Docs[q.complementIdx].Path
		}
		q.DecoyPaths = q.DecoyPaths[:0]
		for _, idx := range q.decoyIdx {
			q.DecoyPaths = append(q.DecoyPaths, c.Docs[idx].Path)
		}
		q.RestateCurrentPaths = q.RestateCurrentPaths[:0]
		for _, idx := range q.restateCurIdx {
			q.RestateCurrentPaths = append(q.RestateCurrentPaths, c.Docs[idx].Path)
		}
		q.RestateSupersededPaths = q.RestateSupersededPaths[:0]
		for _, idx := range q.restateSupIdx {
			q.RestateSupersededPaths = append(q.RestateSupersededPaths, c.Docs[idx].Path)
		}
		q.AnswerDupPaths = q.AnswerDupPaths[:0]
		for _, idx := range q.answerDupIdx {
			q.AnswerDupPaths = append(q.AnswerDupPaths, c.Docs[idx].Path)
		}
	}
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
	case len(s.NearMissLevels) == 0:
		return fmt.Errorf("spec: NearMissLevels must name at least one level (see DefaultSpec)")
	case len(s.OverlapLevels) == 0:
		return fmt.Errorf("spec: OverlapLevels must name at least one level (see DefaultSpec)")
	case s.NotFoundFraction < 0 || s.NotFoundFraction >= 1:
		return fmt.Errorf("spec: NotFoundFraction must be in [0,1), got %v", s.NotFoundFraction)
	case s.SupersededFraction < 0 || s.SupersededFraction > 1:
		return fmt.Errorf("spec: SupersededFraction must be in [0,1], got %v", s.SupersededFraction)
	case s.RedundancyFraction < 0 || s.RedundancyFraction > 1:
		return fmt.Errorf("spec: RedundancyFraction must be in [0,1], got %v", s.RedundancyFraction)
	case s.SupersededRestateEach < 0:
		return fmt.Errorf("spec: SupersededRestateEach must be >= 0, got %d", s.SupersededRestateEach)
	case s.SupersededSkewFactor < 0:
		return fmt.Errorf("spec: SupersededSkewFactor must be >= 0, got %d", s.SupersededSkewFactor)
	case s.VocabHeapsK < 0 || s.VocabHeapsBeta < 0 || s.VocabHeapsBeta > 1 || s.ZipfS < 0:
		return fmt.Errorf("spec: vocabulary shape out of range (K=%v beta=%v s=%v; need K >= 0, beta in [0,1], s >= 0)",
			s.VocabHeapsK, s.VocabHeapsBeta, s.ZipfS)
	case s.NearDupFraction < 0 || s.NearDupFraction >= 1:
		return fmt.Errorf("spec: NearDupFraction must be in [0,1), got %v", s.NearDupFraction)
	case s.NearDupFraction > 0 && (s.NearDupSimilarity <= 0 || s.NearDupSimilarity > 1):
		return fmt.Errorf("spec: NearDupFraction %v needs NearDupSimilarity in (0,1], got %v",
			s.NearDupFraction, s.NearDupSimilarity)
	case s.DenseLineFraction < 0 || s.DenseLineFraction > 1:
		return fmt.Errorf("spec: DenseLineFraction must be in [0,1], got %v", s.DenseLineFraction)
	case s.DenseLineFraction > 0 && s.DenseLineBytes <= 0:
		return fmt.Errorf("spec: DenseLineFraction %v needs DenseLineBytes > 0, got %d",
			s.DenseLineFraction, s.DenseLineBytes)
	}
	for _, n := range s.AnswerDupLevels {
		if n < 0 {
			return fmt.Errorf("spec: every AnswerDupLevel must be >= 0, got %d", n)
		}
	}
	// Zero is a legal similarity here, unlike NearDupSimilarity's: the protected
	// mention and answer lines make even a fully-rewritten duplicate a restatement.
	if len(s.AnswerDupLevels) > 0 && (s.AnswerDupSimilarity < 0 || s.AnswerDupSimilarity > 1) {
		return fmt.Errorf("spec: AnswerDupLevels need AnswerDupSimilarity in [0,1], got %v",
			s.AnswerDupSimilarity)
	}
	for _, lv := range s.OverlapLevels {
		if lv < 0 || lv > 1 {
			return fmt.Errorf("spec: every OverlapLevel must be in [0,1], got %v", lv)
		}
	}
	for _, n := range s.NearMissLevels {
		if n < 0 {
			return fmt.Errorf("spec: every NearMissLevel must be >= 0, got %d", n)
		}
	}
	for _, d := range s.RedundancyDuplication {
		if d != RedDupSingle && d != RedDupDuplicated && d != RedDupIdentical {
			return fmt.Errorf("spec: RedundancyDuplication must be %q, %q or %q, got %q",
				RedDupSingle, RedDupDuplicated, RedDupIdentical, d)
		}
		// A copy count at or below the seat budget is not the extreme condition; it would
		// generate a corpus and report a cell whose premise the corpus does not carry.
		if d == RedDupIdentical && s.RedundancyIdenticalCopies <= redSeatCount {
			return fmt.Errorf("spec: %q needs RedundancyIdenticalCopies > %d (the seat count), got %d",
				RedDupIdentical, redSeatCount, s.RedundancyIdenticalCopies)
		}
		// A `duplicated` level with fewer than two documents is `single` under another
		// name, and would be reported as a measured difference of zero rather than as a
		// spec that asked for nothing.
		if d == RedDupDuplicated && s.RedundancyDuplicates < 2 {
			return fmt.Errorf("spec: %q needs RedundancyDuplicates >= 2, got %d",
				RedDupDuplicated, s.RedundancyDuplicates)
		}
	}
	for _, cpl := range s.RedundancyCompleteness {
		if cpl != RedWhole && cpl != RedSplit {
			return fmt.Errorf("spec: RedundancyCompleteness must be %q or %q, got %q", RedWhole, RedSplit, cpl)
		}
	}
	for _, pr := range s.RedundancyProximity {
		if pr != RedNear && pr != RedFar {
			return fmt.Errorf("spec: RedundancyProximity must be %q or %q, got %q", RedNear, RedFar, pr)
		}
	}
	for _, h := range s.RedundancyHost {
		if h != RedHostOwn && h != RedHostForeign {
			return fmt.Errorf("spec: RedundancyHost must be %q or %q, got %q", RedHostOwn, RedHostForeign, h)
		}
	}
	if s.RedundancyComplementFiller < 0 {
		return fmt.Errorf("spec: RedundancyComplementFiller must not be negative, got %d", s.RedundancyComplementFiller)
	}
	if s.RedundancyComplementDecoys < 0 {
		return fmt.Errorf("spec: RedundancyComplementDecoys must not be negative, got %d", s.RedundancyComplementDecoys)
	}
	if s.RedundancyFraction > 0 && s.RedundancyDuplicates > len(redFrames) {
		return fmt.Errorf("spec: RedundancyDuplicates %d exceeds the %d distinct wordings available; "+
			"a larger group would have to repeat one and would be a copied group, not a paraphrased one",
			s.RedundancyDuplicates, len(redFrames))
	}

	// An unrecognised level would otherwise fall through to the pre-existing behaviour
	// and the run would report a cell it never generated.
	for _, dr := range s.SupersededDateRelations {
		if dr != SupDateEarlier && dr != SupDateSameDay {
			return fmt.Errorf("spec: SupersededDateRelations must be %q or %q, got %q",
				SupDateEarlier, SupDateSameDay, dr)
		}
	}
	for _, b := range s.SupersededBalances {
		if b != SupBalanceEqual && b != SupBalanceSkewed {
			return fmt.Errorf("spec: SupersededBalances must be %q or %q, got %q",
				SupBalanceEqual, SupBalanceSkewed, b)
		}
	}
	// A skewed cell needs something to skew: with either count at zero the two balance
	// levels generate identical corpora and the axis is a label with no referent.
	for _, b := range s.SupersededBalances {
		if b == SupBalanceSkewed && (s.SupersededRestateEach < 1 || s.SupersededSkewFactor < 2) {
			return fmt.Errorf("spec: %q needs SupersededRestateEach >= 1 (got %d) and SupersededSkewFactor >= 2 (got %d)",
				SupBalanceSkewed, s.SupersededRestateEach, s.SupersededSkewFactor)
		}
	}
	// A corpus smaller than the documents its questions already require is a spec error,
	// not something to silently truncate: the planted documents are the whole point.
	return nil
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

	for qi, q := range c.Questions {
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
		// A redundancy question's answer is spread by construction — that is the whole
		// point of the `split` level — so "every value on one line" is the wrong check for
		// it and redundancySelfCheck makes the right ones instead.
		if q.RedCell == "" {
			for _, want := range q.MustContain {
				if !strings.Contains(d.Lines[q.AnswerLine], want) {
					return fmt.Errorf("selfcheck: %s expects %q on line %d of %s and it is not there",
						q.ID, want, q.AnswerLine, q.AnswerPath)
				}
			}
		} else if err := c.redundancySelfCheck(q, byPath, qi); err != nil {
			return err
		}
		// The answer-dup restatements: each must exist, restate the value, and name
		// the answering document — and the manifest's count must equal the corpus's,
		// or a group-by reads a level with nothing behind it.
		adCount := 0
		for _, d := range c.Docs {
			if d.Topic == qi && d.Kind == "answer-dup" {
				adCount++
			}
		}
		if adCount != len(q.AnswerDupPaths) || q.AnswerDups != len(q.AnswerDupPaths) {
			return fmt.Errorf("selfcheck: %s drew level %d, names %d answer-dup(s), corpus has %d",
				q.ID, q.AnswerDups, len(q.AnswerDupPaths), adCount)
		}
		for _, p := range q.AnswerDupPaths {
			ad, ok := byPath[p]
			if !ok {
				return fmt.Errorf("selfcheck: %s names an answer-dup not in the corpus: %s", q.ID, p)
			}
			if ad.NearDupOf != q.AnswerPath {
				return fmt.Errorf("selfcheck: %s's answer-dup %s names %q, not the answering document %q",
					q.ID, p, ad.NearDupOf, q.AnswerPath)
			}
			if len(q.MustContain) > 0 && !strings.Contains(ad.Text(), q.MustContain[0]) {
				return fmt.Errorf("selfcheck: %s's answer-dup %s does not restate %q",
					q.ID, p, q.MustContain[0])
			}
		}
		if q.SupersededPath != "" {
			od, ok := byPath[q.SupersededPath]
			if !ok || !strings.Contains(od.Text(), q.SupersededValue) {
				return fmt.Errorf("selfcheck: %s names a superseded document that does not carry %q",
					q.ID, q.SupersededValue)
			}
			// The superseded document must be EARLIER, or the corpus states the opposite of
			// what the question is for. Both the time and the day are checked, because
			// DateLabel reads the filename day and only falls through to the time.
			if !od.Time.Before(d.Time) {
				return fmt.Errorf("selfcheck: %s's superseded document %s is not earlier (%s vs %s)",
					q.ID, q.SupersededPath, od.Time, d.Time)
			}
			if genDateOf(od.Time) > genDateOf(d.Time) {
				return fmt.Errorf("selfcheck: %s's superseded document %s carries a LATER filename day (%s vs %s)",
					q.ID, q.SupersededPath, genDateOf(od.Time), genDateOf(d.Time))
			}

			// The factorial, checked rather than assumed. A run whose questions are all
			// answered correctly is what a working librarian produces AND what a generator
			// that silently failed to plant the structure produces; these checks are what
			// separates those two, and they are here rather than in the harness because a
			// corpus that does not carry its condition must not be returned at all.
			switch q.SupersededDateRelation {
			case SupDateSameDay:
				if genDateOf(od.Time) != genDateOf(d.Time) {
					return fmt.Errorf("selfcheck: %s drew %s but its documents carry different days (%s vs %s)",
						q.ID, SupDateSameDay, genDateOf(od.Time), genDateOf(d.Time))
				}
			case SupDateEarlier:
				if genDateOf(od.Time) == genDateOf(d.Time) {
					return fmt.Errorf("selfcheck: %s drew %s but both documents carry the day %s",
						q.ID, SupDateEarlier, genDateOf(d.Time))
				}
			}

			if q.SupersededRetracted {
				rd, ok := byPath[q.RetractionPath]
				if !ok {
					return fmt.Errorf("selfcheck: %s drew a retraction but names no document that exists (%q)",
						q.ID, q.RetractionPath)
				}
				// It must name the old value AND state the new one, or it retracts
				// nothing a reader could act on.
				text := rd.Text()
				if !strings.Contains(text, q.SupersededValue) || len(q.MustContain) == 0 || !strings.Contains(text, q.MustContain[0]) {
					return fmt.Errorf("selfcheck: %s's retraction %s does not carry both values",
						q.ID, q.RetractionPath)
				}
			} else if q.RetractionPath != "" {
				return fmt.Errorf("selfcheck: %s drew no retraction but names %s", q.ID, q.RetractionPath)
			}

			// The balance axis is a COUNT of documents in the corpus, not a label. Count
			// them, so a cell claiming a stale majority has one.
			cur, sup := 0, 0
			for _, doc := range c.Docs {
				if doc.Topic != qi {
					continue
				}
				switch doc.Kind {
				case "restate-current":
					cur++
				case "restate-superseded":
					sup++
				}
			}
			if cur != q.RestateCurrentDocs || sup != q.RestateSupersededDocs {
				return fmt.Errorf("selfcheck: %s says %d/%d restating documents (current/superseded) but the corpus has %d/%d",
					q.ID, q.RestateCurrentDocs, q.RestateSupersededDocs, cur, sup)
			}
			if q.SupersededBalance == SupBalanceSkewed && q.RestateSupersededDocs <= q.RestateCurrentDocs {
				return fmt.Errorf("selfcheck: %s drew %s but the superseded value is not restated more often (%d vs %d)",
					q.ID, SupBalanceSkewed, q.RestateSupersededDocs, q.RestateCurrentDocs)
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
	MeanOverlap      float64 `json:"mean_overlap"`
	MeanNearMisses   float64 `json:"mean_near_misses"`
	Bytes            int     `json:"bytes"`
}

// Conditions is the corpus's CENSUS: for every condition axis, how many records carry each
// of its values. Document-side axes count documents; question-side axes (prefixed "q.")
// count questions.
//
// It exists for the question the directive puts plainly — a condition present in three
// documents out of a thousand is present in name only — and it answers it as a number rather
// than as an argument. Assignment is balanced, so these counts are a property of the spec:
// with 1000 documents and five overlap levels, each level has exactly 200 documents whatever
// the seed.
func (c *GenCorpus) Conditions() map[string]map[string]int {
	out := map[string]map[string]int{}
	bump := func(axis, value string) {
		if out[axis] == nil {
			out[axis] = map[string]int{}
		}
		out[axis][value]++
	}
	for _, d := range c.Docs {
		bump("kind", d.Kind)
		bump("near_dup", strconv.FormatBool(d.NearDupOf != ""))
		if c.Spec.DenseLineFraction > 0 {
			// Only when the axis is present, exactly as q.answer_dups is: a corpus
			// without the condition reports nothing rather than a column of zeros.
			bump("dense_line", strconv.FormatBool(d.DenseLineBytes > 0))
		}
		bump("overlap", strconv.FormatFloat(d.Overlap, 'g', -1, 64))
		bump("frontmatter", strconv.FormatBool(d.Facets.Frontmatter))
		bump("lead", d.Facets.Lead)
		bump("headings", strconv.FormatBool(d.Facets.Headings))
		bump("restate", strconv.FormatBool(d.Facets.Restate))
		bump("length", d.Facets.LengthClass)
		bump("shape", d.Shape)
	}
	for _, q := range c.Questions {
		bump("q.answerable", strconv.FormatBool(q.Answerable))
		bump("q.near_misses", strconv.Itoa(q.NearMisses))
		if !q.Answerable {
			continue
		}
		bump("q.superseded", strconv.FormatBool(q.SupersededPath != ""))
		if len(c.Spec.AnswerDupLevels) > 0 {
			// Level 0 is a real condition when the axis is present, so it is counted;
			// a corpus without the axis reports nothing rather than a column of zeros.
			bump("q.answer_dups", strconv.Itoa(q.AnswerDups))
		}
		if q.RedCell != "" {
			bump("q.red_cell", q.RedCell)
			bump("q.red_duplication", q.RedDuplication)
			bump("q.red_completeness", q.RedCompleteness)
			if q.RedProximity != "" {
				bump("q.red_proximity", q.RedProximity)
			}
			if q.RedHost != "" {
				bump("q.red_host", q.RedHost)
			}
			bump("q.red_group_size", strconv.Itoa(len(q.DuplicatePaths)))
			if q.RedCompleteness == RedSplit {
				bump("q.red_decoys", strconv.Itoa(len(q.DecoyPaths)))
			}
		}
		if q.SupersededPath != "" {
			// The factorial's coverage, so a cell with three subjects and a cell with
			// thirty do not read identically in a table.
			bump("q.sup_cell", q.Cell)
			bump("q.sup_date", q.SupersededDateRelation)
			bump("q.sup_retracted", strconv.FormatBool(q.SupersededRetracted))
			bump("q.sup_balance", q.SupersededBalance)
		}
		bump("q.overlap", strconv.FormatFloat(q.Overlap, 'g', -1, 64))
		bump("q.frontmatter", strconv.FormatBool(q.Facets.Frontmatter))
		bump("q.lead", q.Facets.Lead)
		bump("q.headings", strconv.FormatBool(q.Facets.Headings))
		bump("q.restate", strconv.FormatBool(q.Facets.Restate))
		bump("q.length", q.Facets.LengthClass)
	}
	return out
}

// ConditionReport renders the census as sorted lines, which is what a report quotes.
func (c *GenCorpus) ConditionReport() []string {
	cond := c.Conditions()
	axes := make([]string, 0, len(cond))
	for a := range cond {
		axes = append(axes, a)
	}
	sort.Strings(axes)
	out := make([]string, 0, len(axes))
	for _, a := range axes {
		vals := make([]string, 0, len(cond[a]))
		for v := range cond[a] {
			vals = append(vals, v)
		}
		sort.Strings(vals)
		parts := make([]string, 0, len(vals))
		for _, v := range vals {
			parts = append(parts, fmt.Sprintf("%s=%d", v, cond[a][v]))
		}
		out = append(out, fmt.Sprintf("%-16s %s", a, strings.Join(parts, "  ")))
	}
	return out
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
	overlapSum := 0.0
	for _, d := range c.Docs {
		shapes[d.Shape] = true
		lines += len(d.Lines)
		overlapSum += d.Overlap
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
		s.MeanOverlap = overlapSum / float64(len(c.Docs))
	}
	if counted > 0 {
		s.SharedTermDensit = float64(shared) / float64(counted)
	}

	gaps, near := 0, 0
	for _, q := range c.Questions {
		near += q.NearMisses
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
	if len(c.Questions) > 0 {
		s.MeanNearMisses = float64(near) / float64(len(c.Questions))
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
