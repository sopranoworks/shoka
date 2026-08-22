package librarian

import (
	"context"
	"fmt"
	"log/slog"
	"path"
	"slices"
	"sort"
	"strings"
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
)

// Citation is one path found in the answer text, with what checking it established.
type Citation struct {
	Path   string         `json:"path"`
	Status CitationStatus `json:"status"`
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
		if e := strings.ToLower(strings.TrimPrefix(path.Ext(p), ".")); e != "" {
			exts[e] = true
		}
	}
	return exts
}

// pathRune reports whether r can appear inside a path token. Deliberately excludes the
// delimiters every markup style uses — backticks, quotes, parentheses, brackets, angle
// brackets — so the extraction works the same whether a model writes a bare path, a
// markdown link, or a code span. Nothing here keys on one model's formatting.
//
// The Unicode dashes are path runes for the same reason (2026-08-09). A model asked for
// prose types filenames the way prose is typeset, and U+2011 NON-BREAKING HYPHEN in
// particular is what several models emit inside identifiers so they do not break across a
// line. Treating those as DELIMITERS split a cited path into fragments, and a fragment that
// happens to end in a corpus extension resolves nowhere — so the check reported a correct
// citation of a real document as a fabrication. Measured on one run's answers: of 25 paths
// marked "no such document in this project", 25 were documents that run had itself read.
func pathRune(r rune) bool {
	switch {
	case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
		return true
	case r == '/', r == '.', r == '-', r == '_':
		return true
	}
	return unicodeDash(r)
}

// unicodeDash reports whether r is one of the dash characters a model may type where a
// filename has an ASCII hyphen.
func unicodeDash(r rune) bool {
	switch r {
	case '‐', // HYPHEN
		'‑', // NON-BREAKING HYPHEN
		'‒', // FIGURE DASH
		'–', // EN DASH
		'—', // EM DASH
		'―', // HORIZONTAL BAR
		'−': // MINUS SIGN
		return true
	}
	return false
}

// asciiDashes folds the Unicode dashes to the ASCII hyphen a corpus path actually contains.
// It is applied only when deciding WHICH path to look up; the prose keeps what the model
// wrote, so a marked citation is still marked where the reader sees it.
func asciiDashes(s string) string {
	if !strings.ContainsFunc(s, unicodeDash) {
		return s
	}
	return strings.Map(func(r rune) rune {
		if unicodeDash(r) {
			return '-'
		}
		return r
	}, s)
}

// trailingPathPunct reports the characters trimmed from the end of a candidate token —
// sentence punctuation, not part of the name.
func trailingPathPunct(r rune) bool {
	switch r {
	case '.', '-', '_', '/':
		return true
	}
	return unicodeDash(r)
}

// dashCandidates resolves the one genuine ambiguity in treating Unicode dashes as path
// characters: the same character is BOTH the hyphen a model types inside a filename and the
// punctuation English sets between words.
//
// Joining is tried first, because that is the case that was broken — "a‑b‑c.md" is one path.
// A token that does NOT then end in an extension the corpus uses was a dash acting as
// punctuation, so it is split back apart and the pieces are offered instead. That recovers
// the citation from "docs/OPERATIONS.md—the ops doc", which joining alone would swallow
// whole and drop: its extension would be "md—the", which no corpus has.
//
// Tried in this order rather than the reverse because splitting first would break every
// path that legitimately contains one, which is the entire defect being fixed.
func dashCandidates(tokens []string, exts map[string]bool) []string {
	out := make([]string, 0, len(tokens))
	for _, tok := range tokens {
		if hasCorpusExt(tok, exts) || !strings.ContainsFunc(tok, unicodeDash) {
			out = append(out, tok)
			continue
		}
		out = append(out, strings.FieldsFunc(tok, unicodeDash)...)
	}
	return out
}

// hasCorpusExt reports whether a token, read as a path, ends in an extension the corpus uses.
func hasCorpusExt(tok string, exts map[string]bool) bool {
	p := strings.TrimRightFunc(tok, trailingPathPunct)
	ext := strings.ToLower(strings.TrimPrefix(path.Ext(asciiDashes(p)), "."))
	return ext != "" && exts[ext]
}

// citedPath is one distinct document an answer claims to cite: the path to LOOK UP, folded
// to ASCII dashes, and every raw spelling the answer used for it. The two are kept apart
// because the lookup must reach the corpus and the marking must reach the reader — marking
// the folded form would insert a path the answer never contained, and looking up the raw
// form is what produced the defect this exists to fix.
type citedPath struct {
	lookup string
	raws   []string
}

// extractCitedPaths finds the distinct path-like tokens in an answer whose extension the
// corpus uses, in order of first appearance.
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
	for _, tok := range dashCandidates(strings.FieldsFunc(answer,
		func(r rune) bool { return !pathRune(r) }), exts) {
		// Judged on the RAW token, before any trimming: a traversal or an absolute path
		// cannot resolve in a corpus, and trimming first would quietly turn `../other/x.md`
		// into a DIFFERENT path and then check that one instead.
		if strings.Contains(tok, "..") || strings.HasPrefix(tok, "/") || strings.Contains(tok, "//") {
			continue
		}
		// Only TRAILING punctuation is trimmed. A leading dot is part of the name —
		// `.github/workflows/ci.yml` is a real path, and trimming it would check
		// `github/workflows/ci.yml`, which is not the path that was cited.
		raw := strings.TrimRightFunc(tok, trailingPathPunct)
		if raw == "" {
			continue
		}
		p := asciiDashes(raw)
		ext := strings.ToLower(strings.TrimPrefix(path.Ext(p), "."))
		if ext == "" || !exts[ext] {
			continue
		}
		// A bare extension ("md") or a token that is only an extension is not a path.
		if len(p) <= len(ext)+1 {
			continue
		}
		// Distinct DOCUMENTS, not distinct spellings: a path written once plainly and once
		// with typographic dashes is one citation, and both spellings must be markable.
		if i, ok := at[p]; ok {
			if !slices.Contains(out[i].raws, raw) {
				out[i].raws = append(out[i].raws, raw)
			}
			continue
		}
		at[p] = len(out)
		out = append(out, citedPath{lookup: p, raws: []string{raw}})
	}
	return out
}

// verifyCitations checks every path an answer cites and marks the ones the corpus does not
// contain. It returns the marked answer and the per-path verdicts.
//
// Existence is decided by ASKING THE CORPUS, through the same guard the tools use, so a
// path the librarian would have been refused is not reported as a document it could have
// cited. One line is requested rather than the file, because the question is whether the
// document resolves, not what it says.
//
// admitted is the set of paths this answer's transcript actually holds. It comes from the
// loop's own call trace, so "admitted" is a fact about the run rather than a claim.
func verifyCitations(ctx context.Context, c Corpus, g *Guard, answer string, admitted []string, log *slog.Logger) (string, []Citation) {
	if strings.TrimSpace(answer) == "" || c == nil {
		return answer, nil
	}
	adm := map[string]bool{}
	for _, p := range admitted {
		adm[p] = true
	}
	cited := extractCitedPaths(answer, citationExtensions(admitted))
	if len(cited) == 0 {
		return answer, nil
	}
	if len(cited) > maxCheckedCitations {
		log.Warn("librarian: answer cites more paths than are checked; the remainder are NOT verified",
			slog.Int("cited", len(cited)), slog.Int("checked", maxCheckedCitations))
		cited = cited[:maxCheckedCitations]
	}

	cites := make([]Citation, 0, len(cited))
	marked := answer
	for _, cp := range cited {
		p := cp.lookup
		st := CitationAbsent
		switch {
		case adm[p]:
			st = CitationAdmitted
		default:
			if _, _, err := g.Resolve(p, false); err == nil {
				if _, rerr := c.Read(ctx, p, 0, 1); rerr == nil {
					st = CitationPresent
				}
			}
		}
		cites = append(cites, Citation{Path: p, Status: st})
		if st == CitationAbsent {
			// Marked at every spelling the answer used, because the reader has to see the
			// marker beside the path they are reading.
			for _, raw := range cp.raws {
				marked = markCitation(marked, raw)
			}
		}
	}

	var absent, unread []string
	for _, ct := range cites {
		switch ct.Status {
		case CitationAbsent:
			absent = append(absent, ct.Path)
		case CitationPresent:
			unread = append(unread, ct.Path)
		}
	}
	if len(absent) > 0 {
		sort.Strings(absent)
		// WARN, not Debug: the answer went out with a fabricated citation in it, and the
		// marking is invisible to anything that only reads `sources`.
		log.Warn("librarian: the answer cited paths that are not in this project",
			slog.String("paths", strings.Join(absent, " ")),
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

// markCitation appends the marker to each occurrence of p that is not already marked.
//
// Occurrences are matched on a path BOUNDARY so a citation of `a/b.md` does not also mark
// the inside of `x/a/b.md`, and so the same path cited three times is marked three times
// rather than once.
func markCitation(s, p string) string {
	var b strings.Builder
	rest := s
	for {
		i := strings.Index(rest, p)
		if i < 0 {
			b.WriteString(rest)
			return b.String()
		}
		end := i + len(p)
		// Left boundary: the character before must not be a path character, or this is a
		// suffix of a longer path. Right boundary likewise, except that a following
		// marker means it is already marked.
		leftOK := i == 0 || !pathRune(rune(rest[i-1]))
		rightOK := end == len(rest) || !pathRune(rune(rest[end]))
		b.WriteString(rest[:end])
		if leftOK && rightOK && !strings.HasPrefix(rest[end:], citationMarker) {
			b.WriteString(citationMarker)
		}
		rest = rest[end:]
	}
}

// readPaths returns the distinct documents a run actually admitted, in first-read order.
// It is the same derivation the MCP tool uses for `sources`, kept here so the citation
// check and the reported sources can never disagree about what was read.
func readPaths(calls []ToolCall) []string {
	var out []string
	seen := map[string]bool{}
	for _, c := range calls {
		if c.Tool == "read" && !c.Refused && c.Path != "" && !seen[c.Path] {
			seen[c.Path] = true
			out = append(out, c.Path)
		}
	}
	return out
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
