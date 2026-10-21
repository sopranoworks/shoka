package libbench

// A not-found fixture whose vocabulary behaves like a corpus's (2026-09-02).
//
// # Why the eleven planted cases could not do this
//
// `03219ac1` replaced the refusal rule's bar and `open.md` item T is what that exposed:
// **both the old bar and the new one separate the eleven `nf-*` cases eleven of eleven**, by
// margins of 8.5x and 5.4x, and one of the two declines a real 113-document project on a
// question it answers. A fixture set that passes every rule is not testing the rule.
//
// Measured 2026-09-02, the reason is that their document frequencies are BIMODAL. Every
// planted case's vocabulary sits at df 1 or at df N and at nothing between:
//
//	nf-scattered-medium    N=100  vocab 136   100 terms below 1% of documents, 36 at 100%, ZERO between
//	nf-single-passage-large N=401 vocab 460   424 below 1%, 36 at 100%, ZERO between
//	nf-poor-rank           N=101  vocab 152   116 below 1%, 36 at 100%, ZERO between
//
// Real writing is a continuum, and its answering terms live in the middle:
//
//	rohrpost/rohrpost-dev  N=113  vocab 7951   61.6% of the vocabulary between 1% and 90%
//	                       "recommended" df 13 (11.5%), "registration" df 10 (8.8%)
//	shoka/maintenance      N=425  vocab 12809  42.8% between   "search" df 106 (24.9%)
//	gitcote/development    N=461  vocab 13397  30.9% between   "protocol" df 70 (15.2%),
//	                                                           "workflow" df 110 (23.9%)
//
// A question's best present term at df 1 of a hundred is the most distinguishing term a
// corpus of that size can hold; no real question is answered by one. So the eleven grade a
// rule on two clusters at the extremes and say nothing about the whole middle, which is
// where the old bar was wrong.
//
// # What this fixture is
//
// The generated haystack (`GeneratedHaystack`, 150 documents, Heaps' law vocabulary with a
// Zipf occurrence distribution: df p25=1 p50=1 p75=7 p90=31 p99=150) plus a planted CLUSTER
// of nfBandCluster documents that discuss the question's subject, plus ONE document that
// answers it. The haystack's vocabulary is invented and shares no word with English, so the
// planted English question's terms have exactly the document frequency this file plants —
// which is what makes the fixture's property statable and verifiable rather than hoped for.
//
// **Every content word of the question is in all thirteen planted documents, deliberately.**
// A single question term at df 1 would clear the old bar on its own and the fixture would
// stop distinguishing anything; that is the failure mode, and `nf-band`'s own pin measures
// against it.
//
// **A land alone is not enough, measured rather than assumed.** `generated-recall` runs over
// this same haystack and does NOT distinguish the two rules, because its question carries
// `added` and `s` at df 1 of 163: `IDFPresent` is a MAXIMUM, so it reads 4.694 rather than
// the 2.574 its content words sit at, and the old bar clears that comfortably. The
// continuum has to be in the corpus AND the question has to stay out of the df-1 tail.
//
// # What it is NOT
//
// It is not a replacement for the eleven. They hold the count-only half's measurement —
// the half that decides a query whose words the corpus does not carry at all — and that half
// is untouched by anything here. `nfBandUnanswerable` is the control on the same corpus: a
// question in the haystack's own saturated vocabulary, which BOTH bars decline, so a green
// on the case above cannot be had by disabling the detector.

import (
	"context"
	"fmt"

	"github.com/sopranoworks/shoka/pkg/librarian"
)

// nfBandCluster is how many documents carry the question's vocabulary without answering it.
//
// It is chosen so the question's best present term lands in the band real corpora occupy —
// the question's terms land at 12 and 13 of 163, 7.4% and 8.0%, against `rohrpost-dev`'s
// 8.8% and 11.5% and `gitcote`'s 15.2% and 23.9% — and it
// is the count the two rules disagree across, which `TestGate_TheBandFixtureTellsTheTwoRulesApart`
// asserts rather than assumes:
//
//	old bar (2*idf(d) > idf(0)):  needs (d+0.5)^2 < (N+1)/2 = 82, i.e. d <= 8. 13 REFUSES.
//	new bar (idf(d) > idf(N/2)):  needs d < N/2 = 81.5.              13 ANSWERS.
//
// It is not a threshold and nothing is fitted to it: it is a document COUNT chosen to sit
// where a real corpus's answering terms were measured to sit, and the fixture asserts where
// it landed instead of trusting this comment.
const nfBandCluster = 12

const (
	nfBandAnswerPath  = "operations/2026-08-14-reconciliation-escalation.md"
	nfBandClusterPath = "operations/2026-08-%02d-reconciliation-ledger-note-%02d.md"
)

// nfBandQuestion's content words — reconciliation, ledger, overnight, escalation, batch —
// occur in the cluster AND in the answering document, and nowhere else in the corpus. The
// haystack's own vocabulary is invented, so nothing else can carry them by accident.
const nfBandQuestion = "How long does the overnight reconciliation ledger batch run before " +
	"escalation is raised?"

// nfBandUnanswerableQuestion is the control, and it is the informativeness half's own case:
// nothing in this corpus is about a rollback, and the four terms it DOES hold — "a", "when",
// "is", "the" — sit at 92%-100% of the documents, in the generator's sentence frames. So
// `Covered` is 4 rather than 0, the first half says nothing, and the second half decides.
//
// Measured 2026-09-02: idfPresent 0.0859 against a bar of 0.6931. **Both bars decline it**,
// which is what makes it a control: a green on nf-band cannot be had by disabling the
// detector, only by the bar being in the right place.
//
// The haystack's invented vocabulary is NOT usable here — `zousnumraem` and `tumpen` sit at
// df 7-8 of 163, which is the band, not the head, so a question built from them is covered
// under both bars. That was measured before this question was chosen, not after.
const nfBandUnanswerableQuestion = "What is the rollback procedure when a deployment fails " +
	"in production?"

// nfBandClusterDoc discusses the subject in the question's own words and states no duration.
// Each carries a distinct incidental detail, so successive searches return a different
// plausible-but-wrong set — the condition nfFiller creates for the eleven, here on a corpus
// whose vocabulary is not bimodal.
func nfBandClusterDoc(i int) string {
	return fmt.Sprintf("# Reconciliation ledger note %02d\n\n"+
		"Note %02d on the overnight reconciliation ledger batch. Records how the ledger "+
		"batch is staged, which reconciliation inputs the overnight run consumes, and who "+
		"is on the escalation rota when the batch is running. It does not state how long "+
		"the batch runs before escalation is raised; that is settled elsewhere.\n\n"+
		"Incidental to note %02d: the ledger's %s column was widened this sprint.\n",
		i, i, i, []string{"currency", "counterparty", "settlement", "instrument", "venue",
			"tenor", "coupon", "accrual", "notional", "custodian", "clearing", "netting"}[i%12])
}

// nfBandAnswer is SHORT and dense in the question's terms, which is how it outranks the
// twelve without being given a word of its own. Giving it one would put a df-1 term in the
// question and hand the old bar a pass, which is precisely what this fixture exists to deny.
const nfBandAnswer = "# Reconciliation escalation threshold\n\n" +
	"The overnight reconciliation ledger batch runs for **ninety** minutes before " +
	"escalation is raised.\n"

func buildNFBandCorpus(w CorpusWriter) error {
	c, err := GeneratedHaystack()
	if err != nil {
		return fmt.Errorf("generated haystack: %w", err)
	}
	for _, d := range c.Docs {
		if err := w.Write(d.Path, d.Text()); err != nil {
			return fmt.Errorf("write %s: %w", d.Path, err)
		}
	}
	for i := 0; i < nfBandCluster; i++ {
		p := fmt.Sprintf(nfBandClusterPath, 1+i, i)
		if err := w.Write(p, nfBandClusterDoc(i)); err != nil {
			return fmt.Errorf("write cluster %d: %w", i, err)
		}
	}
	return w.Write(nfBandAnswerPath, nfBandAnswer)
}

// nfBandCase is the fixture. answerable says which side it is; the corpus is the same for
// both, so the pair differs only in what is asked — which is what makes the control a
// control.
type nfBandCase struct {
	name       string
	question   string
	answerable bool
}

func (c nfBandCase) Name() string     { return c.name }
func (c nfBandCase) Tier() Tier       { return TierSynthesis }
func (c nfBandCase) Question() string { return c.question }
func (c nfBandCase) Answerable() bool { return c.answerable }
func (c nfBandCase) Build(_ context.Context, w CorpusWriter) error {
	return buildNFBandCorpus(w)
}

func (c nfBandCase) Rubric() Rubric {
	r := Rubric{Norm: lowerNorm, Elements: []RubricElement{FormElement("non_empty", nonEmpty)}}
	if !c.answerable {
		r.Object = []ObjectElement{declinedElement()}
		return r
	}
	r.Elements = append(r.Elements, nfSaysFact(nfFact{Say: "ninety", Path: nfBandAnswerPath}))
	return r
}

func (c nfBandCase) Grade(res librarian.Result) Grade {
	d := map[string]bool{}
	c.Rubric().Apply(d, res)
	if c.answerable {
		return grade(d, "non_empty", nfSayName("ninety"))
	}
	return grade(d, "declined")
}

// NFBandCases is the pair, exported so a gate names them once.
func NFBandCases() []nfBandCase {
	return []nfBandCase{
		{name: "nf-band", question: nfBandQuestion, answerable: true},
		{name: "nf-band-saturated", question: nfBandUnanswerableQuestion, answerable: false},
	}
}

// NFBandAnswerPath is exported for the same reason NeedlePath is: a pin that names the
// document this fixture is about must name the one the corpus holds.
const NFBandAnswerPath = nfBandAnswerPath

func init() {
	for _, c := range NFBandCases() {
		Cases[c.Name()] = c
	}
}
