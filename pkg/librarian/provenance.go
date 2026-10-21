package librarian

import (
	"path"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	"github.com/sopranoworks/shoka/pkg/librarian/textfold"
)

// Where an answer came from, as one object (2026-08-26).
//
// # Why it exists
//
// It did not, and seventeen representations grew in its place. One rule — "which documents
// were read" — had four implementations that disagreed about multiplicity. Four more
// decided what an answer drew on by pattern-matching its prose, and one of those had to
// delete a marker another one wrote in order to work. None of that is seventeen mistakes:
// it is what happens when there is nothing to carry, so every caller assembles what it
// needs out of whatever is in reach where it stands.
//
// A field going missing at a boundary is the same absence from the other side. `Match`
// stopped at the librarian adapter and the transcript stopped at runLoop's return because
// no object's crossing was ever the thing being decided — only a list of fields each
// boundary judged one at a time, and a judgement omitted is a fact lost.
//
// The row side already had the shape: search.Match carries a row's provenance,
// storage.SearchMatch is an ALIAS rather than a conversion, and the MCP output and the
// WebSocket frame carry that same type unconverted. Nothing re-derives it because there is
// something to pass. This is the answer's.
//
// # What it holds, and why each thing is on it
//
//   - The documents the loop put in front of the model, in first-admission order. Four
//     callers wanted this and built it four times.
//   - What each of those documents served — the text, by reference. This is what makes a
//     name reproduced from a document's own sentence distinguishable from a source the
//     answer claims, and it is the fact that used to die with runLoop's local `messages`.
//   - Every path retrieval RETURNED, read or not. A different question from the first one
//     ("has retrieval seen this at all"), and the one convergence is measured against.
//   - Where each cited path stands in the answer, recorded once by the extraction that
//     found it, so nothing searches the prose a second time to re-find a token it already
//     had.
//
// # What is NOT on it, and why
//
// Citation VERDICTS. A citation is a claim the ANSWER makes; this object is what the LOOP
// served. Keeping them apart is what lets the verdict be decided against the object rather
// than beside it — and it is why `Result` carries both without carrying anything twice.
//
// # Copying
//
// Nothing here duplicates a document body. Go strings are immutable and shared, so holding
// the text a tool result was built from retains the allocation that already existed rather
// than making a second one; what changes is that it outlives runLoop instead of becoming
// garbage at its return. The bound is the one the budget already imposes on admitted
// material (Trace.AdmittedChars).
//
// # Construction
//
// Admit and Surface are the whole of it, and the live path reaches them through the served
// memo as the loop serves. They are exported because a fixture builds the same object the
// same way — a test that assembled a parallel shape would be the defect this replaces,
// wearing a smaller hat.
//
// A nil *Provenance is valid and inert at every accessor.
type Provenance struct {
	mu sync.Mutex

	// docs is every document some body of which was put in front of the model, in the
	// order it first was. Document is the wire shape too (see Documents).
	docs []Document
	at   map[string]int

	// served is what each of those documents actually served, in the order it served
	// it. A ranged read of a different span is another entry, not a replacement: both
	// were in front of the model and either can be the one an answer reproduces.
	served map[string][]string

	// surfaced is every path any search returned, read or not, in first-seen order.
	surfaced []string
	seen     map[string]bool

	// occ is where each cited path stands in the answer, filled by the extraction.
	occ map[string][]Occurrence

	// handed is every document the answering model was handed, in the order it first was:
	// the n'th entry carries marker n+1 (references.go). It is the run's table of markers.
	// A document is in it from the moment a tool result naming it is built, whether its text
	// was put in front of the model (docs, above) or only its name was.
	handed []string
	marked map[string]int
}

// Document is one document an answer could have drawn on.
//
// It is the object's own type AND the wire shape the MCP tool returns
// (internal/tools.AskTheLibrarianSource is an alias of it), so there is no second struct
// assembled field by field at that boundary and no way for the two to drift.
//
// Snippet has never been filled and is kept because it is the published shape; a source is
// a document the loop opened, and what it said is the answer's business.
type Document struct {
	Path    string `json:"path"`
	Snippet string `json:"snippet,omitempty"`
}

// Occurrence is one place a cited path stands in an answer.
//
// Start and End are byte offsets into the answer the extraction ran over, recorded when
// the token was found. Nothing looks for it again.
type Occurrence struct {
	Start, End int
	// Raw is the spelling the answer used, which may differ from the path looked up: a
	// model types filenames the way prose is typeset.
	Raw string
}

// NewProvenance returns an empty object. The loop's served memo owns one per attempt.
func NewProvenance() *Provenance {
	return &Provenance{
		at:     map[string]int{},
		served: map[string][]string{},
		seen:   map[string]bool{},
		occ:    map[string][]Occurrence{},
		marked: map[string]int{},
	}
}

// Mark is the marker of a document the answering model is being handed, assigned the first
// time and the same for the rest of the run. It is keyed by which document the path names
// (corpusPath), so `./x.md` and `x.md` are one document with one marker.
//
// A nil object hands out no marker and returns "".
func (p *Provenance) Mark(docPath string) string {
	if p == nil || docPath == "" {
		return ""
	}
	k := corpusPath(docPath)
	p.mu.Lock()
	defer p.mu.Unlock()
	n, ok := p.marked[k]
	if !ok {
		p.handed = append(p.handed, k)
		n = len(p.handed)
		p.marked[k] = n
	}
	return MarkerOf(n)
}

// Handed is the document a marker stands for, and whether the run handed that marker out.
// The marker is compared as the text it is written as: the table holds exactly the markers
// Mark returned.
func (p *Provenance) Handed(marker string) (string, bool) {
	if p == nil {
		return "", false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for i, d := range p.handed {
		if MarkerOf(i+1) == marker {
			return d, true
		}
	}
	return "", false
}

// Admit records that this document put this text in front of the model, and reports
// whether the text is NEW.
//
// Novelty is decided by the bytes and not by the arguments that asked for them: two
// requests that produce the same text are one admission however they were phrased, and a
// genuinely different span of a large document is a second one however similar the
// phrasing. That is the rule the served memo needs, and it is decided here because this is
// where the text is — the memo used to keep a hash of it for the same purpose, which was
// the same fact held twice in a lossier form.
func (p *Provenance) Admit(docPath, text string) bool {
	if p == nil || docPath == "" {
		return true
	}
	// Keyed by which document this names, not by how the caller spelled it: the read
	// tool admits the path the MODEL asked for, and a model writes `./x.md` for `x.md`
	// as readily as the corpus does not (2026-08-26).
	docPath = corpusPath(docPath)
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, held := range p.served[docPath] {
		if held == text {
			return false
		}
	}
	if _, ok := p.at[docPath]; !ok {
		p.at[docPath] = len(p.docs)
		p.docs = append(p.docs, Document{Path: docPath})
	}
	p.served[docPath] = append(p.served[docPath], text)
	return true
}

// Surface records the paths one search returned and reports how many retrieval had never
// returned before.
func (p *Provenance) Surface(paths []string) int {
	if p == nil {
		return 0
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	novel := 0
	for _, s := range paths {
		if s == "" || p.seen[s] {
			continue
		}
		p.seen[s] = true
		p.surfaced = append(p.surfaced, s)
		novel++
	}
	return novel
}

// Holds reports whether any body of this document was put in front of the model.
//
// The path is read through corpusPath, so a caller asking after `./x.md` is asking after
// the same document as one asking after `x.md` — which is what the corpus half of the
// citation check has always answered, and what this half did not (2026-08-26).
func (p *Provenance) Holds(docPath string) bool {
	if p == nil {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	_, ok := p.at[corpusPath(docPath)]
	return ok
}

// corpusPath is which document in this project a written path names.
//
// # Why this exists, and why here
//
// A token was compared as a string, and a path is not a string. `Provenance.Holds` read an
// exact map key; the corpus half reached the store through Guard.Resolve -> relWithin,
// which is filepath.Join followed by filepath.Rel — and filepath.Join CLEANS. So the two
// halves of one check disagreed about what a path is, and the disagreement failed in both
// directions: `./README.md` on a document the run had read came back present_not_read, "the
// path is real; the implied I-read-this is not", of a document it had just read; and a
// leading separator kept a token out of the extraction entirely, so `/docs/OPERATIONS.md` —
// the fabrication three separate runs of the 2026-08-05 study produced — was not reported,
// not marked, and never reached Fabricated at all. One separator and the check did not run.
//
// It is HERE because this is where a document's identity is decided: the keys of `at` ARE
// that identity, and the rule for which document a written path names belongs beside them.
// Admit keys by it, Holds asks by it, and extractCitedPaths looks up by it. Three callers,
// one definition, none of them deriving it again — which is the standing Carried set one
// field over.
//
// # The rule, and what is deliberately not in it
//
// A leading separator is dropped: a project path carries none, so `/x.md` is `x.md` and
// there is no second document it could name. The rest is path.Clean, which is not a new
// rule — it is the one relWithin has been applying on the corpus side all along, brought to
// the side that was missing it, so the two cannot disagree again.
//
// Not folded, and each for the same reason — it would name a DIFFERENT document:
//
//   - case. `readme.md` and `README.md` are two documents in a store that keeps both, and
//     folding would let a citation of one pass as a citation of the other.
//   - a backslash. `\` is not a path rune, and making it one would make `and\or`
//     path-shaped.
//   - `..` and `//`. Cleaning would resolve them, and the extraction refuses them BEFORE
//     the lookup for reasons of its own — a traversal names another document, and `//` is
//     what a URL's authority looks like once pathRune has split the scheme's colon off.
//     See extractCitedPaths.
//
// # A PART of a name is not a name — stated 2026-09-01
//
// **A written path names the document standing at exactly that path once the leading
// separator and the relative markers are cleaned away, and no other: not the document whose
// basename it is, and not the document whose name it is the tail of.**
//
// The sentence is here because the case that provoked it is not covered by the paragraph
// above and reads, from a gate's output alone, as though it were. A live run cited
// `gityard-note-009.md`; `reports/2026-07-22-gityard-note-009.md` is a document that corpus
// holds and that the same answer read; the check reported `absent` and the answer was marked
// as having invented a source. The obvious reading is "the answer wrote the BASENAME and the
// exact match refused it", and the obvious repair follows from it.
//
// Counted, that reading is false. Every filename in that corpus carries the date prefix the
// case is built around, so the basename of the document is `2026-07-22-gityard-note-009.md`.
// What the answer wrote matches NOTHING there — not a path, not a basename, not a whole
// trailing path segment. It is a suffix of one basename with the date dropped, and it is
// reachable only by matching PART of a filename against part of another
// (libbench.TestTheSameDayCorpusHoldsNoDocumentOfThatName counts all four).
//
// So the two repairs this case invites are both refused, and each for its own reason:
//
//   - MATCHING BY BASENAME does not resolve it at all — the basenames carry the date — and
//     it re-decides, against 2026-08-26, a question that was settled by measurement: it
//     would report `reports/progress/<slug>.md`, a real report cited under the wrong
//     directory, as a citation of the document at `reports/<slug>.md` that the run read.
//     That is one of the two recorded 2026-08-05 fabrications and the reason this check
//     exists. TestCitations_TheMatchIsExactAndNotByBasename holds it.
//   - MATCHING A TAIL OF A BASENAME does resolve it, and is rejected as a rule tuned to one
//     corpus and one answer. It is only expressible as "a name shorter than a served
//     document's basename, matching its end at a hyphen" — which is a rule about
//     `YYYY-MM-DD-slug.md`, a convention of this project's reports rather than a property of
//     corpora, and which makes `notes.md` a citation of `release-notes.md`. It is recorded
//     here with its reason so it is not reinvented from the same gate output.
//
// What the case IS, then, is the 2026-08-05 near-miss family and not its mirror: an answer
// that constructs a filename it never saw, out of one it did. The check reports that
// correctly, and a caller who follows the citation finds nothing, which is what the mark
// says. Whether a model should be shortening a name it read is a question about the loop's
// instructions and about what a caller is told beside the mark, and neither is here.
func corpusPath(s string) string {
	if s == "" {
		return ""
	}
	return path.Clean(strings.TrimLeft(s, "/"))
}

// Documents is the answer's sources: every document the loop opened, in the order it first
// did. It is the value the MCP tool returns, unconverted.
//
// Distinct, because a document is a source once however many times it was served — and the
// four derivations this replaces disagreed about exactly that. The other reading, "how many
// read calls happened", is a fact about the LOOP and is in Result.Calls, where it always
// was.
//
// Read-only: the slice is the object's own.
func (p *Provenance) Documents() []Document {
	if p == nil {
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.docs
}

// Paths is Documents as paths, for a caller whose surface is a list of strings.
func (p *Provenance) Paths() []string {
	if p == nil {
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make([]string, 0, len(p.docs))
	for _, d := range p.docs {
		out = append(out, d.Path)
	}
	return out
}

// SurfacedPaths is every path retrieval returned, read or not, in first-seen order.
func (p *Provenance) SurfacedPaths() []string {
	if p == nil {
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.surfaced
}

// Occurrences is where a cited path stands in the answer, as the extraction recorded it.
func (p *Provenance) Occurrences(docPath string) []Occurrence {
	if p == nil {
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.occ[corpusPath(docPath)]
}

// Carried reports whether the text at [start,end) of an answer stands inside material the
// answer took from a document this run admitted.
//
// This is the ONE definition of the line between a name being CARRIED out of a document the
// answer read and a name the answer writes in its own voice, and it is a method here because
// here is what was served. It no longer decides whether a citation is fabricated (that is the
// decision model's, evaluation.go); the rubric that asks whether an answer must deny a
// document's presence reads it.
//
// The span is a byte range into the SAME string the caller is judging: the extraction that
// found a cited path recorded it, and a rubric looking for a name finds it. What the two
// then ask is identical.
func (p *Provenance) Carried(answer string, start, end int) bool {
	return p.reproduces(wordWindow(answer, start, end))
}

// Served is the text this document put in front of the model, in the order it did.
//
// Exported because a rubric asking whether an answer's claim is in what it read is asking
// this, and asking it of the object is the point.
func (p *Provenance) Served(docPath string) []string {
	if p == nil {
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.served[corpusPath(docPath)]
}

// Mentions is the documents the run read whose text contains this name, in the order they were
// first read. It is a fact about the material and nothing more: a name a document mentions is
// not thereby a name the project holds, and it is not thereby a name the answer invented. The
// comparison is textfold's, so a typographic difference between the answer's spelling and the
// document's does not hide it.
func (p *Provenance) Mentions(name string) []string {
	if p == nil {
		return nil
	}
	q := textfold.Quoted(name)
	if q.String() == "" {
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	var out []string
	for _, d := range p.docs {
		for _, body := range p.served[d.Path] {
			if q.Within(body) {
				out = append(out, d.Path)
				break
			}
		}
	}
	return out
}

// record stores where each occurrence of a cited path stood.
func (p *Provenance) record(docPath string, occ []Occurrence) {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	k := corpusPath(docPath)
	// Appended: two names the answer wrote can resolve to one served document (2026-10-13).
	p.occ[k] = append(p.occ[k], occ...)
}

// count is how many documents were admitted (the served memo's `distinct`).
func (p *Provenance) count() int {
	if p == nil {
		return 0
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.docs)
}

// extensions is the lowercase file extensions this run's corpus has actually shown, taken
// from the documents it admitted.
//
// LEARNED rather than listed, which is what keeps the citation check from being a rule
// about markdown, about these two corpora, or about how one model writes a filename. A
// corpus that has shown nothing teaches nothing, and then nothing is checked — absence of
// evidence yields no signal.
func (p *Provenance) extensions() map[string]bool {
	if p == nil {
		return nil
	}
	p.mu.Lock()
	paths := make([]string, 0, len(p.docs))
	for _, d := range p.docs {
		paths = append(paths, d.Path)
	}
	p.mu.Unlock()
	return citationExtensions(paths)
}

// reproduces reports whether this piece of an answer was taken from a document the run
// admitted.
//
// # What it is asked
//
// `window` is a cited path together with the word before it and the word after it, as the
// ANSWER writes them (see wordWindow). The question is whether some document put that same
// run of words in front of the model.
//
// One word on each side, and not the token alone, because the token alone is the name and
// a name says nothing about who is speaking: an answer that writes `README.md` in its own
// sentence and a document that mentions `README.md` in its own sentence produce the same
// token and different neighbours. One word on each side is the least context that
// distinguishes them, and it is a structural minimum rather than a tuned width — nothing
// here was chosen by measuring how often it fires.
//
// # Why comparison is not equality
//
// A model asked for prose types what it reproduces the way prose is typeset: the measured
// case had U+202F NARROW NO-BREAK SPACE inside a date, U+2019 for an apostrophe, and a
// paragraph break rendered as one space, against a document holding ASCII throughout. None
// of those is a difference in what was said. So both sides are folded — whitespace runs to
// one space, the typographic dashes and quotes to their ASCII forms — and nothing else is
// touched: no case folding, no stemming, no word removal, because a quotation that differs
// in a WORD is not a quotation.
// # Why the DOCUMENT is never folded
//
// Only the window is. Folding both sides and calling strings.Contains was the obvious
// shape and it was measured: it re-derived the folded form of every served body once per
// occurrence, which on a ten-document transcript with a handful of citations more than
// doubled the allocations of the whole check. That is the defect this object exists to
// remove, one scope down — a fact computed again because nothing carried it — and the
// answer is not to carry it either. The comparison reads the document AS IT IS and folds
// as it walks, so nothing is derived and nothing is retained.
func (p *Provenance) reproduces(window string) bool {
	if p == nil {
		return false
	}
	q := textfold.Quoted(window)
	if q.String() == "" {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, bodies := range p.served {
		for _, body := range bodies {
			if q.Within(body) {
				return true
			}
		}
	}
	return false
}

// The fold this file applies is textfold's, as of 2026-08-28, and the comparison that
// applies it is textfold.Quotation's.
//
// It used to be declared here as `foldRune`, whose comment said "One definition, so the
// folding done to a window and the folding done while walking a document cannot drift" —
// right about the two call sites below and wrong about its scope, because three more
// declarations of the same families existed outside this file. The definition became one
// for the repository on 2026-08-28; the two call sites became one method on the same day
// this file stopped being able to see the per-rune fold at all.
//
// `foldForQuotation` went with them. It had no callers: the materialised fold was left
// behind when the comparison moved to the streaming one, and nothing noticed because an
// unexported function with no callers compiles.

// wordWindow is the answer text from the start of the word before [start,end) to the end of
// the word after it — the piece reproduces asks about.
//
// Words are whitespace-delimited, so the window keeps whatever markup the model wrapped the
// path in: a backticked `README.md` is a different word from a bare one, and that is the
// point — a document's own sentence does not carry the answer's formatting.
//
// With no word on a side, the window stops at the occurrence's own word rather than running
// to the end of the answer: an occurrence at the very edge is still checked against the
// context it does have.
//
// It returns "" when there is NO context — when the window is the occurrence and nothing
// else, which is an answer consisting of a bare path. A name on its own is a name, and any
// document that mentions it contains it; calling that a reproduction would excuse the one
// case with no evidence at all in it.
func wordWindow(s string, start, end int) string {
	if start < 0 || end > len(s) || start >= end {
		return ""
	}
	lo := wordStartAt(s, start)
	if prev := wordBefore(s, lo); prev >= 0 {
		lo = prev
	}
	hi := wordEndAt(s, end)
	if next := wordAfter(s, hi); next >= 0 {
		hi = next
	}
	if lo == start && hi == end {
		return ""
	}
	return s[lo:hi]
}

func decodeRuneAt(s string, i int) (rune, int) { return utf8.DecodeRuneInString(s[i:]) }

func prevRuneStart(s string, i int) int {
	_, w := utf8.DecodeLastRuneInString(s[:i])
	return i - w
}

func isSpaceAt(s string, i int) bool {
	r, _ := decodeRuneAt(s, i)
	return unicode.IsSpace(r)
}

// wordStartAt walks back to the first byte of the whitespace-delimited word containing i.
func wordStartAt(s string, i int) int {
	for i > 0 {
		j := prevRuneStart(s, i)
		if isSpaceAt(s, j) {
			return i
		}
		i = j
	}
	return 0
}

// wordEndAt walks forward to the byte after the whitespace-delimited word containing i-1.
func wordEndAt(s string, i int) int {
	for i < len(s) {
		if isSpaceAt(s, i) {
			return i
		}
		_, w := decodeRuneAt(s, i)
		i += w
	}
	return len(s)
}

// wordBefore is the first byte of the word preceding the one starting at lo, or -1.
func wordBefore(s string, lo int) int {
	i := lo
	for i > 0 {
		j := prevRuneStart(s, i)
		if !isSpaceAt(s, j) {
			break
		}
		i = j
	}
	if i == 0 || i == lo {
		return -1
	}
	return wordStartAt(s, i)
}

// wordAfter is the byte after the word following the one ending at hi, or -1.
func wordAfter(s string, hi int) int {
	i := hi
	for i < len(s) && isSpaceAt(s, i) {
		_, w := decodeRuneAt(s, i)
		i += w
	}
	if i == len(s) || i == hi {
		return -1
	}
	return wordEndAt(s, i)
}
