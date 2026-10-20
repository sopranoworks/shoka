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
// # Why the answer is not marked (2026-10-20)
//
// It used to be: a path the corpus lacked was followed by "[unverified: no such document in
// this project]". The check's reading of an answer's voice decided where, and each new answer
// could need another rule. The answer text is now returned exactly as written. The facts
// travel beside it as statuses, and the decision model reads the answer and those facts and
// returns its probability that the answer names, as a source, a file that does not exist
// (evaluation.go).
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
// The statuses are facts and are deliberately distinct. "Absent": no document stands there.
// "Present": a real document the loop never opened — the answer's support for a claim that
// rests on it is not what it appears to be. Collapsing them would hide the second behind
// the first. None of them is a verdict about the answer; that is the evaluation's.
type CitationStatus string

const (
	// CitationAdmitted: the document was read into THIS answer's transcript. The
	// citation is backed by material the model actually saw.
	CitationAdmitted CitationStatus = "admitted"
	// CitationPresent: the document is in the project but was never read during this
	// question. The path is real; the implied "I read this" is not.
	CitationPresent CitationStatus = "present_not_read"
	// CitationAbsent: no such document in the project. A fact: whether the answer offered
	// the name as a source is the evaluation's to judge (evaluation.go).
	CitationAbsent CitationStatus = "absent"
	// CitationAmbiguous: the name as written stands at no path of the project, and more than
	// one document of the project ends with it (2026-10-13). Candidates names them.
	// It is not a fabrication: the name leads to real documents, and which of them
	// the answer meant is the one thing it did not say.
	CitationAmbiguous CitationStatus = "ambiguous"
	// CitationUnresolved: the name stands at no path of the project and the corpus could
	// not answer in full which documents it identifies, so whether a document ends with it is not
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
}

// maxCheckedCitations bounds the lookups one answer can trigger. An answer citing more
// than this is not a normal answer, and the overflow is REPORTED rather than silently
// dropped — an unchecked path must never be mistaken for a checked one.
const maxCheckedCitations = 64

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

// citedPath is one distinct document an answer names: the path to LOOK UP, folded to ASCII
// dashes, and every PLACE the answer wrote it. The lookup and the places are kept apart
// because the lookup must reach the corpus while the places stay the answer's own spelling.
//
// The places are byte ranges, recorded where the token was found, so nothing searches the
// prose a second time and re-decides its boundaries (2026-08-26).
type citedPath struct {
	lookup string
	occ    []Occurrence
}

// extractCitedPaths finds the distinct path-like tokens in an answer whose extension the
// corpus uses, in order of first appearance, each with every place it stands. Finding a name
// is not judging it.
//
// The token must look like a path a corpus lookup could resolve: no scheme, no absolute
// or parent-relative form, and an extension the corpus has shown. Trailing sentence
// punctuation is trimmed, because "see docs/OPERATIONS.md." is a citation followed by a
// full stop and not a path ending in a dot.
func extractCitedPaths(answer string, exts map[string]bool) []citedPath {
	if len(exts) == 0 {
		return nil
	}
	var out []citedPath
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
	return out
}

// verifyCitations establishes, for every path-shaped name an answer writes, the facts the
// machine can establish cheaply: whether a document stands there, which document it is, and
// whether the run read it. It returns those facts and nothing else: it does not judge, and it
// does not touch the answer.
//
// Existence is decided by ASKING THE CORPUS, through the same guard the tools use, so a
// path the librarian would have been refused is not reported as a document it could have
// cited. One line is requested rather than the file, because the question is whether the
// document resolves, not what it says. The cost is the number of names in the answer, not
// the size of the project.
//
// # What it stopped doing (2026-10-20)
//
// It used to turn the facts into a verdict: Citation.Fabricated, written by rules that grew a
// case at a time (a name the answer reproduced, a name the material mentions), and a marker
// written into the answer text. Both are gone. Whether the answer names, as a source, a file
// that does not exist is the decision model's to judge from the answer and these facts
// (evaluation.go), and what it says travels beside the answer as an evaluation.
func verifyCitations(ctx context.Context, c Corpus, g *Guard, answer string, prov *Provenance, log *slog.Logger) []Citation {
	if strings.TrimSpace(answer) == "" || c == nil {
		return nil
	}
	cited := extractCitedPaths(answer, prov.extensions())
	if len(cited) == 0 {
		return nil
	}
	if len(cited) > maxCheckedCitations {
		log.Warn("librarian: answer cites more paths than are checked; the remainder are NOT verified",
			slog.Int("cited", len(cited)), slog.Int("checked", maxCheckedCitations))
		cited = cited[:maxCheckedCitations]
	}

	cites := make([]Citation, 0, len(cited))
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
				// ASKED, not matched: the corpus says which documents this name identifies,
				// from its own catalog, and this check does no matching of its own. It
				// hands over the name as written and two facts that may help choose —
				// the paths this same answer named, and the paths the run read — and keeps
				// only what is its own: whether the run read what came back, and the
				// outcome the count of candidates means.
				// Admit is the guard, so the corpus drops what the librarian could not cite
				// BEFORE it weighs the hints: a hint never ends in a refused document.
				hints := Hints{Read: prov.Paths(), Admit: func(d string) bool {
					_, _, gerr := g.Resolve(d, false)
					return gerr == nil
				}}
				for j := range cited {
					if j != i {
						hints.Named = append(hints.Named, cited[j].lookup)
					}
				}
				m, merr := c.Identify(ctx, p, hints)
				if merr == nil {
					// The same guard the tools use, applied again for a corpus that does not
					// weigh Hints.Admit: an ignored or escaping path is not a document the
					// librarian could have cited.
					kept := m[:0:0]
					for _, d := range m {
						if _, _, gerr := g.Resolve(d, false); gerr == nil {
							kept = append(kept, d)
						}
					}
					m = kept
				}
				switch {
				case merr != nil:
					// The question could not be answered completely: say so, as itself.
					st = CitationUnresolved
					log.Warn("librarian: a cited name could not be resolved; the corpus could not answer in full",
						slog.String("name", p), slog.Any("err", merr))
				case len(m) == 1:
					wrote, p = p, m[0]
					if prov.Holds(p) {
						st = CitationAdmitted
					} else {
						st = CitationPresent
					}
				case len(m) > 1:
					// Several remain after the corpus weighed the hints: the name does not
					// say which, and the answer is not credited with any of them.
					st, candidates = CitationAmbiguous, m
				}
			}
		}
		// Where each place the answer wrote the name stands is recorded as a fact about the
		// answer; nothing here asks what voice it was written in.
		prov.record(p, cp.occ)
		cites = append(cites, Citation{Path: p, Status: st, Cited: wrote, Candidates: candidates})
	}

	var absent, unread, ambiguous []string
	for _, ct := range cites {
		switch ct.Status {
		case CitationAbsent:
			absent = append(absent, ct.Path)
		case CitationPresent:
			unread = append(unread, ct.Path)
		case CitationAmbiguous:
			ambiguous = append(ambiguous, ct.Path+" -> "+strings.Join(ct.Candidates, " | "))
		}
	}
	if len(ambiguous) > 0 {
		sort.Strings(ambiguous)
		// Each candidate is a document of the project. Recorded, because the name does not
		// say which of them the answer meant.
		log.Warn("librarian: the answer cited a name that ends several documents of the project",
			slog.String("paths", strings.Join(ambiguous, "; ")))
	}
	if len(absent) > 0 {
		sort.Strings(absent)
		// A fact, not a verdict: no document of the project stands at these names. Whether the
		// answer offered them as sources is the evaluation's to say.
		log.Warn("librarian: the answer wrote names with no document in this project",
			slog.String("paths", strings.Join(absent, " ")),
			slog.Int("cited", len(cites)))
	}
	if len(unread) > 0 {
		sort.Strings(unread)
		// A real document the loop never opened. The path is true, but the support for that
		// sentence is not what it looks like, and this is the only place that difference is
		// visible.
		log.Warn("librarian: the answer cited real documents it never read",
			slog.String("paths", strings.Join(unread, " ")))
	}
	return cites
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
