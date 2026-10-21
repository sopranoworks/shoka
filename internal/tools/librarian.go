package tools

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/sopranoworks/shoka/internal/librariansrc"
	"github.com/sopranoworks/shoka/internal/storage"
	"github.com/sopranoworks/shoka/internal/utils"
	"github.com/sopranoworks/shoka/pkg/librarian"
	"github.com/sopranoworks/shoka/pkg/librarian/llm"
	"github.com/sopranoworks/shoka/pkg/search"
)

// librarianIgnore is the visible-surface ignore set the librarian is given for a
// Shoka project, on top of the guard's always-on ".git/". It hides Shoka's own
// dotfiles (e.g. ".shoka.disposable") so the librarian's view matches Shoka's
// intent. (The guard enforces root-confinement + symlink-skip regardless.)
var librarianIgnore = []string{".shoka*"}

type AskTheLibrarianInput struct {
	Namespace   string `json:"namespace,omitempty" jsonschema:"optional, the namespace for the project (defaults to 'default')"`
	ProjectName string `json:"project_name" jsonschema:"required, the name of the project to consult"`
	Question    string `json:"question" jsonschema:"required, the natural-language question to answer from the project's documents"`
	ScopeHint   string `json:"scope_hint,omitempty" jsonschema:"optional, a sub-path or topic to focus the search on"`
	// Band is the caller's choice of how wide the librarian gathers before its judge
	// orders and its model reads — see the clause named below, and
	// storage.SearchFilesForAnswer for why this tool is the one that carries it.
	Band string `json:"band,omitempty" jsonschema:"optional, one of 'strong', 'normal' (default) or 'loose': how far from the question a document may sit and still be gathered for the answer. 'strong' narrows the material the librarian reads; 'loose' lets it consider every document the index holds, bounded by the ranking's own seats; anything else is an error"`
}

// AskTheLibrarianSource is one document the librarian read into this answer.
//
// It is an ALIAS for librarian.Document, and the alias is the point — the same one
// storage.SearchMatch makes on the row side. This layer used to declare its own struct and
// fill it field by field from the librarian's call trace, which is a second derivation of
// where an answer came from and a second thing to drift; there is one object now and it is
// passed. An alias is the same type, not a conversion, so the compiler stops a divergence
// rather than a test catching one. The wire shape is unchanged (2026-08-26).
type AskTheLibrarianSource = librarian.Document

// AskTheLibrarianCitation is one path the answer text cites, plus what checking it
// against the project established. See AskTheLibrarianOutput.Citations.
//
// An ALIAS for librarian.Citation, for the same reason and on the same terms: the verdict
// is reached where the corpus and the transcript are, and this layer carries it rather than
// re-typing it. `status` is one of admitted | present_not_read | absent | ambiguous |
// unresolved. Each is a FACT about the name; none is a verdict about the answer.
type AskTheLibrarianCitation = librarian.Citation

// kindEmptyAnswer marks the one AskTheLibrarianOutput.Kind value that is not a
// backend-health classification: the backend answered, but with nothing usable.
// Deliberately outside llm.HealthKind so it can never reach the health card.
const kindEmptyAnswer = "empty_answer"

type AskTheLibrarianOutput struct {
	// Answer is the librarian's synthesized answer. The corpus itself is never
	// returned — the internal LLM reads it and only the answer comes back, so the
	// calling agent's context is not filled (B-73).
	Answer string `json:"answer"`

	// Sources are the documents the librarian ACTUALLY READ, as the librarian's own
	// provenance object recorded them while it served them. Every entry is true by
	// construction — the loop opened the file — so this list never needs checking and
	// never carries an unverified path. Distinct: a document read twice is one source,
	// which is the object's rule and no longer this layer's opinion.
	Sources []AskTheLibrarianSource `json:"sources,omitempty"`

	// References is the reference list the machine writes from the markers the answer
	// contains (2026-10-21): the librarian hands every document it shows the answering model a
	// marker of the form `[[ref:N]]`, the answer cites by marker, and each entry is
	// `{marker, path, status}` in order of first appearance, with status `read` (the
	// document's text was put in front of the model), `listed` (only its name was) or `false`
	// (the run never handed that marker out; no path). The answer text is returned as written;
	// the list is beside it.
	References []librarian.Reference `json:"references,omitempty"`
	// Uncited is true when the answer contains no marker. It is not a false citation, and it
	// is not an all-clear.
	Uncited bool `json:"uncited,omitempty"`

	// Citations are the paths written into the ANSWER TEXT, each with the result of
	// checking it against this project (2026-08-07). It is a different claim from
	// Sources and is kept in a separate field for that reason: a measured 4 of 49
	// cited paths named documents that do not exist, and a list that silently mixed
	// those with the read trace would make an unverifiable path look verified.
	//
	// Status is one of:
	//   admitted         — the document was read into this answer's transcript
	//   present_not_read — the document is in the project, but was not read here
	//   absent           — no such document in the project
	//   ambiguous        — the name stands at no path, and several documents of the
	//                      project end with it (Candidates lists them; the ones the
	//                      run read, when it read more than one)
	//   unresolved       — the name stands at no path and the corpus could
	//                      not answer in full which documents it identifies, so the
	//                      name is not judged
	//
	// A name that stands at no path and ends exactly one document of the project is
	// that document: Path is its path, Cited is what the answer wrote, and Status is
	// admitted if the run read it and present_not_read if not.
	//
	// They are facts the machine establishes cheaply for each name: whether a document stands
	// there, which one, and whether the run read it. Whether the answer offers a name as a
	// source is not decided here; the decision model reads it from the answer and these facts,
	// and its reading is Evaluation. The answer text is returned exactly as the model wrote
	// it (2026-10-20).
	//
	// Empty when the answer cites nothing, or when nothing was read and so the corpus
	// has taught no extension to recognise a citation by. Empty therefore means "no
	// claim", never "all clear".
	Citations []AskTheLibrarianCitation `json:"citations,omitempty"`

	// Evaluation is the decision model's reading of the answer, made last and returned with
	// it (2026-10-20): one question for each name the answer writes, with three options - the
	// name refers to a file of the project, to a file outside it that the material the answer
	// read mentions, or to a file that is nowhere. `names` holds each name's higher option and
	// its three probabilities; `option` is `names_missing_file` when some name's higher option
	// is the third and `names_only_existing_files` when none is. No threshold is applied: the
	// client reads the probabilities and decides. The answer is returned at once and is never
	// held or rewritten for it.
	//
	// Absent when none was made, and EvaluationAbsent says why.
	Evaluation *librarian.Evaluation `json:"evaluation,omitempty"`
	// EvaluationAbsent is why Evaluation is absent: `not_configured` (no decision model is
	// installed) or `failed` (the request did not return a usable reading). Omitted when
	// there is an Evaluation.
	EvaluationAbsent string `json:"evaluation_absent,omitempty"`

	// Curated failure classification (2026-07-30). When the backend fails at call
	// time these carry the SAME taxonomy the startup health-check uses, so a
	// calling agent can branch — retry, fall back to search_files, or abort —
	// instead of parsing an opaque error string. Empty on success.
	//
	// One value is NOT from the health taxonomy: "empty_answer" (2026-07-31), for a
	// backend that answered successfully but produced nothing to say. It is kept in
	// this field because the field's purpose is to let an agent branch, and this is
	// a distinct branch — but it must never be fed to the health card, since the
	// backend is healthy in that case.
	//
	// One value IS from the taxonomy and is still not a verdict about the backend:
	// "cancelled" (2026-08-21), for a call whose own CALLER gave up. It is
	// non-retryable — the caller that stopped is the one being advised — and it is
	// withheld from the health card by the same rule, for the same reason. See
	// pkg/librarian/llm/health.go (`HealthCancelled`).
	Kind      string `json:"kind,omitempty"`      // ready|model_not_found|auth_failed|unreachable|misconfigured|cancelled|empty_answer
	Detail    string `json:"detail,omitempty"`    // short, secret-free explanation (never the API key)
	Retryable bool   `json:"retryable,omitempty"` // true only for a transient (unreachable) failure

	// SearchedAndNotFound reports that the librarian searched and did not find
	// material answering the question, and Answer is the statement of what it
	// searched rather than a synthesis (2026-08-05).
	//
	// It is deliberately NOT a Kind and NOT an IsError result. `empty_answer` means
	// the backend produced nothing to say and something went wrong; this means the
	// loop worked, looked, and has an honest report — a successful outcome of a
	// different kind. Surfacing it as a failure would tell a calling agent to retry
	// or fall back, which is exactly the wasted work this exists to stop.
	//
	// It is a separate field rather than something to infer from the answer text so
	// an agent can branch without parsing prose.
	SearchedAndNotFound bool `json:"searched_and_not_found,omitempty"`

	// Unindexed is how many of the project's documents the SEMANTIC INDEX did not hold
	// when this answer was synthesised — the corpus behind the answer was short by this
	// many, as of the index build that last finished. It is the same fact `search_files`
	// reports (docs/contracts/mcp-v1.md, clause-search-unindexed), carried the last
	// boundary out: through the adapter, the loop and librarian.Trace.Unindexed.
	//
	// **A reader of this tool is owed it more than a reader of `search_files` is, and
	// that is the argument for the field.** The whole point of this tool is that the
	// corpus never comes back — the internal model reads it and only prose returns — so
	// a caller cannot notice a missing document the way a caller looking at rows can.
	// The absence is invisible to them by design, and nothing but this could tell them.
	//
	// It is a STRUCTURED field and not a sentence appended to the answer, for the reason
	// SearchedAndNotFound is one: an agent branches on it without parsing prose. And
	// there is a second reason here — Answer is the model's own text, and Shoka adding a
	// sentence to it would make this server a co-author of an answer it did not write,
	// under every consumer that reads, grades or cites that text.
	//
	// Omitted when zero, and zero says NOTHING: the index holds every document, or no
	// sweep pass has concluded, or the deployment has no semantic half at all. A caller
	// reading it absent is not being told the index is whole.
	Unindexed int `json:"unindexed,omitempty"`
}

// CallHealthReporter receives the classification of a REAL call's outcome so the
// status snapshot can reflect reality without any polling — the evidence is a
// side effect of traffic that was happening anyway. Implementations must be safe
// for concurrent use and must debounce, so a burst of failing calls cannot thrash
// the snapshot. May be nil (no reporting).
type CallHealthReporter interface {
	ReportCallHealth(res llm.HealthResult)
}

// retryableKind reports whether an agent should consider retrying. Only an
// unreachable backend is transient; a wrong model, a bad key or a malformed
// request will fail identically on every retry, so those are reported as
// non-retryable and the agent should fall back or abort instead of spinning.
//
// A cancellation is not retryable, and that is a statement about WHO is being
// advised rather than about whether the work could succeed: the caller chose to
// stop, and telling it to try again answers a question it did not ask, on evidence
// nothing gathered.
func retryableKind(k llm.HealthKind) bool { return k == llm.HealthUnreachable }

// AskTheLibrarianHandler answers a natural-language question over a Shoka project
// using an internal, constraint-bearing LLM (B-73). The internal librarian reads
// the project through read-only, root-confined, ignore-filtered, symlink-skipping
// tools (enforced in Go, not the prompt); only the answer is returned. The outer
// call rides AuthzMiddleware, so the caller still needs the namespace/project
// scope; the inner tools are in-process Go, not separately MCP-exposed.
func AskTheLibrarianHandler(s *storage.FSGitStorage, lib *librarian.Librarian, health CallHealthReporter) func(context.Context, *mcp.CallToolRequest, AskTheLibrarianInput) (*mcp.CallToolResult, AskTheLibrarianOutput, error) {
	return func(ctx context.Context, _ *mcp.CallToolRequest, input AskTheLibrarianInput) (*mcp.CallToolResult, AskTheLibrarianOutput, error) {
		errResult := func(msg string) (*mcp.CallToolResult, AskTheLibrarianOutput, error) {
			return &mcp.CallToolResult{
				Content: []mcp.Content{&mcp.TextContent{Text: msg}},
				IsError: true,
			}, AskTheLibrarianOutput{}, nil
		}
		// backendErrResult curates a BACKEND failure: the same HealthKind taxonomy
		// the startup probe uses, derived from the error that already happened (the
		// librarian's loop wraps the SDK error with %w, so errors.As reaches it) —
		// no extra probe call is made to classify it. IsError stays true for
		// compatibility; the structured fields let an agent decide what to do.
		backendErrResult := func(err error) (*mcp.CallToolResult, AskTheLibrarianOutput, error) {
			res := llm.ClassifyError(err)
			// A result that is not a verdict about the backend never reaches the health
			// card. The one such result is a caller's own cancellation: the party that
			// stopped is this call's caller, and nothing was learned about the endpoint,
			// so recording it would mark a backend unwell on no evidence. See
			// pkg/librarian/llm/health.go (`HealthCancelled`, `IsBackendVerdict`).
			if health != nil && res.IsBackendVerdict() {
				health.ReportCallHealth(res)
			}
			// A runtime backend failure was previously logged NOWHERE — only the
			// calling agent ever saw it. Log it so an operator's existing pipeline
			// can alert without opening the Web UI.
			if lg := s.Logger(); lg != nil {
				lg.Error("ask_the_librarian: backend call failed",
					"kind", string(res.Kind), "detail", res.Detail,
					"namespace", input.Namespace, "project", input.ProjectName)
			}
			return &mcp.CallToolResult{
					Content: []mcp.Content{&mcp.TextContent{Text: fmt.Sprintf("librarian failed: %s: %s", res.Kind, res.Detail)}},
					IsError: true,
				}, AskTheLibrarianOutput{
					Kind:      string(res.Kind),
					Detail:    res.Detail,
					Retryable: retryableKind(res.Kind),
				}, nil
		}

		if input.ProjectName == "" || strings.TrimSpace(input.Question) == "" {
			return errResult("project_name and question are required")
		}
		if input.Namespace == "" {
			input.Namespace = "default"
		}
		if !utils.IsValidName(input.Namespace) || !utils.IsValidName(input.ProjectName) {
			return errResult("invalid namespace or project_name: only alphanumeric, hyphen, and underscore are allowed")
		}

		root, err := s.ProjectPath(input.Namespace, input.ProjectName)
		if err != nil {
			return errResult(fmt.Sprintf("invalid project: %v", err))
		}

		// The band, read before anything is asked of the corpus: a value that is none of
		// the three is a malformed request and is refused HERE, at the door, rather than
		// deep in a search whose error would reach the caller dressed as a librarian
		// failure. Empty is BandNormal, which is what a request that names no band gets
		// (docs/contracts/mcp-v1.md#clause-ask-band).
		band, err := search.ParseBand(input.Band)
		if err != nil {
			return errResult(fmt.Sprintf("invalid band: %v", err))
		}

		question := input.Question
		if h := strings.TrimSpace(input.ScopeHint); h != "" {
			question = fmt.Sprintf("Focus on: %s\n\n%s", h, question)
		}

		corpus := librariansrc.NewCorpus(s, input.Namespace, input.ProjectName).
			WithLogger(s.Logger()).
			WithBand(band)
		if s.VectorConfigured() {
			corpus.WithVectorSearch(s)
		}
		res, err := lib.Ask(ctx, librarian.Request{
			Question:       question,
			Root:           root,
			IgnorePatterns: librarianIgnore,
			Corpus:         corpus,
		})
		// The files the librarian actually read are the provenance object's, and this
		// layer READS it (2026-08-26). It used to walk Result.Calls and build its own
		// list — one of four places that did, and the four disagreed about whether a
		// document read twice is one source or two. The object answers that once, where
		// the serving happens, and it is still available on an empty synthesis for the
		// reason this list was always built early: retrieval succeeded and only the
		// answer is missing, so the caller is told what WAS read rather than handed a
		// bare failure.
		//
		// The citation verdicts travel verbatim for the same reason: the librarian is
		// the only layer that knows what was admitted and can ask the corpus.

		// An empty synthesis is NOT a backend failure: the backend answered, it just
		// answered with nothing. Classifying it through llm.ClassifyError would
		// mislabel a healthy backend as broken and would poison the health card, so
		// it gets its own branch ahead of that one.
		if errors.Is(err, librarian.ErrEmptySynthesis) {
			if health != nil {
				health.ReportCallHealth(llm.HealthResult{Kind: llm.HealthReady})
			}
			if lg := s.Logger(); lg != nil {
				lg.Error("ask_the_librarian: synthesis produced an empty answer",
					"namespace", input.Namespace, "project", input.ProjectName,
					"steps", res.Trace.Steps,
					"budget_exhausted", res.Trace.BudgetExhausted,
					"forced_final", res.Trace.ForcedFinal,
					"max_context_chars", res.Trace.MaxContextChars,
					"sources", len(res.Provenance.Documents()))
			}
			return &mcp.CallToolResult{
					Content: []mcp.Content{&mcp.TextContent{Text: "librarian failed: empty_answer: " +
						"the corpus was read but the model returned no answer; try a narrower question " +
						"or fewer documents"}},
					IsError: true,
				}, AskTheLibrarianOutput{
					Sources:   res.Provenance.Documents(),
					Kind:      kindEmptyAnswer,
					Detail:    "the corpus was read but the model returned no answer",
					Retryable: true,
				}, nil
		}
		if err != nil {
			return backendErrResult(err)
		}
		// A successful call is equally good evidence that the backend is healthy —
		// report it so the status card recovers on its own once calls work again,
		// still without any polling.
		if health != nil {
			health.ReportCallHealth(llm.HealthResult{Kind: llm.HealthReady})
		}

		if res.Trace.SearchExhausted {
			if lg := s.Logger(); lg != nil {
				lg.Info("ask_the_librarian: searched and did not find",
					"namespace", input.Namespace, "project", input.ProjectName,
					"steps", res.Trace.Steps,
					"tool_calls", len(res.Calls),
					// What the searching ran over. This is not weakened by a short index
					// — it says retrieval returned nothing to answer from, which is a
					// fact about what came back — but an operator reading "did not find"
					// over a short project wants to know it was short.
					"unindexed", res.Trace.Unindexed,
					"sources", len(res.Provenance.Documents()))
			}
		}
		return nil, AskTheLibrarianOutput{
			Answer:              res.Answer,
			Sources:             res.Provenance.Documents(),
			References:          res.References,
			Uncited:             res.Uncited,
			Citations:           res.Citations,
			Evaluation:          res.Evaluation,
			EvaluationAbsent:    res.EvaluationAbsent,
			SearchedAndNotFound: res.Trace.SearchExhausted,
			Unindexed:           res.Trace.Unindexed,
		}, nil
	}
}
