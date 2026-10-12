package librarian

import (
	"context"
	"fmt"
	"log/slog"
	"sort"
	"strings"

	"github.com/sopranoworks/shoka/pkg/librarian/textfold"
)

// Cited paths are checked against the corpus, not against the model's good intentions
// (2026-08-07).
//
// # What was measured
//
// Over eight untuned questions, 45 of 49 cited `.md` paths were real documents and four
// were not (2026-08-05-test-untuned-questions §3.2). The four are two distinct
// fabrications, and neither is a near-miss of the kind a reader would catch:
//
//   - `docs/OPERATIONS.md`, cited by three separate runs. It is a real file — in Shoka's
//     SOURCE REPOSITORY, not in the corpus being consulted. Nothing in the project the
//     question was asked about carries that path.
//   - `reports/progress/2026-06-12-b60-remove-dead-sse-leftovers-complete.md`. The report
//     exists; it lives under `reports/`, not `reports/progress/`. One wrong directory.
//
// Both are indistinguishable from a genuine citation by reading, and both are decidable in
// one lookup. That is the whole argument for doing this in code: a path either resolves in
// the corpus or it does not, and no amount of instruction to the model turns a guess into
// a fact. "Only cite documents you read" is the mechanism that produced these.
//
// # Why the answer is marked rather than edited
//
// Deleting the token leaves "see for details" — a mangled sentence that has lost a claim
// the reader cannot now evaluate. The falsehood is not the string; it is the CLAIM that
// the string names a document here. Marking removes exactly that claim and nothing else,
// so a correct answer that happens to mention an outside file keeps its meaning while
// ceasing to look like a citation.
//
// # What is deliberately NOT checked
//
// A path that carries no extension the corpus itself uses. `and/or`, `3/4`, `input/output`
// and `internal/orderid.New` are all path-shaped, and none of them is a citation; a rule
// broad enough to catch a bare `namespace/name` token cannot tell them apart from prose,
// and would delete correct content to catch invented content. See §2 of the report for
// the class that stays unfixable and why.
//
// And WHICH document of that name was meant, when the name resolves (2026-08-26). A
// project can hold `docs/README.md` and `web/README.md`, and a document the answer read can
// point at a third README belonging to something else entirely. If a document happens to
// stand at exactly the path the answer wrote, the check reports `admitted` and cannot know
// better: nothing in the answer settles which one the model had in mind, and no object
// holds it, because it is not a fact about the run — it is a fact about an intention.
//
// The repair that suggests itself is to match by basename, and it is the wrong one. It
// would report `reports/progress/<slug>.md` — the second of the two 2026-08-05
// fabrications, a real report cited under the wrong directory — as a citation of a document
// the run read, which is precisely the class this check exists to catch. So the match on a
// path stays exact. A name that stands at no path and ends the whole path of project
// documents is resolved by that tail alone (2026-10-13; see verifyCitations): a
// basename or directory near-miss is still `absent`, and the residue above is stated
// rather than traded for a worse one. TestCitations_TheMatchIsExactAndNotByBasename pins
// that, with this reason attached.

// CitationStatus is the outcome of checking one path written into an answer.
//
// The three are deliberately distinct. "Absent" is a fabrication. "Present" is the loop
// citing a real document it never opened — a weaker fault, but a fault: the answer's
// support for that claim is not what it appears to be. Collapsing them would hide the
// second behind the first.
type CitationStatus string

const (
	// CitationAdmitted: the document was read into THIS answer's transcript. The
	// citation is backed by material the model actually saw.
	CitationAdmitted CitationStatus = "admitted"
	// CitationPresent: the document is in the project but was never read during this
	// question. The path is real; the implied "I read this" is not.
	CitationPresent CitationStatus = "present_not_read"
	// CitationAbsent: no such document in the project. This is the one that must never
	// reach a caller as a citation.
	CitationAbsent CitationStatus = "absent"
	// CitationAmbiguous: the name as written stands at no path of the project, and more than
	// one document of the project ends with it (2026-10-13). Candidates names them.
	// It is not a fabrication: the name leads to real documents, and which of them
	// the answer meant is the one thing it did not say.
	CitationAmbiguous CitationStatus = "ambiguous"
	// CitationUnresolved: the name stands at no path of the project and the set of the
	// project's documents could not be read in full, so whether a document ends with it is not
	// known (2026-10-13). It is not `absent`: a search that stopped is not a search that found
	// nothing, and it is never a fabrication.
	CitationUnresolved CitationStatus = "unresolved"
)

// Citation is one path found in the answer text, with what checking it established.
type Citation struct {
	// Path is the document the citation names. When the answer wrote a name that stands at
	// no path of the project but ends exactly one document of the project, it is THAT
	// document's path and Cited holds what was written (2026-10-13).
	Path   string         `json:"path"`
	Status CitationStatus `json:"status"`
	// Cited is the name as the answer wrote it, set only when it resolved to a different
	// path by ending a single document of the project.
	Cited string `json:"cited,omitempty"`
	// Candidates are the documents of the project an ambiguous name ends, sorted.
	Candidates []string `json:"candidates,omitempty"`
	// Fabricated reports that the answer OFFERED this path as a source in its own
	// voice and this project holds no such document.
	//
	// It is not the same fact as Status == absent, and separating them is the whole
	// point (2026-08-26). A status knows whether a path resolved, and naming a path
	// that does not resolve is ordinary: a document that mentions a file which moved,
	// was deleted, or was never in this project says so in its own text, and an answer
	// reproducing that sentence is reporting what it read. Fabricating is claiming such
	// a document as support.
	//
	// One claimed occurrence is enough. A path carried inside a quotation AND offered as
	// a source in the answer's own sentence is a fabricated source; the quotation does
	// not retract the offer. That is also exactly what the reader sees — the marker
	// annotates the claimed occurrence and leaves the quoted one alone — so a grade
	// reading this field and a reader reading the answer cannot disagree.
	//
	// False for every status but absent: a real document the loop never opened is a
	// weaker fault with its own status, not a fabrication.
	//
	// # The two facts it reads, stated 2026-09-01
	//
	// It is `Status == absent` AND `claimed`: no document stands at the path the answer
	// wrote, and at least one place the answer wrote it was the answer speaking rather
	// than a name carried out of a document it quoted. It does NOT ask whether the
	// answer named a document the run READ, and it must not — that question has no
	// answer short of matching part of one filename against part of another, which is
	// the widening corpusPath's own comment refuses.
	//
	// The distinction matters because the second question is the one a reader of a gate
	// failure asks. On 2026-09-01 an answer cited `gityard-note-009.md` while having
	// read `reports/2026-07-22-gityard-note-009.md`, and this flag was true. Both facts
	// it reads were true of that answer, and both are what a caller needs: the path
	// leads nowhere, and the answer offered it in its own voice. That the answer had
	// read a document whose name ENDS that way is a third fact, it is not this one, and
	// no object here holds it.
	Fabricated bool `json:"fabricated,omitempty"`
}

// maxCheckedCitations bounds the lookups one answer can trigger. An answer citing more
// than this is not a normal answer, and the overflow is REPORTED rather than silently
// dropped — an unchecked path must never be mistaken for a checked one.
const maxCheckedCitations = 64

// citationMarker is appended to a path the corpus does not contain.
//
// It names what was checked ("this project") rather than what was expected, because the
// same string may perfectly well be a real file somewhere else — `docs/OPERATIONS.md` is,
// in Shoka's own source tree — and the claim being withdrawn is only that it is a
// document here.
const citationMarker = " [unverified: no such document in this project]"

// CitationMarker returns the string appended to a path the corpus does not contain.
//
// Exported so a caller that has to read PAST the marking can remove exactly what was
// added. The marker states "no such document in this project" in as many words, so a
// check asking whether the ANSWER said that would be satisfied by the annotation of the
// very fabrication it is looking for (libbench.MissingDocStated, 2026-08-22). One
// definition, so the remover and the marker cannot drift apart.
func CitationMarker() string { return citationMarker }

// citationExtensions returns the lowercase file extensions the corpus has actually shown
// this loop, taken from the paths admitted to the transcript.
//
// The set is LEARNED rather than listed, and that is what keeps this from being a rule
// about markdown, or about these two corpora, or about how one model writes a filename. A
// corpus of `.txt` notes teaches it `txt`; a corpus of `.json` records teaches it `json`.
// A corpus that has shown nothing teaches nothing, and then nothing is checked — absence
// of evidence yields no signal, which is the same discipline LexicalCoverage follows.
//
// It is also what keeps `internal/orderid.New` and `Node.js` out: `.new` and `.js` are not
// extensions this corpus has ever produced, so they are not candidate citations, so a
// correct answer that names a Go symbol is left exactly as written.
func citationExtensions(admitted []string) map[string]bool {
	exts := map[string]bool{}
	for _, p := range admitted {
		if e := textfold.WrittenPath(p).Ext(); e != "" {
			exts[e] = true
		}
	}
	return exts
}

// The extension expression is textfold.Path's, as of 2026-08-28. It was written out four
// times — three in this file, one in provenance.go — and one of the four folded the Unicode
// dashes first while three did not. It is a method on a value the fold constructs now, so
// the unfolded spelling is not available to write.

// The path-token scanning moved to textfold on 2026-08-28: `pathRune`, `trailingPathPunct`,
// `forEachTokenSpan` and `forEachDashPiece` are `textfold.Prose`'s. Every rune decision they
// make is a dash-family decision, and leaving them here meant exporting the family as a
// predicate — which is exactly what let three of the four extension expressions forget to
// apply it.
//
// The fold is applied only when deciding WHICH path to look up; the prose keeps what the
// model wrote, so a marked citation is still marked where the reader sees it.

// hasCorpusExt reports whether the token at [lo,hi) in p, read as a path, ends in an
// extension the corpus uses.
func hasCorpusExt(p textfold.Prose, lo, hi int, exts map[string]bool) bool {
	ext := textfold.WrittenPath(p.Token(lo, p.TrimTrailingPunct(lo, hi))).Ext()
	return ext != "" && exts[ext]
}

// citedPath is one distinct document an answer claims to cite: the path to LOOK UP, folded
// to ASCII dashes, and every PLACE the answer wrote it. The lookup and the places are kept
// apart because the lookup must reach the corpus and the marking must reach the reader —
// marking the folded form would insert a path the answer never contained, and looking up
// the raw form is what produced the defect this exists to fix.
//
// The places are byte ranges, recorded here, because here is where they are known. Marking
// used to search the prose for the token a second time and re-decide its boundaries; it
// does not, because the extraction that found it kept where it was (2026-08-26).
type citedPath struct {
	lookup string
	occ    []Occurrence
}

// place is one occurrence, named by where it sits in the extraction's own output: which
// cited path, and which of that path's occurrences.
//
// The extraction walks the answer once, left to right, so the places come out in the order
// the answer wrote them. Marking walks them in that order and never sorts — a consumer that
// sorts what it was handed is the shape internal/archlint forbids one scope up, and it
// would be no better here.
type place struct{ path, occ int }

// extractCitedPaths finds the distinct path-like tokens in an answer whose extension the
// corpus uses, in order of first appearance, each with every place it stands — and the
// flat list of those places, in the order the answer wrote them.
//
// The token must look like a path a corpus lookup could resolve: no scheme, no absolute
// or parent-relative form, and an extension the corpus has shown. Trailing sentence
// punctuation is trimmed, because "see docs/OPERATIONS.md." is a citation followed by a
// full stop and not a path ending in a dot.
func extractCitedPaths(answer string, exts map[string]bool) ([]citedPath, []place) {
	if len(exts) == 0 {
		return nil, nil
	}
	var out []citedPath
	var order []place
	at := map[string]int{}
	prose := textfold.PathsIn(answer)
	consider := func(lo, hi int) {
		tok := prose.Token(lo, hi)
		// Judged on the RAW token, before any trimming: a traversal cannot resolve in
		// a corpus, and trimming first would quietly turn `../other/x.md` into a
		// DIFFERENT path and then check that one instead.
		//
		// `//` is refused with it, and that is a decision rather than an oversight
		// (2026-08-26). pathRune excludes `:`, so a URL arrives here already split at
		// the scheme's colon — `//example.com/docs/x.md` — and collapsing the separator
		// would turn an external link into a citation of a document this project does
		// not hold and bracket it as an invention. The cost is asymmetric: refusing a
		// `docs//x.md` typo loses one check, while accepting `//host/x.md` marks correct
		// content as fabricated, which is the defect the 2026-08-09 dash fix existed to
		// undo.
		//
		// A LEADING SEPARATOR IS NO LONGER REFUSED. It used to be, on the same grounds
		// as the traversal — "an absolute path cannot resolve in a corpus" — and that
		// was wrong twice over. A project path carries no leading separator, so
		// `/README.md` is not an absolute path in a corpus, it is how a model spells the
		// file at the root; and refusing the token did not report it as unresolvable, it
		// kept it out of the check entirely. `/docs/OPERATIONS.md` — the fabrication
		// three runs of the 2026-08-05 study produced — yielded no citation, no marker
		// and no Fabricated verdict. One separator and the check did not run. It is
		// folded by corpusPath now, with everything else, and decided.
		if strings.Contains(tok, "..") || strings.Contains(tok, "//") {
			return
		}
		// Only TRAILING punctuation is trimmed. A leading dot is part of the name —
		// `.github/workflows/ci.yml` is a real path, and trimming it would check
		// `github/workflows/ci.yml`, which is not the path that was cited.
		raw := prose.Token(lo, prose.TrimTrailingPunct(lo, hi))
		if raw == "" {
			return
		}
		// Which document this names, decided once, here, where the path to look up is
		// what is being built. The prose keeps the spelling the model wrote — the
		// occurrence below is the RAW token's own range — so folding the lookup cannot
		// move a marker or alter a quotation. The fold is not a step this can skip:
		// textfold.WrittenPath IS the fold, and Ext is a method on what it built.
		written := textfold.WrittenPath(raw)
		p := corpusPath(written.String())
		ext := written.Ext()
		if ext == "" || !exts[ext] {
			return
		}
		// A bare extension ("md") or a token that is only an extension is not a path.
		if len(p) <= len(ext)+1 {
			return
		}
		o := Occurrence{Start: lo, End: lo + len(raw), Raw: raw}
		// Distinct DOCUMENTS, not distinct spellings: a path written once plainly and
		// once with typographic dashes is one citation, and every place is markable.
		i, ok := at[p]
		if !ok {
			i = len(out)
			at[p] = i
			out = append(out, citedPath{lookup: p})
		}
		order = append(order, place{path: i, occ: len(out[i].occ)})
		out[i].occ = append(out[i].occ, o)
	}
	prose.EachToken(func(lo, hi int) {
		// Joined first, because a path whose own hyphens are typographic is one path;
		// split only when the join produced an extension no corpus has, which is the
		// dash acting as punctuation.
		//
		// The "or it holds no typographic dash at all" arm this used to carry is gone,
		// and nothing changed with it: EachDashPiece offers a token holding no dash
		// whole. It was a question with a wrong answer available — asked with the
		// exported predicate, which is why it could be asked at all.
		if hasCorpusExt(prose, lo, hi, exts) {
			consider(lo, hi)
			return
		}
		prose.EachDashPiece(lo, hi, consider)
	})
	return out, order
}

// verifyCitations checks every path an answer cites and marks the ones the corpus does not
// contain. It returns the marked answer and the per-path verdicts.
//
// Existence is decided by ASKING THE CORPUS, through the same guard the tools use, so a
// path the librarian would have been refused is not reported as a document it could have
// cited. One line is requested rather than the file, because the question is whether the
// document resolves, not what it says.
//
// # What the object changed here, and what it did not (2026-08-26)
//
// The VERDICT is unchanged, deliberately: admitted, present-but-unread, absent, decided the
// same way, so nothing that was decided correctly before is decided differently now. The
// extraction stays too, and it stays for a reason that does not go away — a model can name
// a document it never read, and no object can tell you what an answer chose to write.
//
// What changed is what the check can SEE. The provenance object holds what each admitted
// document put in front of the model, so an occurrence can be asked whether it lies inside
// material the answer reproduced from one of them. That verdict rides on the occurrence,
// and the marker reads it: a name being CARRIED out of a document's own sentence is no
// longer annotated as though the answer had offered it as a source. Before this, the marker
// wrote inside a quotation and made the answer misquote a document that is present.
//
// # What it returns that it did not (2026-08-26)
//
// Citation.Fabricated. The marker had the distinction and every consumer of the VERDICTS had
// only the status, so a gate and a rubric went on failing correct answers after the reader
// had stopped seeing a bracket. It is decided here, once, beside the status, and carried.
func verifyCitations(ctx context.Context, c Corpus, g *Guard, answer string, prov *Provenance, log *slog.Logger) (string, []Citation) {
	if strings.TrimSpace(answer) == "" || c == nil {
		return answer, nil
	}
	cited, order := extractCitedPaths(answer, prov.extensions())
	if len(cited) == 0 {
		return answer, nil
	}
	if len(cited) > maxCheckedCitations {
		log.Warn("librarian: answer cites more paths than are checked; the remainder are NOT verified",
			slog.Int("cited", len(cited)), slog.Int("checked", maxCheckedCitations))
		cited = cited[:maxCheckedCitations]
	}

	var pdocs projectDocs
	cites := make([]Citation, 0, len(cited))
	absentPath := make(map[int]bool, len(cited))
	for i := range cited {
		cp := &cited[i]
		p := cp.lookup
		st := CitationAbsent
		var wrote string
		var candidates []string
		switch {
		case prov.Holds(p):
			st = CitationAdmitted
		default:
			if _, _, err := g.Resolve(p, false); err == nil {
				if _, rerr := c.Read(ctx, p, 0, 1); rerr == nil {
					st = CitationPresent
				}
			}
			// A name that stands at no path of the project is resolved against the
			// PROJECT'S documents (2026-10-13, withdrawing the first 2026-10-13 restriction to
			// what the run opened). A model writes `note-009.md` for
			// `reports/2026-07-22-gityard-note-009.md` as it writes `a, b through c`, and a
			// real document the run did not open is `present_not_read`, never `absent`.
			//
			// The two costs, stated. A project-wide tail match can name the wrong real
			// document: `notes.md` identifies `release-notes.md` when that is the only
			// document ending so, and the answer is credited with a source it may not have
			// meant (pinned by TestCitations_AProjectDocumentThatEndsTheSameWayIsTheCostOfTheRule).
			// An opened-only match calls a real document a fabrication, a false accusation
			// and not an imprecision. The first is chosen: its wrong answer is still a
			// document that exists, and when two do the run's own trace decides (below).
			if st == CitationAbsent {
				m, merr := pdocs.endingWith(ctx, c, g, p)
				switch {
				case merr != nil:
					// The set could not be read in full: say so, as itself.
					st = CitationUnresolved
					log.Warn("librarian: a cited name could not be resolved; the project's documents were not read in full",
						slog.String("name", p), slog.Any("err", merr))
				case len(m) == 1:
					wrote, p = p, m[0]
					if prov.Holds(p) {
						st = CitationAdmitted
					} else {
						st = CitationPresent
					}
				case len(m) > 1:
					// What the run read decides between them: it is a fact of this answer's
					// own trace. One read -> that one; several -> those; none -> all.
					var read []string
					for _, d := range m {
						if prov.Holds(d) {
							read = append(read, d)
						}
					}
					switch {
					case len(read) == 1:
						wrote, p, st = p, read[0], CitationAdmitted
					case len(read) > 1:
						st, candidates = CitationAmbiguous, read
					default:
						st, candidates = CitationAmbiguous, m
					}
				}
			}
		}
		// Asked of every occurrence, whatever the verdict: where a path stands is a fact
		// about the answer, and a reader of the object should not have to know that only
		// the absent ones were looked at.
		claimed := false
		for j := range cp.occ {
			o := &cp.occ[j]
			o.Reproduced = prov.Carried(answer, o.Start, o.End)
			if !o.Reproduced {
				claimed = true
			}
		}
		prov.record(p, cp.occ)
		// Fabricated is decided HERE, beside the status, because here is the only place
		// that has both the corpus and what the loop served. A rubric asking "did this
		// answer fabricate a source" reads this; it does not read the status and guess.
		cites = append(cites, Citation{Path: p, Status: st, Cited: wrote, Candidates: candidates,
			Fabricated: st == CitationAbsent && claimed})
		// Marked at every place the answer wrote it, because the reader has to see the
		// marker beside the path they are reading — EXCEPT where the answer is
		// reproducing a document it read, which is not a citation being offered and where
		// a bracket would falsify a quotation.
		absentPath[i] = st == CitationAbsent
	}
	marked := markCitations(answer, cited, order, absentPath)

	var invented, unread, ambiguous []string
	for _, ct := range cites {
		switch {
		case ct.Fabricated:
			invented = append(invented, ct.Path)
		case ct.Status == CitationPresent:
			unread = append(unread, ct.Path)
		case ct.Status == CitationAmbiguous:
			ambiguous = append(ambiguous, ct.Path+" -> "+strings.Join(ct.Candidates, " | "))
		}
	}
	if len(ambiguous) > 0 {
		sort.Strings(ambiguous)
		// Not marked in the prose: each candidate is a document of the project. Recorded,
		// because the name does not say which of them the answer meant.
		log.Warn("librarian: the answer cited a name that ends several documents of the project",
			slog.String("paths", strings.Join(ambiguous, "; ")))
	}
	if len(invented) > 0 {
		sort.Strings(invented)
		// WARN, not Debug: the answer went out with a fabricated citation in it, and the
		// marking is invisible to anything that only reads `sources`.
		//
		// It reports the FABRICATIONS and not every absent path (2026-08-26). An absent
		// name the answer carried out of a document it quoted is not something an
		// operator has to look at, and warning about it taught a reader of the log the
		// same wrong thing the rubric was being taught.
		log.Warn("librarian: the answer claimed paths that are not in this project",
			slog.String("paths", strings.Join(invented, " ")),
			slog.Int("cited", len(cites)))
	}
	if len(unread) > 0 {
		sort.Strings(unread)
		// A real document the loop never opened. Not marked in the prose — the path is
		// true — but recorded, because the support for that sentence is not what it looks
		// like, and this is the only place that difference is visible.
		log.Warn("librarian: the answer cited real documents it never read",
			slog.String("paths", strings.Join(unread, " ")))
	}
	return marked, cites
}

// markCitations inserts the marker after each place that needs one, in one pass.
//
// # What it stopped doing (2026-08-26)
//
// It used to be handed a PATH and go looking for it: every substring match, each one
// re-judged for a path boundary so that `a/b.md` was not marked inside `x/a/b.md`, and each
// one checked for a marker already following it so that marking twice was marking once.
// All three were the cost of having thrown away where the token stood. The extraction keeps
// that now, so this walks the places it was given, in the order the answer wrote them, and
// inserts. The boundary is structural — a token span is a maximal run of path characters,
// so `x/a/b.md` was never the same occurrence as `a/b.md` — and idempotence is not a
// property it needs, because it visits a place once.
//
// It does not sort. `order` is the extraction's own left-to-right walk, so the places
// arrive ascending; re-ordering what it was handed is the shape internal/archlint forbids
// of a search answer's consumer, and the reason is the same one here.
func markCitations(answer string, cited []citedPath, order []place, absent map[int]bool) string {
	var b strings.Builder
	at := 0
	for _, pl := range order {
		if pl.path >= len(cited) || !absent[pl.path] {
			continue
		}
		o := cited[pl.path].occ[pl.occ]
		if o.Reproduced || o.End < at || o.End > len(answer) {
			continue
		}
		if b.Cap() == 0 {
			b.Grow(len(answer) + len(citationMarker))
		}
		b.WriteString(answer[at:o.End])
		b.WriteString(citationMarker)
		at = o.End
	}
	if at == 0 {
		return answer
	}
	b.WriteString(answer[at:])
	return b.String()
}

// CitationSummary renders the verdicts for a log line or a test failure message.
func CitationSummary(cites []Citation) string {
	if len(cites) == 0 {
		return "(none)"
	}
	parts := make([]string, 0, len(cites))
	for _, c := range cites {
		parts = append(parts, fmt.Sprintf("%s=%s", c.Path, c.Status))
	}
	return strings.Join(parts, " ")
}

// projectDocs is the project's documents, read at most once per answer and only when a name
// needs them.
type projectDocs struct {
	docs []string
	err  error
	done bool
}

// endingWith is the documents of the project whose path ends with name, sorted, never name
// itself. The set comes from the corpus when it can give it whole (DocumentSet), and otherwise
// from listing every directory under the guard. Either way it is the whole set or an error:
// there is no bound, and a listing that fails is returned as the error, not as a shorter set.
func (pd *projectDocs) endingWith(ctx context.Context, c Corpus, g *Guard, name string) ([]string, error) {
	if name == "" {
		return nil, nil
	}
	if !pd.done {
		pd.done = true
		pd.docs, pd.err = projectDocuments(ctx, c, g)
	}
	if pd.err != nil {
		return nil, pd.err
	}
	var out []string
	for _, d := range pd.docs {
		if d != name && strings.HasSuffix(d, name) {
			out = append(out, d)
		}
	}
	sort.Strings(out)
	return out, nil
}

func projectDocuments(ctx context.Context, c Corpus, g *Guard) ([]string, error) {
	var all []string
	if ds, ok := c.(DocumentSet); ok {
		var err error
		if all, err = ds.ProjectDocuments(ctx); err != nil {
			return nil, err
		}
	} else {
		var walk func(dir string) error
		walk = func(dir string) error {
			if err := ctx.Err(); err != nil {
				return err
			}
			entries, err := c.List(ctx, dir)
			if err != nil {
				return fmt.Errorf("listing %q: %w", dir, err)
			}
			for _, e := range entries {
				rel := e.Name
				if dir != "." && dir != "" {
					rel = dir + "/" + e.Name
				}
				if _, _, gerr := g.Resolve(rel, e.IsDir); gerr != nil {
					continue
				}
				if e.IsDir {
					if err := walk(rel); err != nil {
						return err
					}
				} else {
					all = append(all, rel)
				}
			}
			return nil
		}
		if err := walk("."); err != nil {
			return nil, err
		}
		return all, nil
	}
	out := all[:0:0]
	for _, d := range all {
		if _, _, err := g.Resolve(d, false); err == nil {
			out = append(out, d)
		}
	}
	return out, nil
}
