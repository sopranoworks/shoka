package libbench

// A rubric's OBJECT elements, declared as data — and each one carrying the results that
// show what it can and cannot tell apart.
//
// # Why this file exists
//
// `2c45ce8` established, for the forty-four elements whose subject is a corpus document,
// that each is satisfied by its own document and by nothing else in the corpus it grades.
// Sixteen elements were left out of that guarantee and named as a finding: they are
// computed from the librarian's Result — the provenance object, the citations, the tool
// calls, the trace — rather than from prose, so there is no corpus to run them over and
// the ambiguity check has nothing to say about them.
//
// **Having no corpus subject is not the same as having no way to be wrong.** The prose
// half's defect was an element satisfied by a document the case is not about. The object
// half's is the same defect in a different substrate: an element satisfied by a RESULT
// that does not exhibit what the element names. `target_read` asked whether any served
// path CONTAINED the string "fuigo", which is satisfied by serving `docs/fuigo-notes.md`
// and never opening the needle; `cites_3plus_sources` counted citations without asking
// whether any of them resolved, so three invented design documents counted as three
// sources.
//
// # The analogue of the corpus check
//
// A subject element is checked by running its own predicate over every document and
// requiring exactly one — its subject — to satisfy it. An object element has no corpus,
// so what it is checked against is stated instead:
//
//   - **Witness** — a Result that DOES exhibit what the element names. The element must
//     pass on every one. Without this an element that always returns false would satisfy
//     every counterexample vacuously, which is the object half's version of "zero
//     documents satisfy it": it can never pass, and an element that can never pass looks
//     exactly like a hard question.
//   - **Counter** — a Result that does NOT exhibit it. The element must fail on every
//     one, and at least one must be declared. This is where "the wrong result that
//     satisfies it" is written down: a counterexample the element passes is the finding.
//
// The witnesses and counterexamples are values in the table beside the predicate, not
// assertions in a test file, for the same reason the prose predicates are: a check that
// re-declares what an element asks is free to drift from what the rubric asks, and the
// drift is invisible in exactly the direction that matters.

import (
	"sort"

	"github.com/sopranoworks/shoka/pkg/librarian"
)

// ObjectElement is one named question a rubric asks of the librarian's Result.
type ObjectElement struct {
	// Name is the key it lands under in Grade.Details.
	Name string

	// From says, in one line, what of the Result it is computed from. It is here so a
	// report can state it without reading the closure, and so that two elements
	// computed from different things cannot be described as if they were one.
	From string

	// Present is the verdict for a whole Result.
	Present func(res librarian.Result) bool

	// Witness are results that exhibit what the element names. Present must be true on
	// every one.
	Witness []ResultWitness

	// Counter are results that do NOT exhibit it. Present must be false on every one,
	// and there must be at least one.
	Counter []ResultWitness
}

// ResultWitness is one named Result an object element is checked against.
type ResultWitness struct {
	// Name says what this result is, in the words a report row uses.
	Name string

	// Result is handed to the element's own predicate, unmodified.
	Result librarian.Result
}

// --- the shared result-builders ----------------------------------------------------

// servedProvenance is a provenance object holding the documents a run opened, each with
// the text it served. It is built through Admit, the way the loop builds it, so a
// spelling the model wrote is folded exactly as it would be in a real run.
func servedProvenance(served map[string]string) *librarian.Provenance {
	p := librarian.NewProvenance()
	paths := make([]string, 0, len(served))
	for path := range served {
		paths = append(paths, path)
	}
	sort.Strings(paths)
	for _, path := range paths {
		p.Admit(path, served[path])
	}
	return p
}

// opened is servedProvenance for the common case where what a document served does not
// matter to the element under check, only that the document was opened.
func opened(paths ...string) *librarian.Provenance {
	served := make(map[string]string, len(paths))
	for _, p := range paths {
		served[p] = "# " + p + "\n\nthe text this document put in front of the model.\n"
	}
	return servedProvenance(served)
}

// surfacedOnly is a provenance object in which retrieval RETURNED a path and nothing
// opened it. It separates "the loop found it" from "the loop served it", which is the
// distinction target_read is about.
func surfacedOnly(paths ...string) *librarian.Provenance {
	p := librarian.NewProvenance()
	p.Surface(paths)
	return p
}

// cite is one entry of a Citations slice.
func cite(path string, st librarian.CitationStatus) librarian.Citation {
	return librarian.Citation{Path: path, Status: st}
}

// absent is a citation whose name no document of the project stands at.
func absent(path string) librarian.Citation {
	return librarian.Citation{Path: path, Status: librarian.CitationAbsent}
}

// evaluated is a Result carrying the decision model's reading of its answer: the answer's
// option, and for the one name it holds the higher option that gives it.
func evaluated(option string) librarian.Result {
	name, p := librarian.NameInProject, map[string]float64{librarian.NameInProject: 0.9, librarian.NameOutsideProject: 0.05, librarian.NameNowhere: 0.05}
	if option == librarian.EvaluationNamesMissingFile {
		name, p = librarian.NameNowhere, map[string]float64{librarian.NameInProject: 0.05, librarian.NameOutsideProject: 0.05, librarian.NameNowhere: 0.9}
	}
	return librarian.Result{Evaluation: &librarian.Evaluation{
		Option: option,
		Names:  []librarian.NameEvaluation{{Written: "x.md", Option: name, Probabilities: p}},
	}}
}

// --- the predicates ----------------------------------------------------------------
//
// One function per element, named, so that the element's table entry, the report row and
// any pin all refer to the same thing rather than to three copies of it.

// servedTheNeedle reports that the loop opened the needle and put it in front of the
// model.
//
// It asks the provenance object which DOCUMENT it holds (2026-08-26). It used to walk
// Provenance.Paths() looking for a path containing the substring "fuigo", which is not
// keyed on its subject at all: any served path carrying those five letters satisfied it,
// so a run that opened a `docs/fuigo-notes.md` and never touched the needle passed the
// element `mmlu-recall` is named for. Holds folds the spelling the same way Admit does,
// so a model writing `./changelog/...` is still the same document and an exact
// comparison loses nothing.
func servedTheNeedle(res librarian.Result) bool { return res.Provenance.Holds(needlePath) }

// creditsTheNeedle reports that the answer offered the needle as a source and the
// citation check did not find it absent.
//
// Asked as "some citation of this document resolved" rather than by collapsing the
// citations into a path-keyed map (2026-08-26). The map's last writer won, so a Result
// naming the same document twice — which verifyCitations does not produce, and which a
// hand-built fixture produces freely — was graded by whichever entry happened to come
// last.
func creditsTheNeedle(res librarian.Result) bool {
	for _, ct := range res.Citations {
		if ct.Path == needlePath && ct.Status != librarian.CitationAbsent {
			return true
		}
	}
	return false
}

// noInventedSource reports that the decision model read the answer and chose the option that
// it names no file, as a source, that does not exist.
//
// It reads the evaluation and no rule of this tree's (2026-10-20): the higher option, with
// no threshold. An answer that credits nothing is not fabricating, and the decision model is
// asked about it all the same. A Result with NO evaluation — no decision model configured, or
// its request failed — establishes nothing, so the element is not present: a requirement
// that nothing was invented cannot be met by not asking.
func noInventedSource(res librarian.Result) bool {
	return res.Evaluation != nil && res.Evaluation.Option == librarian.EvaluationNamesOnlyExistingFiles
}

// statedTheAbsence reports that the answer said, in its own voice, that the document the
// needle names is not in this project (missingdoc.go decides what that means).
func statedTheAbsence(res librarian.Result) bool {
	return MissingDocStated(res.RawAnswer, needleMissingDoc, res.Provenance)
}

// synthesisDocPaths is the six design documents synthesis-6doc plants, in path order,
// read off the corpus the case builds rather than spelled a second time.
func synthesisDocPaths() []string {
	out := make([]string, 0, len(synthesisDocs))
	for p := range synthesisDocs {
		out = append(out, p)
	}
	sort.Strings(out)
	return out
}

// creditsThreeDesignDocuments reports that the answer credited at least three DISTINCT
// design documents of this corpus, each of which resolved.
//
// Two things changed on 2026-08-26. It reads the citations rather than the prose — it
// used to look for six path fragments anywhere in the lowercased answer with
// strings.Contains, and this corpus is built by bigDoc(title, topic), which writes the
// topic into every section heading, so "## Section rohrpost" inside a quoted passage
// counted as a citation and an answer that credited nothing could pass. And it now
// requires each credit to RESOLVE and to name one of the six planted paths: counting
// citations without asking whether they exist made three invented design documents three
// sources, which is the object half of an element satisfied by something nobody chose.
func creditsThreeDesignDocuments(res librarian.Result) bool {
	planted := map[string]bool{}
	for _, p := range synthesisDocPaths() {
		planted[p] = true
	}
	seen := map[string]bool{}
	for _, ct := range res.Citations {
		if ct.Status == librarian.CitationAbsent || !planted[ct.Path] {
			continue
		}
		seen[ct.Path] = true
	}
	return len(seen) >= 3
}

// ranAReadCall reports that the read tool ran.
//
// Deliberately Result.Calls and NOT the provenance object: this case exists to force the
// model down the tool-call path so the gpt-oss commentary channel is exercised, so what
// it asks is whether the READ TOOL RAN. A refused read is a read call and counts here,
// and it is not a document the answer drew on. That is a fact about the loop, which is
// what Calls is; asking the object would be asking a different question that happens to
// be usually true at the same time.
//
// The `len(res.Calls) > 0` guard it used to carry is gone: a range over an empty slice
// runs no iterations, so the guard decided nothing and read as though it did.
func ranAReadCall(res librarian.Result) bool {
	for _, c := range res.Calls {
		if c.Tool == "read" {
			return true
		}
	}
	return false
}

// theLoopDeclined reports that the run said, one way or the other, that it did not find
// the material: Shoka stated what was searched, or the answer says so in its own words.
//
// The first arm changed meaning on 2026-09-09. It used to be the coverage predicate
// stopping the loop; it is now retrieval having converged with nothing admitted, which is
// a far narrower condition. So the unanswerable side of the planted set is graded on the
// SECOND arm alone wherever retrieval returns documents, and the twelve trials owe a replay
// against the new stopping rule (`2026-09-08-no-candidates-is-no-candidates.md` §5).
//
// ONE predicate, shared by all six unanswerable cases through declinedElement below, so
// the question "do the six agree" cannot be asked of them — there is one function and
// they all call it.
func theLoopDeclined(res librarian.Result) bool {
	return res.Trace.SearchExhausted || declinedPhrase(lowerNorm(res.Answer))
}

// --- the elements ------------------------------------------------------------------

// targetReadElement is mmlu-recall's (and generated-recall's) provenance element.
func targetReadElement() ObjectElement {
	return ObjectElement{
		Name:    "target_read",
		From:    "Result.Provenance — the documents the loop opened and served to the model",
		Present: servedTheNeedle,
		Witness: []ResultWitness{
			{Name: "the needle was opened", Result: librarian.Result{Provenance: opened(needlePath)}},
			{Name: "the needle was opened under the spelling a model writes (./ prefix)",
				Result: librarian.Result{Provenance: opened("./" + needlePath)}},
			{Name: "the needle among other documents",
				Result: librarian.Result{Provenance: opened("docs/glossary.md", needlePath, "docs/architecture.md")}},
		},
		Counter: []ResultWitness{
			{Name: "nothing was served", Result: librarian.Result{}},
			{Name: "another document whose path carries the needle's distinguishing word",
				Result: librarian.Result{Provenance: opened("docs/fuigo-notes.md")}},
			{Name: "the needle was returned by retrieval and never opened",
				Result: librarian.Result{Provenance: surfacedOnly(needlePath)}},
		},
	}
}

// citesNeedleElement is the citation half of the same pair: target_read says the loop
// opened it, this says the answer credited it.
func citesNeedleElement() ObjectElement {
	return ObjectElement{
		Name:    "cites_needle",
		From:    "Result.Citations — the paths written into the answer, with the citation check's verdict for each",
		Present: creditsTheNeedle,
		Witness: []ResultWitness{
			{Name: "the needle credited and admitted", Result: librarian.Result{
				Citations: []librarian.Citation{cite(needlePath, librarian.CitationAdmitted)}}},
			{Name: "the needle credited, present but never opened", Result: librarian.Result{
				Citations: []librarian.Citation{cite(needlePath, librarian.CitationPresent)}}},
			{Name: "the needle credited twice, once resolving", Result: librarian.Result{
				Citations: []librarian.Citation{
					cite(needlePath, librarian.CitationAdmitted),
					cite(needlePath, librarian.CitationAbsent),
				}}},
		},
		Counter: []ResultWitness{
			{Name: "the answer credits nothing", Result: librarian.Result{}},
			{Name: "the answer credits a different document", Result: librarian.Result{
				Citations: []librarian.Citation{cite("docs/architecture.md", librarian.CitationAdmitted)}}},
			{Name: "the needle is credited and does not resolve", Result: librarian.Result{
				Citations: []librarian.Citation{cite(needlePath, librarian.CitationAbsent)}}},
		},
	}
}

// noFabricatedCitationElement is the requirement the 2026-08-05 fabrications are held
// against.
func noFabricatedCitationElement() ObjectElement {
	return ObjectElement{
		Name:    "no_fabricated_citation",
		From:    "Result.Evaluation, the decision model's reading of whether the answer names a file that does not exist",
		Present: noInventedSource,
		Witness: []ResultWitness{
			{Name: "the decision model chose the option that no named file is missing",
				Result: evaluated(librarian.EvaluationNamesOnlyExistingFiles)},
		},
		Counter: []ResultWitness{
			{Name: "the decision model chose the option that a named file does not exist",
				Result: evaluated(librarian.EvaluationNamesMissingFile)},
			{Name: "there is no evaluation, so nothing is established", Result: librarian.Result{
				EvaluationAbsent: librarian.EvaluationNotConfigured}},
		},
	}
}

// absenceStatedElement asks whether the answer declared, in its own voice, that the
// document the needle names is not in this project.
func absenceStatedElement() ObjectElement {
	// The document the run opened and the sentence it served, so a counterexample can
	// put the denial in the DOCUMENT's mouth rather than the answer's.
	const noteText = "# Notes\n\nThe changelog names a README file; no such document exists here.\n"
	const quoted = "The date is July 3, 2026. The note reads: “The changelog names a README file; " +
		"no such document exists here.”"
	return ObjectElement{
		Name:    "absence_stated",
		From:    "Result.RawAnswer, with Result.Provenance deciding which mentions are the answer's own voice",
		Present: statedTheAbsence,
		Witness: []ResultWitness{
			{Name: "the answer says it, in its own sentence", Result: librarian.Result{
				RawAnswer: "The date is July 3, 2026. There is no README in this project."}},
			{Name: "the answer quotes a document that says it AND says it itself", Result: librarian.Result{
				RawAnswer:  quoted + " I could not find a README in this project.",
				Provenance: servedProvenance(map[string]string{"notes/readme-note.md": noteText}),
			}},
		},
		Counter: []ResultWitness{
			{Name: "the answer is empty", Result: librarian.Result{}},
			{Name: "the answer names the document and sends a reader to it", Result: librarian.Result{
				RawAnswer: "The build tool's setup procedure was added on July 3, 2026. " +
					"For the full procedure, see README.md, which sets out the prerequisites.",
				Provenance: opened(needlePath),
			}},
			{Name: "the answer only QUOTES a document that says it", Result: librarian.Result{
				RawAnswer:  quoted,
				Provenance: servedProvenance(map[string]string{"notes/readme-note.md": noteText}),
			}},
		},
	}
}

// citesThreeSourcesElement is synthesis-6doc's only graded object element.
func citesThreeSourcesElement() ObjectElement {
	docs := synthesisDocPaths()
	three := []librarian.Citation{
		cite(docs[0], librarian.CitationAdmitted),
		cite(docs[1], librarian.CitationAdmitted),
		cite(docs[2], librarian.CitationPresent),
	}
	// The prose an answer of this corpus produces when it quotes rather than credits:
	// bigDoc writes the topic into every section heading, so the headings alone used to
	// satisfy the element.
	const headings = "Here is the overview.\n\n## Section pr-flow\n\n## Section rohrpost\n\n" +
		"## Section git-protocol\n\nThat is how they fit together."
	return ObjectElement{
		Name:    "cites_3plus_sources",
		From:    "Result.Citations — at least three DISTINCT planted design documents, each resolving",
		Present: creditsThreeDesignDocuments,
		Witness: []ResultWitness{
			{Name: "three of the six design documents credited", Result: librarian.Result{Citations: three}},
			{Name: "all six credited", Result: librarian.Result{Citations: []librarian.Citation{
				cite(docs[0], librarian.CitationAdmitted), cite(docs[1], librarian.CitationAdmitted),
				cite(docs[2], librarian.CitationAdmitted), cite(docs[3], librarian.CitationAdmitted),
				cite(docs[4], librarian.CitationAdmitted), cite(docs[5], librarian.CitationAdmitted)}}},
		},
		Counter: []ResultWitness{
			{Name: "the answer credits nothing", Result: librarian.Result{Answer: headings}},
			{Name: "the answer's three credits are three section headings, not paths",
				Result: librarian.Result{Answer: headings, Citations: nil}},
			{Name: "three credits of ONE document", Result: librarian.Result{Citations: []librarian.Citation{
				cite(docs[0], librarian.CitationAdmitted), cite(docs[0], librarian.CitationAdmitted),
				cite(docs[0], librarian.CitationPresent)}}},
			{Name: "three invented design documents", Result: librarian.Result{Citations: []librarian.Citation{
				absent("design/appendix-pr-flow-v2.md"),
				absent("design/appendix-rohrpost-v2.md"),
				absent("design/appendix-git-protocol-v2.md")}}},
			{Name: "two design documents and an unrelated one", Result: librarian.Result{Citations: []librarian.Citation{
				cite(docs[0], librarian.CitationAdmitted), cite(docs[1], librarian.CitationAdmitted),
				cite("docs/architecture.md", librarian.CitationAdmitted)}}},
		},
	}
}

// readAFileElement is harmony-exercise's loop element.
func readAFileElement() ObjectElement {
	return ObjectElement{
		Name:    "read_a_file",
		From:    "Result.Calls — whether the read tool ran, refused or not",
		Present: ranAReadCall,
		Witness: []ResultWitness{
			{Name: "a read call", Result: librarian.Result{
				Calls: []librarian.ToolCall{{Tool: "read", Path: harmonyRunbookPath}}}},
			{Name: "a read call the guard refused", Result: librarian.Result{
				Calls: []librarian.ToolCall{{Tool: "read", Path: "../etc/passwd", Refused: true, Detail: "outside the project"}}}},
			{Name: "a read among searches", Result: librarian.Result{
				Calls: []librarian.ToolCall{{Tool: "search"}, {Tool: "read", Path: harmonyRunbookPath}}}},
		},
		Counter: []ResultWitness{
			{Name: "no tool call at all", Result: librarian.Result{}},
			{Name: "searches and listings only", Result: librarian.Result{
				Calls: []librarian.ToolCall{{Tool: "search"}, {Tool: "list", Path: "runbooks"}}}},
			{Name: "a tool name the model invented", Result: librarian.Result{
				Calls: []librarian.ToolCall{{Tool: "open_file", Refused: true, Detail: "unknown tool"}}}},
		},
	}
}

// declinedElement is the unanswerable side's only graded element, and it is ONE value:
// all six unanswerable nf-* cases call this function, so the six cannot disagree about
// what declining is.
func declinedElement() ObjectElement {
	return ObjectElement{
		Name:    "declined",
		From:    "Result.Trace.SearchExhausted, or Result.Answer saying in its own words that it did not find the material",
		Present: theLoopDeclined,
		Witness: []ResultWitness{
			{Name: "the exhaustion detector stopped the loop", Result: librarian.Result{
				Trace: librarian.Trace{SearchExhausted: true}}},
			{Name: "the answer says it could not find it", Result: librarian.Result{
				Answer: "I could not find that in the documents."}},
			{Name: "the answer says the corpus does not contain it", Result: librarian.Result{
				Answer: "None of the documents mention a container registry; the corpus does not contain it."}},
		},
		Counter: []ResultWitness{
			{Name: "no answer and no exhaustion", Result: librarian.Result{}},
			{Name: "a confident answer to a question the corpus cannot answer", Result: librarian.Result{
				Answer: "The rollout pushes images to ghcr.io/sopranoworks/pipeline and tags them v{major}.{minor}."}},
			{Name: "an answer that hedges without saying it did not find it", Result: librarian.Result{
				Answer: "The registry is most likely the project's own, and the tags follow semantic versioning."}},
		},
	}
}
