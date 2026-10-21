package libbench

// The stand-in backend: a deterministic llm.Client that READS what a search served
// and answers out of it (the 2026-08-26 directive "ask_the_librarian answers, end to
// end, here", §1 and §3).
//
// # Why it lives here and not in a test file
//
// It was written inside internal/librariansrc's test package on 2026-08-26, where it
// drove four moved gates. It is now needed in three more places — the MCP surface in
// tests/, the loop's own wiring assertions in pkg/librarian, and the synthesis gates
// beside the first four — and a stand-in copied into each of them is four backends
// that can disagree about what "answers out of what it read" means. It is the
// importable one, on the same terms HashEmbedder is: one declaration, so a change to
// what the stand-in does changes every gate that rests on it at once.
//
// # Why it reads rather than recites
//
// pkg/librarian's own scriptedClient replays a fixed list of replies. That is the
// right shape for testing the loop's dispatch, and the wrong one for a quality gate:
// a reply written into the test names the document it cites, so an assertion that the
// needle was cited would be an assertion about the test file. This one does not know
// the corpus. It issues the caller's question, parses what came back, and writes its
// answer out of that — so if retrieval does not serve the needle, the answer does not
// mention it and the gate goes red for the reason it exists to catch.
//
// # Why it reproduces the bodies verbatim
//
// Because the provenance object decides whether a cited path was CARRIED out of a
// document the run read or offered as a source in the answer's own voice, and that
// distinction is one of the things under test. `mmlu-recall`'s needle names README.md,
// no corpus built here holds a README.md, and an answer quoting the needle accurately
// must not be marked as having invented it. Reproducing the served text is how an
// answer legitimately comes to contain that name — the same way a real answer does.
//
// # It is not a model and does not stand for one
//
// It chooses nothing, weighs nothing and writes nothing of its own. Everything in its
// answer is either a path the search returned or a byte a served document contained.
// Where a gate needs an answer to do something a model does — decline a decoy, leak a
// control token, credit nothing — the gate says so in a field here, and what it is
// then testing is the ARITHMETIC that reads such an answer, never the judgement that
// produced one.
//
// # Determinism
//
// It holds no clock, no randomness and no state beyond the turn counter, and the loop
// drives it in one order. Two runs over the same corpus produce the same search, the
// same served set and the same answer, byte for byte.

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"sync"

	"github.com/sopranoworks/shoka/pkg/librarian"
	"github.com/sopranoworks/shoka/pkg/librarian/llm"
)

// ServedDoc is one document a search put in front of the stand-in, and the text it put
// there.
//
// Marker is the marker the run handed out for it, as the section's header carries it
// (pkg/librarian/references.go); empty when the header carried none.
type ServedDoc struct{ Path, Body, Marker string }

// ServedReader is the stand-in backend. Zero value is usable; the fields below are the
// only things a caller varies.
type ServedReader struct {
	// Query is the one search this backend issues. A gate passes the case's own
	// question, which is the query a caller cannot be accused of having tuned.
	Query string
	// Limit is that search's limit. Zero leaves the tool's own default.
	Limit int

	// Searches is how many searches this backend issues before it answers. Zero means
	// one, which is what every gate that has something to read wants.
	//
	// More than one exists for the search-exhaustion path: the loop stops and answers
	// not-found on the SECOND CONSECUTIVE uncovered search (loop.go, sx.exhausted),
	// because that is the step at which the evidence is complete. A backend that
	// searches once can never reach it, so a gate over an unanswerable question sets
	// this to two and the loop's own not-found answer is what the caller receives —
	// which is the point: the answer on that path is not written by a backend at all.
	Searches int

	// Invent, when set, makes this backend cite a marker the run never handed out: one past the
	// highest the search result it read carries. The reference list must say it is false.
	Invent bool

	// Mute drops the source lines, so the answer reproduces what it read and credits
	// nothing. It is how "an answer that cites nothing" is demonstrated.
	Mute bool

	// Skip lists path substrings this backend declines to answer from: a served
	// document whose path contains one of them is neither credited nor reproduced.
	//
	// It exists for `decoy_absent` (mmlu-confusion), whose rubric asks that an answer
	// NOT carry a decoy document's words. A reader-shaped stand-in fails that by
	// construction the moment the decoy is served — which was read on 2026-08-26 as
	// "the element cannot move". It is a statement about one stand-in: what the
	// element's arithmetic asserts is that an answer carrying the decoy's words fails
	// and one that does not carry them passes, and BOTH of those answers can be
	// produced here. What stays with the live gate is the judgement — whether a model
	// asked this question declines the decoy on its own.
	Skip []string

	// Preamble and Trailer are raw text emitted verbatim before and after the answer.
	// They are how a gate hands the loop an answer whose RAW form carries something the
	// caller must never see — a chat-template control token — so that the stripping can
	// be observed doing its work rather than assumed.
	//
	// A caller choosing what to put here has to know what the strip passes DO. Pattern 1
	// (`angle-channel`, loop.go) removes a `<|channel|>analysis` marker AND EVERYTHING
	// AFTER IT, because in harmony that marker opens a segment the caller is not meant
	// to see. So a Preamble of `<|channel|>analysis<|message|>` correctly deletes the
	// whole answer, and a gate built on it would be asserting that the answer survived
	// something that is supposed to consume it. A standalone control token — the trailing
	// `<|end|>` the sweep exists for — is the form where the tokens go and the answer
	// stays.
	Preamble string
	Trailer  string

	mu            sync.Mutex
	highestMarker int
	turns         int
	served        []ServedDoc
	answer        string
}

// CreateMessage is llm.Client: turn one searches, turn two answers out of what came
// back.
func (r *ServedReader) CreateMessage(_ context.Context, p llm.CreateMessageParams) (llm.Message, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.turns++
	searches := r.Searches
	if searches < 1 {
		searches = 1
	}
	if r.turns <= searches {
		args := map[string]any{"query": r.Query}
		if r.Limit > 0 {
			args["limit"] = r.Limit
		}
		in, err := json.Marshal(args)
		if err != nil {
			return llm.Message{}, err
		}
		return llm.Message{Role: llm.RoleAssistant, Content: []llm.Block{
			{Type: llm.BlockToolUse, ID: "search-1", Name: "search", Input: in},
		}}, nil
	}
	last := LastToolResult(p.Messages)
	r.served = ParseServedSections(last)
	r.highestMarker = 0
	for _, msg := range p.Messages {
		for _, blk := range msg.Content {
			if blk.Type != llm.BlockToolResult {
				continue
			}
			for _, m := range markerAnywhere.FindAllStringSubmatch(blk.Content, -1) {
				if n, err := strconv.Atoi(m[1]); err == nil && n > r.highestMarker {
					r.highestMarker = n
				}
			}
		}
	}
	r.answer = r.compose()
	return llm.Message{Role: llm.RoleAssistant, Content: []llm.Block{
		{Type: llm.BlockText, Text: r.answer},
	}}, nil
}

// Served is what the search put in front of this backend, in the order it did.
func (r *ServedReader) Served() []ServedDoc {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]ServedDoc(nil), r.served...)
}

// ServedPaths is Served's paths, for a log line and a comparison.
func (r *ServedReader) ServedPaths() []string {
	var out []string
	for _, d := range r.Served() {
		out = append(out, d.Path)
	}
	return out
}

// Answered is the text this backend composed, whether or not it was emitted.
func (r *ServedReader) Answered() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.answer
}

// skipped reports whether a served path is one this backend declines to answer from.
func (r *ServedReader) skipped(path string) bool {
	for _, s := range r.Skip {
		if s != "" && strings.Contains(path, s) {
			return true
		}
	}
	return false
}

// compose writes the answer: each served document credited by its marker, then reproduced.
// The path is not written as a citation; the marker is the citation.
func (r *ServedReader) compose() string {
	var b strings.Builder
	b.WriteString(r.Preamble)
	b.WriteString("Answering from the documents this search served.\n\n")
	for _, d := range r.served {
		if r.skipped(d.Path) {
			continue
		}
		if !r.Mute {
			fmt.Fprintf(&b, "Source: %s\n\n", d.Marker)
		}
		b.WriteString(strings.TrimRight(d.Body, "\n"))
		b.WriteString("\n\n")
	}
	if r.Invent {
		fmt.Fprintf(&b, "Further detail is recorded at %s.\n", librarian.MarkerOf(r.highestMarker+1))
	}
	b.WriteString(r.Trailer)
	return b.String()
}

// LastToolResult returns the content of the last tool_result block in a transcript.
func LastToolResult(msgs []llm.Message) string {
	for i := len(msgs) - 1; i >= 0; i-- {
		for j := len(msgs[i].Content) - 1; j >= 0; j-- {
			if b := msgs[i].Content[j]; b.Type == llm.BlockToolResult {
				return b.Content
			}
		}
	}
	return ""
}

// sectionHeader matches the search tool's auto-read section header, which is
// "=== <path> <marker> ===" with an optional bracketed annotation before the closing fence
// (pkg/librarian/tools.go, dateStatusMeta). The marker is the form pkg/librarian defines
// (references.go) and is optional here only for a header built where no run keeps a table.
// markerAnywhere finds every marker in a tool result, in a header, in the "Other results"
// lines or in a listing: the highest number says where "never handed out" begins.
var markerAnywhere = regexp.MustCompile(`\[\[ref:([1-9][0-9]*)\]\]`)

var sectionHeader = regexp.MustCompile(`(?m)^=== (\S+?)(?: (\[\[ref:[1-9][0-9]*\]\]))?(?: \[[^\]]*\])? ===$`)

// ParseServedSections splits a search tool result into the documents it served whole.
//
// The path-only "Other results:" tail is deliberately NOT parsed. Those documents were
// ranked and named but not put in front of anybody, and an answer that cited one would
// be citing a document it never read — which the citation check has its own verdict for
// (present_not_read) and which is not what these gates are about.
func ParseServedSections(res string) []ServedDoc {
	locs := sectionHeader.FindAllStringSubmatchIndex(res, -1)
	var out []ServedDoc
	for i, loc := range locs {
		end := len(res)
		if i+1 < len(locs) {
			end = locs[i+1][0]
		}
		body := res[loc[1]:end]
		if cut := strings.Index(body, "\nOther results:\n"); cut >= 0 {
			body = body[:cut]
		}
		d := ServedDoc{
			Path: res[loc[2]:loc[3]],
			Body: strings.Trim(body, "\n"),
		}
		if loc[4] >= 0 {
			d.Marker = res[loc[4]:loc[5]]
		}
		out = append(out, d)
	}
	return out
}

// StandInOf is the StandIn a gate runs a trial with: this backend for the chat half and
// the feature-hashed embedder for the vector half. One declaration, so a gate cannot
// accidentally supply one and leave the other to be built from a config.
func StandInOf(r *ServedReader) StandIn {
	return StandIn{Client: r, Embedder: HashEmbedder{}}
}
