package libbench

import (
	"math/rand/v2"
	"sort"
	"strings"
	"unicode"
)

// A DENSE LINE is one very long source line, written so that a chunk cut from it carries
// far more TOKENS per byte than prose does (2026-09-04, "the windows on a corpus that
// requires them").
//
// # What it is for, and why the property has to be in the material
//
// `12edd410` gives a chunk several vectors: when the embedder refuses a chunk and its
// refusal states its own limit, storage.embedNarrowed re-embeds the chunk as overlapping
// windows and document.Chunk.Meets scores it by the best of them. Nothing had ever
// exercised that on a real endpoint — measured over `rohrpost/rohrpost-dev`, 1242 of 1242
// chunks carried ONE window — because the condition never arose.
//
// The condition is an endpoint that REFUSES a chunk. It cannot be arranged in the
// configuration: `embedding_input_tokens` is the operator's override of the derived bound,
// and setting it to force a refusal measures a state no deployment is in. So it belongs in the
// corpus, and this is where a corpus's stated properties live.
//
// # Why LENGTH alone does not do it, and what does
//
// A long line does not produce an oversized chunk: chunking.SplitHeadings bounds every
// chunk at the derived `max_bytes` and RuleVersion 3 divides inside a line to keep that
// promise, whose last resort is a rune boundary. So a chunk is never wider than the bound
// by construction, and no amount of line length changes that.
//
// What a long line DOES do is force a run of chunks at the FULL budget with no natural
// break — prose sections are mostly far smaller — and what then decides whether the
// endpoint refuses one is how many TOKENS those bytes are. That was the quantity Shoka
// assumed at `charsPerToken` and never measured, and it is the one a corpus can state:
//
//   - Ordinary English is roughly four bytes to the token, so a full-budget chunk of prose
//     is well inside any plausible context.
//   - A word-piece tokeniser isolates every punctuation character as its own token —
//     that is what its basic tokenisation step does before any sub-word matching — so a
//     run of punctuation is ONE TOKEN PER BYTE, which is the ceiling for any input.
//
// That last line is the argument the whole derivation adopted on 2026-09-05: one token per
// byte is the ceiling for any input, so a bound of N tokens is met by sending N bytes, and
// `charsPerToken` is gone (internal/storage/vectorbuild.go). It has a consequence here that
// is worth stating rather than discovering. Where the bound is a real token limit, a chunk
// cut at it can no longer exceed it however dense the material, so density alone will not
// produce the refusal this generator is for. What is left that can: a rung that OVERSTATES
// the limit (the published-name table, the blind fallback, a truncating backend), a refusal
// about a physical batch rather than a context, and a tokeniser's zero-byte special tokens.
//
// So the line alternates a content word drawn from the document's OWN text with a fixed run
// of punctuation. The punctuation is what makes the chunk dense; the words are what keep it
// retrievable, by BM25 for certain and by the embedder as far as the words carry meaning.
// A chunk of `densePunctuation` runs and 6-byte words is about four fifths of the ceiling,
// which is several times what prose of the same size costs.
//
// **Nothing here is tuned to an endpoint.** No limit is named, none is assumed, and the
// line is not sized against one: it is made as dense as a line carrying words can be, which
// is the most a corpus can do without knowing the number.
//
// # What it is NOT
//
// It is not real writing, and a corpus carrying it is not a substitute for one. A minified
// blob, a base64 payload, a URL and a Markdown table row are the shapes it stands in for —
// all four named in chunking/linesplit.go as ordinary input the splitter must divide — and
// what it shares with them is the absence of spaces, not their content.

// densePunctuation is the run placed between two words. Twenty ASCII punctuation
// characters, each of which a word-piece tokeniser makes a token of on its own.
//
// The set is not measured and nothing was tried: it is punctuation, which is the whole of
// the requirement. Its LENGTH is what sets the density — twenty is what makes a word's
// share of the bytes about a fifth, so the line is mostly token-per-byte and still carries
// a word every twenty-six bytes.
const densePunctuation = `|;,:/-_&<>~^+*=%@!?$`

// denseSectionHeading is the heading the dense line is placed under. It exists so the
// section is a section — a chunk cut from it is a continuation piece, which
// chunking.subSplit prefixes with this heading, which is the case storage.sourceWindow's
// prefix arithmetic is for.
const denseSectionHeading = "## Appendix: recorded payload"

// applyDenseLines gives a share of the corpus one dense line each, and records on every
// document how long the one it got is.
//
// # Balanced within each KIND, not over the corpus
//
// A share drawn over the whole corpus is a share of FILLER in practice — filler is most of
// it — and a corpus whose dense lines are all in documents no question is about cannot
// answer whether a multi-window chunk reaches a ranking. Balancing inside each kind puts
// the same share in the answering documents, the near-misses and the filler, so the
// question can be asked.
func applyDenseLines(docs []GenDocument, spec Spec, r *rand.Rand) {
	if spec.DenseLineFraction <= 0 || spec.DenseLineBytes <= 0 {
		return
	}
	byKind := map[string][]int{}
	var kinds []string
	for i := range docs {
		if _, seen := byKind[docs[i].Kind]; !seen {
			kinds = append(kinds, docs[i].Kind)
		}
		byKind[docs[i].Kind] = append(byKind[docs[i].Kind], i)
	}
	sort.Strings(kinds)
	for _, k := range kinds {
		group := byKind[k]
		n := int(float64(len(group))*spec.DenseLineFraction + 0.5)
		if n == 0 {
			// A kind smaller than one share still carries the condition. A kind
			// present in the corpus and absent from the condition is a hole nobody
			// declared.
			n = 1
		}
		if n > len(group) {
			n = len(group)
		}
		shuffled := append([]int(nil), group...)
		for i := len(shuffled) - 1; i > 0; i-- {
			j := r.IntN(i + 1)
			shuffled[i], shuffled[j] = shuffled[j], shuffled[i]
		}
		for _, idx := range shuffled[:n] {
			line := denseLine(docWords(docs[idx].Lines), spec.DenseLineBytes)
			docs[idx].Lines = append(docs[idx].Lines, "", denseSectionHeading, "", line)
			docs[idx].DenseLineBytes = len(line)
		}
	}
}

// docWords is the document's own content words, in first-appearance order and without
// repetition: what the dense line is written out of, so it carries the document's
// vocabulary rather than a second one.
//
// Words shorter than three bytes are dropped — they are the closed-class words a term
// index does not index — and anything that is not a letter or a digit is a separator,
// which is the same rule a term index applies.
func docWords(lines []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, l := range lines {
		for _, w := range strings.FieldsFunc(l, func(r rune) bool {
			return !unicode.IsLetter(r) && !unicode.IsDigit(r)
		}) {
			w = strings.ToLower(w)
			if len(w) < 3 || seen[w] {
				continue
			}
			seen[w] = true
			out = append(out, w)
		}
	}
	return out
}

// denseLine is the line itself: words and punctuation runs alternating until the line is at
// least `bytes` long, cycling the words when they run out.
//
// It ends on a word rather than on a separator so the last chunk cut from it carries one,
// and it is a pure function of its inputs, so a land rebuilt from its seed is byte-identical.
func denseLine(words []string, bytes int) string {
	if len(words) == 0 {
		// A document with no content words at all: the punctuation alone still poses the
		// condition, and inventing a vocabulary here would be a second word source.
		words = []string{"payload"}
	}
	var b strings.Builder
	b.Grow(bytes + 64)
	for i := 0; b.Len() < bytes; i++ {
		if i > 0 {
			b.WriteString(densePunctuation)
		}
		b.WriteString(words[i%len(words)])
	}
	return b.String()
}
