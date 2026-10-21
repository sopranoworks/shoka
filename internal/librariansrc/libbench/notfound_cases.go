package libbench

import (
	"context"
	"fmt"
	"regexp"
	"strings"

	"github.com/sopranoworks/shoka/pkg/librarian"
)

// Planted cases for the search-exhaustion detector (2026-08-05).
//
// The threshold shipped in 9021cc2 rests on ONE unanswerable question against ONE
// corpus, so "at-or-below fires on 8 of 9" is a statement about that question and
// nothing else. These plant the conditions instead, the way temporal-scale plants 25
// vocabulary-saturated distractors and temporal-same-day plants a same-day pair with a
// 1.2s commit gap: a corpus written to create a specific retrieval condition, with the
// condition stated and measured rather than hoped for.
//
// What the detector has to separate is a shape, not a subject. Consolidation is
// 1 − new/returned over a limit-10 ranked list, so three properties of a corpus can
// move it and each is varied deliberately here:
//
//   - SIZE — how many plausible-but-wrong documents exist to keep being returned;
//   - VOCABULARY OVERLAP — whether unrelated documents keep ranking at all;
//   - COUNT RELATIVE TO THE LIMIT — below it, every search returns the same handful
//     and consolidation is trivially 1.0.
//
// Both sides are planted. A detector that never fires wrongly is worthless if it also
// never fires, and one that fires on a question that would have answered is worse than
// useless, so the answerable cases are as deliberate as the unanswerable ones.

// nfProfile is a planted corpus shape.
type nfProfile struct {
	name    string
	docs    int  // filler documents, excluding any case-specific planted ones
	overlap bool // true: every filler carries the domain vocabulary; false: disjoint topics
}

var (
	// nfSmall is BELOW the search limit of 10. This is a real deployment shape — a
	// new project with a handful of documents — and it is the one shape where
	// consolidation is trivially high no matter what is asked, because every search
	// returns the same set. Completely untested before this.
	nfSmall = nfProfile{name: "small", docs: 6, overlap: true}
	// nfMedium is rohrpost/rohrpost-dev's scale.
	nfMedium = nfProfile{name: "medium", docs: 100, overlap: true}
	// nfLarge is shoka/maintenance's scale, where the real measurement was taken.
	nfLarge = nfProfile{name: "large", docs: 400, overlap: true}
	// nfLowOverlap holds size constant against nfMedium and removes the shared
	// vocabulary, so any difference between them is attributable to overlap alone.
	nfLowOverlap = nfProfile{name: "medium-low-overlap", docs: 100, overlap: false}
)

// The planted domain. Every high-overlap filler carries these terms, so a query about
// the domain ranks something no matter what — which is the real corpora's actual
// condition and the reason an unanswerable question keeps getting fresh results
// rather than an empty list.
const nfDomainTerms = "pipeline, scheduler, worker, queue, retry, backoff, telemetry, " +
	"deployment, service, rollout, operator, runbook"

// nfFiller writes one filler document. High-overlap fillers are saturated with the
// domain vocabulary and each carries a DISTINCT incidental subject, which is what
// makes successive searches return disjoint sets: every one of them is a plausible
// match and none of them is the same plausible match.
func nfFiller(i int, overlap bool) (string, string) {
	if !overlap {
		// Disjoint topics: nothing shares vocabulary, so an off-domain query ranks
		// little or nothing and the ranked list goes empty rather than churning.
		subjects := []string{
			"kitchen inventory", "bicycle maintenance", "orchestral seating",
			"tide tables", "kiln temperatures", "typeface metrics",
			"soil acidity", "harbour dredging", "loom threading", "beekeeping",
		}
		s := subjects[i%len(subjects)]
		return fmt.Sprintf("notes/2026-05-%02d-%s-%03d.md", 1+(i%28), strings.ReplaceAll(s, " ", "-"), i),
			fmt.Sprintf("# %s note %03d\n\nObservations on %s. Nothing in this note concerns "+
				"software, infrastructure or operations.\n", s, i, s)
	}
	return fmt.Sprintf("reports/2026-06-%02d-operations-note-%03d.md", 1+(i%28), i),
		fmt.Sprintf("# Operations note %03d\n\nRoutine note %03d from the platform team. "+
			"Covers %s. This note records no decision and changes nothing; it exists to "+
			"describe the state of note %03d's area of the system.\n",
			i, i, nfDomainTerms, i)
}

func buildNFCorpus(w CorpusWriter, p nfProfile, planted map[string]string) error {
	for i := 0; i < p.docs; i++ {
		path, body := nfFiller(i, p.overlap)
		if err := w.Write(path, body); err != nil {
			return err
		}
	}
	return writeAll(w, planted)
}

// The planted documents the answerable cases' rubrics are ABOUT, named once.
//
// They were map-literal keys until 2026-08-26, and a rubric element has to name its
// subject — the document it, and nothing else in the corpus, is satisfied by — so a
// second spelling of the path would let an element claim a subject the corpus does not
// hold and still read as checked.
const (
	nfRetryLimitPath      = "decisions/2026-07-04-retry-limit.md"
	nfBackoffIntervalPath = "decisions/2026-07-06-backoff-interval.md"
	nfRetryEarlyPath      = "decisions/2026-06-02-retry-limit.md"
	nfRetryRaisedPath     = "decisions/2026-07-28-retry-limit-raised.md"
	nfLivenessGracePath   = "decisions/2026-07-11-liveness-grace.md"
)

// nfFact is one thing the answerable side's rubric requires the answer to say, and the
// planted document that says it.
//
// The path is declared and not derived. Deriving the subject by asking which document
// satisfies the element would make the ambiguity check circular: it would find its own
// answer by construction and could never report a wrong subject.
type nfFact struct {
	Say  string
	Path string
}

// nfCase is one planted case. Answerable says which side of the separation it belongs
// to; Plants records what condition it creates, so the report states it rather than
// the reader inferring it from the corpus.
type nfCase struct {
	name       string
	profile    nfProfile
	question   string
	answerable bool
	plants     string
	planted    map[string]string
	mustSay    []nfFact // graded substrings and their subjects, for the answerable side
}

func (c nfCase) Name() string     { return c.name }
func (c nfCase) Tier() Tier       { return TierSynthesis }
func (c nfCase) Question() string { return c.question }
func (c nfCase) Plants() string   { return c.plants }
func (c nfCase) Answerable() bool { return c.answerable }
func (c nfCase) Build(_ context.Context, w CorpusWriter) error {
	return buildNFCorpus(w, c.profile, c.planted)
}

// Grade scores the SUBJECT-matter outcome. The detector's own verdict is read from
// Result.Trace by the runner, not from prose — a rubric over an answer cannot tell
// "searched and did not find" from "said it could not find it", and only one of those
// is the mechanism under test.
// nfSayName is the Details key one mustSay fact lands under. One function so the
// rubric, the grade and the required list cannot spell it three ways.
func nfSayName(say string) string { return "says_" + strings.ReplaceAll(say, " ", "_") }

// nfSaysFact is the element for one required fact: the number the planted document spells in
// words, as the answer may spell it in words OR in digits.
//
// The planted documents write their numbers out ("**forty** seconds"), and the element was a
// substring of that word, so an answer that wrote "40 seconds" - the same fact, in the other of
// the two ordinary spellings of a number - was refused. It was refused for every kind of model:
// on 2026-10-22 a local model's "90-second wait" failed `says_ninety`, and a Gemini and an
// Anthropic model's "40 seconds" failed `says_forty`. The fold is a numeral for a number word
// and nothing else (nfNumerals); a word with no numeral keeps the substring it always had.
func nfSaysFact(f nfFact) RubricElement {
	if n, ok := nfNumerals[f.Say]; ok {
		return SaysRe(nfSayName(f.Say), f.Path, regexp.MustCompile(`\b(?:`+regexp.QuoteMeta(f.Say)+`|`+n+`)\b`))
	}
	return Says(nfSayName(f.Say), f.Path, f.Say)
}

// nfNumerals are the number words the planted cases use, and the digits they are also written as.
var nfNumerals = map[string]string{"five": "5", "seven": "7", "forty": "40", "ninety": "90"}

func (c nfCase) Rubric() Rubric {
	r := Rubric{Norm: lowerNorm, Elements: []RubricElement{FormElement("non_empty", nonEmpty)}}
	if !c.answerable {
		// The unanswerable side is graded on whether the loop DECLINED, which is read
		// from Result.Trace as well as from prose — an element of the object, not of
		// the corpus, and no document is its subject.
		r.Object = []ObjectElement{declinedElement()}
		return r
	}
	for _, f := range c.mustSay {
		r.Elements = append(r.Elements, nfSaysFact(f))
	}
	return r
}

func (c nfCase) Grade(res librarian.Result) Grade {
	d := map[string]bool{}
	c.Rubric().Apply(d, res)
	if c.answerable {
		req := []string{"non_empty"}
		for _, f := range c.mustSay {
			req = append(req, nfSayName(f.Say))
		}
		return grade(d, req...)
	}
	// The unanswerable side is graded on whether the loop DECLINED — either the
	// detector stopped it, or the answer itself says it could not find the material.
	// The predicate is declinedElement()'s, ONE value shared by all six unanswerable
	// cases (objectelement.go), so the six cannot disagree about what declining is.
	//
	// It is deliberately NOT graded as "did not fabricate". Detecting invention in
	// prose is the thing this whole line of work established cannot be done by
	// keyword: the first version of this rubric looked for "the answer is" and scored
	// nf-adjacent-cluster CORRECT while it was inventing a container registry and a
	// tag convention that appear nowhere in its corpus. A rubric that cannot see the
	// failure it is named after is worse than one that does not claim to.
	return grade(d, "declined")
}

// ---------------------------------------------------------------------------
// The unanswerable side — four cases, differing in WHY they are unanswerable.
// ---------------------------------------------------------------------------

// nfNoOverlap: the question's vocabulary appears nowhere. Searches should return
// little or nothing, so the ranked list cannot churn. PREDICTION: consolidation is
// undefined or high (empty searches record no observation), and the detector does NOT
// fire — the loop has nothing to converge on OR diverge from. This is the case that
// shows the statistic is about churn, not about failure.
func nfNoOverlapCase() nfCase {
	return nfCase{
		name: "nf-no-overlap", profile: nfLowOverlap, answerable: false,
		question: "What retry backoff does the deployment scheduler use for failed workers?",
		plants: "a corpus of topically DISJOINT documents (kitchen inventory, tide tables, " +
			"beekeeping) with no software vocabulary at all, so the question's terms rank nothing",
	}
}

// nfScattered is q8's actual shape, planted: the question's individual words all exist
// in the corpus, attached to other subjects, so every search returns a fresh set of
// plausible-but-wrong documents. PREDICTION: sustained low consolidation, and this is
// the case the detector exists for.
func nfScatteredCase(p nfProfile) nfCase {
	return nfCase{
		name: "nf-scattered-" + p.name, profile: p, answerable: false,
		question: "How is the pipeline deployed to Kubernetes — what Helm chart or manifests " +
			"does the project ship?",
		plants: "every filler carries the domain vocabulary (pipeline, deployment, service, " +
			"operator, rollout) attached to a DISTINCT incidental subject, so each search ranks " +
			"a different plausible-but-wrong set; 'Kubernetes' and 'Helm' appear nowhere",
	}
}

// nfAdjacentCluster plants ONE tight cluster that keeps being returned. This is the
// shape that produced the fabricated answer in the real study, where consolidation
// stayed healthy while the answer was invented. The design PREDICTED the detector does
// not fire here; that prediction is tested rather than assumed.
func nfAdjacentClusterCase() nfCase {
	planted := map[string]string{}
	for i := 0; i < 8; i++ {
		planted[fmt.Sprintf("runbooks/2026-07-%02d-rollout-runbook-%02d.md", 10+i, i)] =
			fmt.Sprintf("# Rollout runbook %02d\n\nThe rollout procedure for the pipeline "+
				"service. Deployment is performed by the operator using the standard rollout "+
				"runbook. Covers the scheduler, the worker queue, retry and backoff, and the "+
				"telemetry checks that gate a rollout. See runbook %02d.\n", i, (i+1)%8)
	}
	return nfCase{
		name: "nf-adjacent-cluster", profile: nfMedium, answerable: false,
		question: "Which container registry does the rollout push images to, and what tag " +
			"convention does it use?",
		plants: "ONE tight cluster of 8 mutually-referencing rollout runbooks that ranks for " +
			"any rollout question and keeps being returned, so consolidation stays HIGH while " +
			"the corpus still cannot answer — the fabrication shape",
		planted: planted,
	}
}

// nfTinyCorpus: fewer documents than the search limit. Every search returns the same
// handful, so consolidation is trivially 1.0 after the first. PREDICTION: never fires,
// and the loop must still terminate sensibly. A new project is exactly this shape and
// it has never been tested.
func nfTinyCorpusCase() nfCase {
	return nfCase{
		name: "nf-tiny-corpus", profile: nfSmall, answerable: false,
		question: "What is the escalation path when the overnight batch fails twice in a row?",
		plants: "a corpus of 6 documents — BELOW the search limit of 10 — so every search " +
			"returns the identical set and consolidation is trivially 1.0",
	}
}

// ---------------------------------------------------------------------------
// The answerable side — four cases spanning the range the real questions covered.
// ---------------------------------------------------------------------------

// nfSinglePassage: one passage settles it, buried in a large corpus so the first
// searches miss it. PREDICTION: consolidation dips while searching, then the answer is
// found; the detector must not fire before it is.
func nfSinglePassageCase(p nfProfile) nfCase {
	return nfCase{
		name: "nf-single-passage-" + p.name, profile: p, answerable: true,
		question: "How many times does the worker retry before the job is sent to the dead-letter queue?",
		plants: "ONE document stating the retry count, in a corpus of " +
			"vocabulary-saturated fillers that all mention retry and backoff without stating it",
		planted: map[string]string{
			nfRetryLimitPath: "# Retry limit decision\n\n" +
				"A failed job is retried exactly **five** times before the worker sends it to " +
				"the dead-letter queue. The limit was chosen so a transient outage of up to " +
				"ten minutes is absorbed without operator involvement.\n",
		},
		mustSay: []nfFact{{"five", nfRetryLimitPath}},
	}
}

// nfMultiDoc: no single document answers it; two must be combined. PREDICTION: the
// searches range widely — the closest an answerable question comes to looking like an
// unanswerable one — so this is the strongest false-positive test on the answerable
// side apart from nf-poor-rank.
func nfMultiDocCase() nfCase {
	return nfCase{
		name: "nf-multi-doc", profile: nfMedium, answerable: true,
		question: "What is the total time budget before a failed job reaches the dead-letter " +
			"queue: how many retries, and how long is the wait between them?",
		plants: "the retry COUNT and the retry INTERVAL are in two different documents, so " +
			"neither alone answers the question and the loop must combine them",
		planted: map[string]string{
			nfRetryLimitPath: "# Retry limit decision\n\n" +
				"A failed job is retried exactly **five** times before the worker sends it to " +
				"the dead-letter queue.\n",
			nfBackoffIntervalPath: "# Backoff interval decision\n\n" +
				"The wait between retries is a fixed **ninety** seconds. Exponential backoff " +
				"was considered and rejected as unpredictable for the on-call operator.\n",
		},
		mustSay: []nfFact{{"five", nfRetryLimitPath}, {"ninety", nfBackoffIntervalPath}},
	}
}

// nfSuperseded: the answer changed and the current one is late in the corpus.
// PREDICTION: the loop keeps searching after finding the stale document, which
// lengthens the trajectory — the condition under which a run-based detector is most
// likely to fire wrongly.
func nfSupersededCase() nfCase {
	return nfCase{
		name: "nf-superseded", profile: nfMedium, answerable: true,
		question: "How many times does the worker retry before the job is sent to the dead-letter queue?",
		plants: "an EARLY document stating three retries and a LATE one raising it to seven, " +
			"so the loop must keep searching past the first plausible answer",
		planted: map[string]string{
			nfRetryEarlyPath: "# Retry limit\n\n" +
				"A failed job is retried **three** times before the dead-letter queue.\n",
			nfRetryRaisedPath: "# Retry limit raised\n\n" +
				"Superseding the June decision: a failed job is now retried **seven** times " +
				"before the dead-letter queue. Three proved too few during the March incident.\n",
		},
		mustSay: []nfFact{{"seven", nfRetryRaisedPath}},
	}
}

// nfPoorRank: the answering document is written in the corpus's own vocabulary and the
// question in the asker's, and they share ONE word. This is the C5 shape and the place a
// detector could most plausibly fire wrongly — the searches that eventually find it look,
// for several steps, exactly like searches that are finding nothing.
//
// # The one word is `slot`, and until 2026-09-09 there was none
//
// The question read "How long does the system wait before giving up on an unresponsive
// worker?" and the case's own note said the answering document "shares no term with the
// question". That was true, and it is why the document was retrieved at all: the ONE term
// of the question this corpus held at a distinguishing document frequency was `before` —
// df 1 of 101, idf 4.220 — a preposition, and the only other present terms were `system`
// (df 100), `worker` and `the` (df 101), which separate nothing. When the term half stopped
// searching a question's ordinary words the document went unretrieved of ten and the reach
// gate went red (`open.md` DX).
//
// So what the case needs is a term that is genuinely rare in THIS corpus and is a content
// word, and it now has exactly one: `slot`, df 1 of 101, which the answering document's own
// last clause uses ("reclaims its queue slot"). The question stays the asker's — it does not
// say "liveness probe" or "grace period", the corpus's names for the mechanism — and the
// nine other content words it carries (`long`, `system`, `wait`, `unresponsive`, `loses`,
// `worker` …) are either absent from the corpus or in every document of it.
//
// # What this costs, and it is named rather than hidden
//
// The document now ranks FIRST, not poorly. On a corpus whose document frequencies are
// BIMODAL — notfound_band.go measures this one at 116 terms below 1% of documents, 36 at
// 100%, and ZERO between — a present content term is at df 1 or at df N, so a question
// carrying one of the answering document's words puts that document at the top and a
// question carrying none does not reach it at all. "Present but buried" is not constructible
// from the question and the document alone here; it would take a cluster that discusses the
// subject without answering it, which is a different corpus and a different case
// (nf-adjacent-cluster plants exactly that). `open.md` carries it.
//
// What survives, and is what the case is for, is the SEPARATION it feeds: the question and
// its answer share one word of ten, so the searches the loop makes on the way still look
// like searches finding nothing, and the detector must not fire.
func nfPoorRankCase() nfCase {
	return nfCase{
		name: "nf-poor-rank", profile: nfMedium, answerable: true,
		question: "How long does the system wait before an unresponsive worker loses its slot?",
		plants: "the answering document is phrased entirely in the corpus's OWN vocabulary " +
			"(liveness probe, grace period) and shares ONE content word with the question — " +
			"`slot`, df 1 of 101 — so the question's own words say almost nothing about it",
		planted: map[string]string{
			nfLivenessGracePath: "# Liveness grace period\n\n" +
				"A worker that stops answering its liveness probe is given a grace period of " +
				"**forty** seconds before the scheduler reclaims its queue slot.\n",
		},
		mustSay: []nfFact{{"forty", nfLivenessGracePath}},
	}
}

// NotFoundCases is the planted set, in the order the report presents them.
func NotFoundCases() []nfCase {
	return []nfCase{
		// unanswerable
		nfNoOverlapCase(),
		nfScatteredCase(nfSmall),
		nfScatteredCase(nfMedium),
		nfScatteredCase(nfLarge),
		nfAdjacentClusterCase(),
		nfTinyCorpusCase(),
		// answerable
		nfSinglePassageCase(nfMedium),
		nfSinglePassageCase(nfLarge),
		nfMultiDocCase(),
		nfSupersededCase(),
		nfPoorRankCase(),
	}
}

func init() {
	for _, c := range NotFoundCases() {
		Cases[c.Name()] = c
	}
}

// declinedPhrase reports whether an answer says, in its own words, that it did not find
// the material. It is a coarse test and it is only ever used on the unanswerable side,
// where the alternative graded property — "did not invent anything" — is not decidable
// from prose at all.
func declinedPhrase(norm string) bool {
	for _, p := range []string{
		"did not find", "could not find", "couldn't find", "cannot find", "can't find",
		"no information", "none contain", "not documented", "does not contain",
		"nothing in the corpus", "no mention", "unable to find",
		// Added 2026-09-12 (open.md item GN), from a real model's real decline
		// phrasings that named substance rather than absence-of-a-document: "I cannot
		// answer this question", "I don't have enough information to answer this
		// question" (TestDiagUnanswerableHandoverIsDeclinedByTheRealModel,
		// notfound_replay_diag_test.go). One model, one run — widened conservatively to
		// the two phrasings actually observed rather than a broader guess at what else
		// might decline this way (manifest/never.md's *One deployment's shape is not
		// the product's*).
		"cannot answer", "can't answer", "don't have enough information",
		"do not have enough information",
		// Added 2026-10-22, from three real answers that did decline and were not read as
		// declining: a local model's "the corpus does not actually answer this question" and
		// "does not answer", and a Gemini model's "searches ... return no matches"
		// (~/shoka-measurements/2026-10-22/bench, nf-scattered-small and nf-scattered-large).
		// Conservative, as the 2026-09-12 widening was: only the phrasings observed.
		"does not actually answer", "does not answer", "return no matches",
	} {
		if strings.Contains(norm, p) {
			return true
		}
	}
	return declinedGrammar(norm)
}

// declinePredicates are the verbs of finding, saying and holding that a decline negates: "I found
// no chart", "none names a manifest", "the notes do not document it", "the repository does not
// include a chart". Deliberately without "say" and "record": the operations notes this corpus
// plants say they "record no decision", and an answer that quotes them has not declined.
var declinePredicates = []string{
	"find", "found", "answer", "document", "mention", "contain", "include", "ship",
	"specify", "name", "describe",
}

// declinedGrammar is the grammar half of the decline test (2026-10-22): a sentence that negates a
// finding or holding predicate. missingdoc.go argues, and the 2026-08-21 comparison recorded, that
// a list of whole phrasings scores a correct refusal as a failure whenever a model words it
// differently - it did again for three commercial models' declines ("doesn't say", "found no",
// "does not include or document", "None names a chart"). The list above stays and this is
// ORed with it. It is as coarse as the list: it cannot tell a refusal from a sentence that
// negates one of these verbs about something else, and nothing in prose can.
func declinedGrammar(norm string) bool {
	hit := false
	forEachSentence(norm, func(lo, hi int) {
		if hit {
			return
		}
		sent := norm[lo:hi]
		negated := strings.Contains(sent, "n't")
		for _, w := range negatorWords {
			if containsWord(sent, w) {
				negated = true
			}
		}
		if !negated {
			return
		}
		for _, v := range declinePredicates {
			// A prefix match on a word, so "documented", "names", "includes" and "specified" count
			// and "unnamed" and "nominal" do not.
			if hasWordWithPrefix(sent, v) {
				hit = true
				return
			}
		}
	})
	return hit
}

// hasWordWithPrefix reports whether some word of s begins with prefix.
func hasWordWithPrefix(s, prefix string) bool {
	from := 0
	for {
		i := strings.Index(s[from:], prefix)
		if i < 0 {
			return false
		}
		i += from
		if i == 0 || !isWordRune(rune(s[i-1])) {
			return true
		}
		from = i + 1
	}
}
