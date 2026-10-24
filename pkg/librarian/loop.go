package librarian

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/sopranoworks/shoka/pkg/librarian/llm"
)

// ToolCall records one tool invocation the loop dispatched, for the trace the
// caller (and the structural tests) inspect.
type ToolCall struct {
	Tool    string // "read" / "list" / an unknown name the model attempted
	Path    string // the path/dir argument the call targeted
	Refused bool   // the guard (or an error) rejected the call
	Detail  string // error detail when Refused
}

// loopTrace records structural facts about a runLoop execution so the caller can
// surface them on Result.Trace. These are the SAME facts the loop already emits as
// debug logs; the struct exposes them without callers scraping slog. It carries no
// StripPatterns — that is computed in Ask, after the loop returns.
type loopTrace struct {
	Steps           int  // main-loop model round-trips taken (excludes force-final)
	BudgetExhausted bool // the step budget ran out before the model gave a final answer
	ForcedFinal     bool // forceFinalAnswer was invoked (empty mid-loop or exhaustion)
	MaxContextChars int  // peak approximate accumulated context size, in chars

	// SearchExhausted reports that the loop stopped because retrieval converged with
	// nothing admitted (see notfound.go). It is NOT a failure: the answer is
	// the honest statement of what was searched and not found. It rides here rather
	// than being folded into Strategy because Strategy names which ADMISSION layer a
	// query needed, and this is a statement about retrieval, not about admission.
	SearchExhausted bool

	// RetrievalConverged reports that the loop stopped because further searching had
	// stopped surfacing new documents (see served.go). Unlike SearchExhausted this is
	// not a not-found outcome: the material IS held, and the loop synthesises from it
	// instead of spending its remaining steps re-retrieving it.
	RetrievalConverged bool

	// Unindexed is how many of the project's documents the MEANING half of this
	// attempt's searches did not hold — the LARGEST any one of them reported.
	//
	// The largest, and not the last, because the claim being made is about THIS ANSWER:
	// the answer rests on every search behind it, so a search that ran over a short
	// corpus is part of what produced it even if a later one ran over a whole index (a
	// sweep can conclude between two searches of one question). Reporting the last
	// would understate what the answer was built from, which is the one direction this
	// number must not be wrong in.
	//
	// Zero says nothing — see librarian.IndexShortfall.
	Unindexed int

	// What the transcript actually holds, and what it was spared. DistinctDocs is the
	// number of documents admitted at least once; RedundantAdmissions is how many
	// admissions were suppressed as already-held. The pair is what makes the refusal's
	// document count auditable — a count far above DistinctDocs means the budget went
	// on duplicates.
	DistinctDocs        int
	Searches            int
	RedundantAdmissions int
	SuppressedChars     int

	// NoRetrieval reports that the loop issued no search at all, so the answer — if
	// any — was synthesised from nothing the corpus supplied. See Trace.NoRetrieval.
	NoRetrieval bool

	// Context-budget facts (2026-07-31). Strategy is `direct` on the overwhelming
	// majority of queries, and that is also the metric proving the direct path
	// still costs what it always did.
	Budget          Budget   // the derived bound, including where the window came from
	AdmittedChars   int      // the budget's own count: retrieved material PLUS stepScaffoldChars per tool result — a size, not a count of retrieved material alone
	Strategy        Strategy // direct | tightened | reduced | refused
	ReduceDepth     int      // summarisation passes performed (Layer 2/3)
	DroppedDocs     []string // paths admitted as a marker only, because the budget was spent
	DroppedChunks   int      // chunk-level drops reported by the corpus
	TruncatedChunks int      // pieces cut by TruncateToChars
	TruncatedChars  int      // characters lost to those cuts

	// Overflow is the backend's own verdict on the round-trips this loop made
	// (2026-08-01). Nothing acts on it yet — the window-derivation policy that
	// consumes it is a separate change — but it is recorded so a truncated reply is
	// visible in the SAME log line as the budget that allowed it.
	//
	// The strongest verdict seen wins: one truncated round-trip in a loop of twelve
	// is the fact worth surfacing, and it must not be erased by a later clean reply.
	Overflow llm.Overflow
}

// observeOverflow folds one response's verdict into the loop's running one. Yes is
// sticky; Unknown never overwrites a No or a Yes, because "I cannot tell" must not
// erase something that was actually determined. Reported numbers are kept from
// whichever response supplied them.
func (tr *loopTrace) observeOverflow(o llm.Overflow) {
	if o.Truncated > tr.Overflow.Truncated {
		tr.Overflow.Truncated = o.Truncated
	}
	if o.PromptTokens > tr.Overflow.PromptTokens {
		tr.Overflow.PromptTokens = o.PromptTokens
	}
	if o.WindowTokens > 0 {
		tr.Overflow.WindowTokens = o.WindowTokens
	}
}

// runLoop drives the agentic tool-call loop: send the running conversation +
// the tool defs; if the reply has tool_use blocks, dispatch each through its
// guard-wrapped tool and feed the tool_result blocks back; stop at a final text
// answer or when maxSteps round-trips are spent.
func runLoop(ctx context.Context, client llm.Client, system, question string, tools []tool, maxSteps int, window windowSpec, budgeted BudgetedCorpus, mem *servedMemo, notFound bool, log *slog.Logger) (string, []ToolCall, loopTrace, error) {
	answer, calls, tr, err := runLoopInner(ctx, client, system, question, tools, maxSteps, window, budgeted, mem, notFound, log)
	// Filled here rather than at each of runLoopInner's eight return sites: the memo's
	// counters are final whichever way the loop ended, and a per-return copy is the
	// kind of bookkeeping that goes stale the next time a return is added.
	tr.DistinctDocs, tr.Searches, tr.RedundantAdmissions, tr.SuppressedChars = mem.stat()
	tr.NoRetrieval = tr.Searches == 0
	return answer, calls, tr, err
}

func runLoopInner(ctx context.Context, client llm.Client, system, question string, tools []tool, maxSteps int, window windowSpec, budgeted BudgetedCorpus, mem *servedMemo, notFound bool, log *slog.Logger) (string, []ToolCall, loopTrace, error) {
	byName := make(map[string]tool, len(tools))
	defs := make([]llm.ToolDef, 0, len(tools))
	fixed := len(system) + len(question)
	for _, t := range tools {
		byName[t.def.Name] = t
		defs = append(defs, t.def)
		// The schema's serialized size is approximated from its shape: the exact
		// wire form is the provider's business, and the budget only needs the order
		// of magnitude of the fixed cost.
		fixed += len(t.def.Name) + len(t.def.Description) + 64*len(t.def.Properties)
	}

	messages := []llm.Message{{
		Role:    llm.RoleUser,
		Content: []llm.Block{{Type: llm.BlockText, Text: question}},
	}}

	if maxSteps <= 0 {
		maxSteps = 12
	}

	var calls []ToolCall
	var tr loopTrace
	// Layer 0: the budget exists from the first step and every admission is checked
	// against it. Nothing here changes what a fitting query does — admitted stays
	// below AdmissibleChars, no branch fires, and the call sequence is identical to
	// what it was before the budget existed.
	tr.Budget = NewBudget(window.tokens, window.source, fixed)
	tr.Strategy = StrategyDirect
	admitted := 0
	lastText := ""
	// The transcript as it stood immediately before the most recent reduction — the
	// documents themselves rather than summaries of them. See where it is captured, and
	// convergedTranscript for when it is used instead of `messages`.
	var verbatim []llm.Message

	for step := 0; step < maxSteps; step++ {
		// Approximate the accumulated context size before each round-trip. A broad
		// multi-document synthesis can pile up far more text than a backend's
		// serving context window (e.g. ollama's default num_ctx), which silently
		// truncates the oldest messages — including the original question — and
		// makes the model answer as if it had no question. Logging the running size
		// makes that failure mode observable instead of a mystery.
		approxChars := len(system)
		for _, m := range messages {
			for _, b := range m.Content {
				approxChars += len(b.Text) + len(b.Content) + len(b.Input)
			}
		}
		if approxChars > tr.MaxContextChars {
			tr.MaxContextChars = approxChars
		}
		log.Debug("librarian: context size before round-trip",
			slog.Int("step", step),
			slog.Int("messages", len(messages)),
			slog.Int("approx_chars", approxChars),
			slog.Int("approx_tokens", approxChars/4))

		stepStart := time.Now()
		reply, err := client.CreateMessage(ctx, llm.CreateMessageParams{
			System:   system,
			Messages: messages,
			Tools:    defs,
		})
		stepTook := time.Since(stepStart)
		if err != nil {
			log.Debug("librarian: llm call failed",
				slog.Int("step", step),
				slog.String("error", err.Error()))
			tr.Steps = step + 1
			return "", calls, tr, fmt.Errorf("llm round-trip (step %d): %w", step, err)
		}

		// Recover a tool call the backend emitted as plain text BEFORE anything else
		// reads the reply, so the rest of the loop sees the call the model actually
		// made. Ordered before normalizeToolCallIDs so the recovered call gets its
		// deterministic id like any other.
		if name := recoverLeakedToolCall(&reply, defs); name != "" {
			log.Warn("librarian: recovered a tool call the backend emitted as text",
				slog.Int("step", step),
				slog.String("tool", name),
				slog.String("input", truncate(string(reply.Content[0].Input), 200)))
		}

		// Replace the backend's tool-call IDs with deterministic ones BEFORE the reply is
		// appended to the transcript, so every later request is a function of the
		// conversation rather than of what the backend happened to mint.
		normalizeToolCallIDs(&reply, step)

		// Log raw SDK response (truncated) so dropped/misparsed blocks are visible.
		log.Debug("librarian: llm raw response",
			slog.Int("step", step),
			slog.Int("block_count", len(reply.Content)),
			slog.String("raw", reply.RawResponse))

		// Log each block individually.
		for i, b := range reply.Content {
			attrs := []slog.Attr{
				slog.Int("step", step),
				slog.Int("block", i),
				slog.String("type", b.Type),
			}
			switch b.Type {
			case llm.BlockText:
				attrs = append(attrs,
					slog.Int("len", len(b.Text)),
					slog.String("preview", truncate(b.Text, 200)))
			case llm.BlockToolUse:
				attrs = append(attrs,
					slog.String("id", b.ID),
					slog.String("name", b.Name),
					slog.Int("input_len", len(b.Input)),
					slog.String("input_preview", truncate(string(b.Input), 200)))
			case llm.BlockToolResult:
				attrs = append(attrs,
					slog.String("tool_use_id", b.ToolUseID),
					slog.Bool("is_error", b.IsError),
					slog.Int("len", len(b.Content)),
					slog.String("preview", truncate(b.Content, 200)))
			default:
				attrs = append(attrs,
					slog.Int("text_len", len(b.Text)),
					slog.Int("input_len", len(b.Input)),
					slog.String("preview", truncate(b.Text, 200)))
			}
			log.LogAttrs(ctx, slog.LevelDebug, "librarian: llm response block", attrs...)
		}

		tr.observeOverflow(reply.Overflow)
		messages = append(messages, reply)

		var toolUses []llm.Block
		var text []string
		for _, b := range reply.Content {
			switch b.Type {
			case llm.BlockText:
				if strings.TrimSpace(b.Text) != "" {
					text = append(text, b.Text)
				}
			case llm.BlockToolUse:
				toolUses = append(toolUses, b)
			default:
				log.Debug("librarian: unknown block type skipped",
					slog.Int("step", step),
					slog.String("type", b.Type))
			}
		}
		if t := strings.TrimSpace(strings.Join(text, "\n")); t != "" {
			lastText = t
		}

		// No tool calls => the model has answered (or tried to).
		if len(toolUses) == 0 {
			tr.Steps = step + 1
			// A run that hands back what it read writes no answer: this reply is the
			// composition, and it is not returned.
			if mem.returnsPassages() {
				// The reply was generated and is not returned; what it took is said, because
				// a figure for time inside the tool that left it out would understate this mode.
				log.Info("librarian: the model stopped searching; returning the passages read",
					slog.Int("step", step), slog.Int("discarded_chars", len(lastText)),
					slog.Int64("closing_reply_ms", stepTook.Milliseconds()))
				return "", calls, tr, nil
			}
			// A leaked tool-call argument blob is not an answer, and is treated exactly
			// like the empty one it stands beside: force a synthesis. See
			// answerIsToolArguments for what it is and why the strip patterns miss it.
			leaked := answerIsToolArguments(lastText, defs)
			if lastText == "" || leaked {
				if leaked {
					log.Warn("librarian: the model's final text is a leaked tool-call "+
						"argument blob, not an answer; forcing synthesis",
						slog.Int("step", step),
						slog.String("text", truncate(lastText, 200)))
					// It must not survive as the fallback either.
					lastText = ""
				} else {
					log.Debug("librarian: model answered with empty text, forcing synthesis",
						slog.Int("step", step))
				}
				tr.ForcedFinal = true
				forced, ferr := forceFinalAnswer(ctx, client, system, messages, defs, log)
				if ferr != nil {
					return "", calls, tr, fmt.Errorf("force-final-answer: %w", ferr)
				}
				return forced, calls, tr, nil
			}
			log.Debug("librarian: loop complete (model answered)",
				slog.Int("step", step),
				slog.Int("total_calls", len(calls)),
				slog.String("answer_preview", truncate(lastText, 200)))
			return lastText, calls, tr, nil
		}

		log.Debug("librarian: dispatching tool calls",
			slog.Int("step", step),
			slog.Int("tool_call_count", len(toolUses)))

		// Layer 1, advisory half: tell the corpus this step's per-document share so
		// the chunk filter selects within it, rather than returning everything above
		// the similarity threshold and leaving admission to cut what does not fit.
		if budgeted != nil {
			budgeted.SetReadBudget(tr.Budget.PerDocChars(admitted, len(toolUses)))
		}

		// Dispatch every tool_use and feed the results back.
		starved := false
		resultBlocks := make([]llm.Block, 0, len(toolUses))
		for _, tu := range toolUses {
			log.Debug("librarian: tool call",
				slog.Int("step", step),
				slog.String("id", tu.ID),
				slog.String("tool", tu.Name),
				slog.String("input", truncate(string(tu.Input), 200)))

			t, ok := byName[tu.Name]
			if !ok {
				log.Debug("librarian: unknown tool requested",
					slog.Int("step", step),
					slog.String("tool", tu.Name))
				calls = append(calls, ToolCall{Tool: tu.Name, Refused: true, Detail: "unknown tool"})
				resultBlocks = append(resultBlocks, llm.Block{
					Type:      llm.BlockToolResult,
					ToolUseID: tu.ID,
					Content:   fmt.Sprintf("unknown tool %q", tu.Name),
					IsError:   true,
				})
				continue
			}
			res := t.dispatch(ctx, tu.Input)

			log.Debug("librarian: tool result",
				slog.Int("step", step),
				slog.String("tool", tu.Name),
				slog.Bool("is_error", res.isError),
				slog.String("path", res.path),
				slog.String("content_preview", truncate(res.content, 200)))

			calls = append(calls, ToolCall{
				Tool:    tu.Name,
				Path:    res.path,
				Refused: res.isError,
				Detail:  detailIf(res.isError, res.content),
			})
			for _, p := range res.autoReadPaths {
				calls = append(calls, ToolCall{Tool: "read", Path: p})
			}
			// The corpus shortfall this dispatch carried back, kept at its largest over
			// the attempt. Taken here rather than in the search tool because this is
			// where an attempt's facts accumulate, and the tool has no view of the
			// attempt.
			if res.unindexed > tr.Unindexed {
				tr.Unindexed = res.unindexed
			}
			// ADMISSION (Layer 0 + Layer 1). This is the one point where retrieved
			// material enters the transcript, so it is the only place the bound can
			// actually be guaranteed — a cap anywhere upstream can be bypassed (a
			// model-chosen line range skips the chunk filter; an embed error falls
			// back to whole content).
			//
			// An error result is admitted unchecked: it is a short diagnostic, and
			// suppressing it would hide why a read failed.
			content := res.content
			if !res.isError {
				perDoc := tr.Budget.PerDocChars(admitted, len(toolUses))
				if tr.Budget.Starved(perDoc) {
					// Irreducible case (c): so many documents that each one's share is
					// too narrow to say anything. Admitting fragments would produce an
					// answer that looks whole and is not, so escalate instead.
					starved = true
				}
				switch {
				case perDoc <= 0:
					// The budget is spent. Drop the body but name the path, so the
					// omission is legible to the model and to the reader of the answer.
					tr.DroppedDocs = append(tr.DroppedDocs, res.path)
					content = DroppedMarker(res.path)
					tr.Strategy = StrategyTightened
				case len(content) > perDoc:
					// Layer 1: cap this document at its fair share of what remains.
					// Rank-and-truncate operates HERE, within one document — never
					// deciding which documents exist.
					var dropped int
					content, dropped = TruncateToChars(content, perDoc)
					tr.TruncatedChunks++
					tr.TruncatedChars += dropped
					tr.Strategy = StrategyTightened
				}
			}
			admitted += len(content) + stepScaffoldChars

			resultBlocks = append(resultBlocks, llm.Block{
				Type:      llm.BlockToolResult,
				ToolUseID: tu.ID,
				Content:   content,
				IsError:   res.isError,
			})
		}
		messages = append(messages, llm.Message{Role: llm.RoleUser, Content: resultBlocks})
		tr.AdmittedChars = admitted

		// RETRIEVAL HAS CONVERGED (2026-08-07). The last search returned a result set
		// every path of which had already been surfaced, so another round-trip spent
		// searching will return the same documents again — which is precisely what the
		// captured runs did, three and four times over, until the step budget ran out
		// and a forced final produced nothing.
		//
		// Answer from what is held instead. This is the difference between a librarian
		// that stops when it has the material and one that stops when it runs out of
		// steps, and it is what makes the answer a function of the documents rather
		// than of which paraphrase the model happened to try.
		//
		// Checked BEFORE the reduce ladder, and that ordering is the whole point.
		//
		// Reduction exists so the loop can CONTINUE retrieving: it trades the documents
		// for paraphrases of them, which is a good trade only if more material is still
		// coming. When retrieval has converged, none is, and the trade is pure loss.
		//
		// Measured over ten cold starts, 2026-08-07, on "what format does a rohrpost
		// Order ID have": every run that synthesised from the VERBATIM transcript gave
		// the document's own answer — `ORD-<YYYYMMDD-HHMMSS>-<seq>`, the microsecond
		// seed, `store.Create` as the sole collision arbiter — and every run that
		// synthesised from a DIGEST invented a format, a different one each time: a
		// UUID, a hex string, `rohrpost-YYYYMMDDHHMMSS`. Four for four against six for
		// six, separating exactly on whether the material had been summarised. A summary
		// keeps what a document is ABOUT and loses the strings it contains, and a
		// question about a format is a question about a string.
		//
		// The two arms of convergence split on whether anything was admitted, and the
		// split is the whole of what used to be a predicate over lexical coverage
		// (2026-09-09; notfound.go says what that was and why it went).
		//
		// **NOTHING ADMITTED** — retrieval converged having offered nothing to answer
		// from. There is nothing to synthesise, so nothing is asked of the model: a
		// forced final over an empty transcript is the 11m26s failure this whole line of
		// work began with, and asking a model to write from nothing is how a fabrication
		// gets written. Shoka writes the sentence, and the caller gets a Result rather
		// than an error — this is a successful outcome of a different kind.
		//
		// It is not a verdict about the corpus. It says the loop searched, was given
		// nothing it had not already been given, and had nothing to read.
		//
		// **The quantity is DISTINCT DOCUMENTS, not `admitted`**, and that is a
		// correction to the specification rather than a departure from it
		// (2026-09-08-no-candidates-is-no-candidates.md §2.4 writes the split as
		// `admitted == 0`). `admitted` is a CHARACTER total and every tool result adds
		// stepScaffoldChars to it, so it is non-zero after any dispatch at all — even a
		// search that returned "(no matches)". Written on `admitted` the arm could never
		// fire, and the sentence the note means — "there is nothing to synthesise from"
		// — is the count of documents whose bodies reached the transcript.
		distinctSoFar, searchesSoFar, _, _ := mem.stat()
		if mem.converged() && distinctSoFar == 0 && notFound {
			tr.SearchExhausted = true
			tr.Steps = step + 1
			log.Info("librarian: retrieval converged with nothing admitted; stating what was searched",
				slog.Int("steps", tr.Steps),
				slog.Int("tool_calls", len(calls)),
				slog.Int("searches", searchesSoFar),
				slog.String("coverage", formatCoverage(mem.coverage())))
			return notFoundAnswer(calls, mem.provenance()), calls, tr, nil
		}

		// **SOMETHING ADMITTED** — the forced final over the verbatim transcript,
		// unchanged. This is the measured path (ten cold starts, 2026-08-07) and the
		// split above touches nothing in it: `admitted > 0` holds wherever a document
		// body reached the transcript, so no route that used to synthesise stops doing
		// so.
		if mem.converged() && admitted > 0 && distinctSoFar > 0 {
			tr.RetrievalConverged = true
			tr.Steps = step + 1
			distinct, searches, redundant, _ := mem.stat()
			log.Info("librarian: retrieval converged; answering from what was retrieved",
				slog.Int("steps", tr.Steps),
				slog.Int("searches", searches),
				slog.Int("distinct_documents", distinct),
				slog.Int("suppressed_readmissions", redundant))
			if mem.returnsPassages() {
				return "", calls, tr, nil
			}
			tr.ForcedFinal = true
			forced, ferr := forceFinalAnswer(ctx, client, system,
				convergedTranscript(messages, verbatim, log), defs, log)
			if ferr != nil {
				return "", calls, tr, fmt.Errorf("force-final-answer: %w", ferr)
			}
			if strings.TrimSpace(forced) != "" {
				return forced, calls, tr, nil
			}
			// The forced synthesis produced nothing. Converging is a statement about
			// retrieval, not a licence to return an empty answer, so the loop carries
			// on with its remaining steps exactly as it would have.
			log.Debug("librarian: converged synthesis was empty; continuing the loop",
				slog.Int("step", step))
			tr.RetrievalConverged = false
			tr.ForcedFinal = false
		}

		// Layers 2 and 3. The transcript is re-sent in full on every round-trip, so
		// once the admitted total has spent the budget, continuing would overflow the
		// window no matter what the next step reads. Summarise what is held into a
		// bounded digest and carry on from that.
		if tr.Budget.Exceeded(admitted) || starved {
			reduced, newAdmitted, why, rerr := reduceTranscript(ctx, client, system, question, messages, tr.Budget, &tr, log)
			if rerr != nil {
				return "", calls, tr, rerr
			}
			if reduced == nil {
				// Layer 3 could not shrink the transcript further. WHY decides what
				// happens next, and conflating the two reasons is what made this
				// refuse questions it had already gathered the answer to.
				//
				// reduceTooManyDocuments is the genuine refusal: the material cannot be
				// represented at all, because summarising each document to a useful
				// length would still not fit. Naming what to narrow is the best
				// available outcome and this is unchanged.
				//
				// The other reasons are NOT that. Depth exhaustion says only that the
				// ladder has already run twice — and after a reduce the transcript
				// holds a digest built to fit, so the material IS in hand and within
				// budget. Refusing there threw away a transcript that fitted, and it is
				// what produced "12 documents were relevant … narrow the question" on a
				// query whose answering document had been auto-read by the FIRST
				// search. Synthesise from what is held instead; refuse only if that
				// comes back with nothing.
				if why != reduceTooManyDocuments && mem.returnsPassages() {
					tr.Steps = step + 1
					return "", calls, tr, nil
				}
				if why != reduceTooManyDocuments {
					tr.Steps = step + 1
					tr.ForcedFinal = true
					if tr.ReduceDepth > 0 {
						// The answer is being synthesised from a digest, so `reduced` is
						// what happened. Strategy is otherwise last-writer-wins, and a
						// truncation on a step AFTER the reduction would leave it saying
						// `tightened` — understating what the transcript went through.
						tr.Strategy = StrategyReduced
					}
					log.Info("librarian: reduction is exhausted; answering from the condensed transcript",
						slog.Int("steps", tr.Steps),
						slog.String("reason", why.String()),
						slog.Int("reduce_depth", tr.ReduceDepth),
						slog.Int("admitted_chars", admitted))
					forced, ferr := forceFinalAnswer(ctx, client, system, messages, defs, log)
					if ferr != nil {
						return "", calls, tr, fmt.Errorf("force-final-answer: %w", ferr)
					}
					if strings.TrimSpace(forced) != "" {
						return forced, calls, tr, nil
					}
					log.Debug("librarian: condensed synthesis was empty; refusing",
						slog.Int("step", step))
				}
				tr.Strategy = StrategyRefused
				tr.Steps = step + 1
				return RefusalMessage(len(calls), tr.Budget), calls, tr, nil
			}
			// Keep the transcript AS IT WAS, for the final synthesis (2026-08-07).
			//
			// Reduction is about to replace these documents with paraphrases so the loop
			// can carry on cheaply. That is the right trade for CONTINUING and the wrong
			// one for ANSWERING: measured over ten cold starts, every run that
			// synthesised from the verbatim material stated the corpus's own Order-ID
			// format and every run that synthesised from a digest invented one.
			//
			// Overwritten at each reduction rather than kept from the first, which makes
			// it bounded: reduction fires as soon as the admitted total crosses the
			// budget, so this snapshot is never more than one step's material above it —
			// 8,789 characters against a bound of 8,737 in the measured runs. That is
			// the whole reason it is safe to send: it is the transcript the loop was
			// about to send anyway.
			verbatim = append(verbatim[:0], messages...)

			messages = reduced
			admitted = newAdmitted
			tr.AdmittedChars = admitted
		}

	}

	// Step budget exhausted.
	tr.Steps = maxSteps
	tr.BudgetExhausted = true
	if mem.returnsPassages() {
		return "", calls, tr, nil
	}
	tr.ForcedFinal = true
	log.Debug("librarian: step budget exhausted",
		slog.Int("max_steps", maxSteps),
		slog.Int("total_calls", len(calls)),
		slog.Bool("answer_empty", lastText == ""))
	// The intermediate chatter kept as the last-resort fallback must not be a leaked
	// argument blob; an empty answer is a diagnosable outcome, a JSON blob is not.
	if answerIsToolArguments(lastText, defs) {
		lastText = ""
	}

	// The loop only reaches here after a step that issued tool calls (a toolless
	// reply returns above), so the model never produced a final answer on its own.
	// Any accumulated lastText is therefore intermediate chatter emitted ALONGSIDE a
	// tool call — e.g. a gpt-oss preamble/greeting ("I'm ready to help! What would
	// you like to know about the corpus?") — NOT a synthesis of what was gathered.
	// Returning that stale text is the bug behind broad multi-document queries that
	// answered with a content-free greeting. Force one final, toolless synthesis pass
	// instead, and only fall back to the intermediate text if that yields nothing
	// (still better than an empty answer).
	forced, ferr := forceFinalAnswer(ctx, client, system, messages, defs, log)
	if ferr != nil {
		return "", calls, tr, fmt.Errorf("force-final-answer: %w", ferr)
	}
	if strings.TrimSpace(forced) != "" {
		return forced, calls, tr, nil
	}
	return lastText, calls, tr, nil
}

// maxReduceDepth caps Layer 3's recursion. Each pass shrinks the material by a
// fixed factor, so two passes handle any realistic corpus; beyond that the honest
// answer is that the question is too broad.
const maxReduceDepth = 2

// reduceTranscript is Layer 2, and Layer 3 when it recurses.
//
// It summarises each admitted tool result within its own sub-budget and rebuilds
// the transcript as the question plus those summaries. This is bounded BY
// CONSTRUCTION — the output is at most (number of documents × sub-budget), and the
// sub-budget is chosen so that product fits — which is why it, and not
// rank-and-truncate, is the primary policy: it drops nothing. Ten equally-relevant
// sections all survive, at reduced depth, instead of the lowest-scoring being
// discarded for a reason that has nothing to do with whether it was decisive.
//
// reduceOutcome says WHY reduceTranscript could not shrink the transcript. The caller
// treats one of them as a refusal and the others as "answer from what is held", so the
// distinction is load-bearing rather than diagnostic.
type reduceOutcome int

const (
	// reduceOK: a smaller transcript was produced.
	reduceOK reduceOutcome = iota
	// reduceDepthExhausted: the ladder has already run maxReduceDepth times. The
	// transcript still holds the digest the last pass built, which fits by construction.
	reduceDepthExhausted
	// reduceNothingToSummarise: no tool-result body is left to condense — everything
	// held is already a digest.
	reduceNothingToSummarise
	// reduceTooManyDocuments: so many documents that each one's summary would be too
	// short to say anything. This is the genuine refusal.
	reduceTooManyDocuments
	// reduceAllFailed: every one of the concurrent per-document summaries failed or
	// was cut off by the caller's own bound before any of them produced text. Treated
	// the same as reduceDepthExhausted by the caller (answer from the unreduced,
	// still-held transcript) rather than as a refusal: the material is still there,
	// unsummarised, and refusing it because summarising it failed would throw away
	// documents the loop had already gathered.
	reduceAllFailed
)

func (r reduceOutcome) String() string {
	switch r {
	case reduceOK:
		return "ok"
	case reduceDepthExhausted:
		return "depth-exhausted"
	case reduceNothingToSummarise:
		return "nothing-to-summarise"
	case reduceTooManyDocuments:
		return "too-many-documents"
	case reduceAllFailed:
		return "all-failed"
	}
	return "unknown"
}

// It returns (nil, 0, why, nil) when it cannot shrink the transcript; `why` decides
// whether the caller refuses or answers from what it holds.
func reduceTranscript(ctx context.Context, client llm.Client, system, question string,
	messages []llm.Message, b Budget, tr *loopTrace, log *slog.Logger) ([]llm.Message, int, reduceOutcome, error) {

	if tr.ReduceDepth >= maxReduceDepth {
		log.Debug("librarian: reduce depth exhausted",
			slog.Int("depth", tr.ReduceDepth), slog.Int("admitted", tr.AdmittedChars))
		return nil, 0, reduceDepthExhausted, nil
	}

	// Collect the material currently held, in transcript order.
	var bodies []string
	for _, m := range messages {
		for _, blk := range m.Content {
			if blk.Type == llm.BlockToolResult && !blk.IsError && strings.TrimSpace(blk.Content) != "" {
				bodies = append(bodies, blk.Content)
			}
		}
	}
	if len(bodies) == 0 {
		return nil, 0, reduceNothingToSummarise, nil
	}

	// Half the admissible budget, shared across the documents: half, so a further
	// pass has room to shrink again rather than converging on the limit.
	sub := b.AdmissibleChars / (2 * len(bodies))
	if sub < 200 {
		// Too many documents for a useful summary of each — this is the
		// count-alone overflow, where the number of relevant documents exhausts the
		// budget before any content is admitted. Refuse rather than emit hundreds of
		// useless fragments.
		log.Debug("librarian: per-document summary budget too small to be useful",
			slog.Int("documents", len(bodies)), slog.Int("sub_budget", sub))
		return nil, 0, reduceTooManyDocuments, nil
	}

	tr.ReduceDepth++
	tr.Strategy = StrategyReduced
	log.Debug("librarian: reducing transcript",
		slog.Int("depth", tr.ReduceDepth),
		slog.Int("documents", len(bodies)),
		slog.Int("sub_budget_chars", sub))

	// Issued TOGETHER, not one after another: none of these reductions reads another's
	// output, so there is no reason for the loop to serialise them and every reason not
	// to — a caller's ctx is the one budget for the whole reduce pass (it is the SAME
	// ctx every other request in this loop already answers to; nothing here invents a
	// second one), and seven sequential ceilings for six reductions plus a forced final
	// is seven times the wait a concurrent pass costs. The chat pool (llm/pool.go)
	// decides how many of these actually reach the endpoint at once — that is what the
	// pool is for — so this does not, and must not, throttle them itself.
	//
	// A per-document result is written to its OWN slot by its OWN goroutine and read
	// back only after every goroutine has returned (Wait, below), so no two goroutines
	// ever touch the same memory and the aggregation itself is single-threaded.
	type reduced struct {
		summary string
		dropped int
		err     error
	}
	results := make([]reduced, len(bodies))
	var wg sync.WaitGroup
	for i, body := range bodies {
		wg.Add(1)
		go func(i int, body string) {
			defer wg.Done()
			src, _ := TruncateToChars(body, b.AdmissibleChars)
			reply, err := client.CreateMessage(ctx, llm.CreateMessageParams{
				System: system,
				Messages: []llm.Message{{Role: llm.RoleUser, Content: []llm.Block{{
					Type: llm.BlockText,
					// "Reproduce verbatim" is not a style preference. Measured 2026-08-07:
					// asked what format a rohrpost Order ID has, the runs that answered from
					// the VERBATIM transcript gave `ORD-<YYYYMMDD-HHMMSS>-<sequence>` with the
					// document's own example, and the runs that answered from a DIGEST of the
					// same document invented one — a UUID, a hex string, a timestamp form —
					// each run a different invention. The summariser had paraphrased away the
					// one string the question was about. A summary is the last time that text
					// exists in the conversation, so anything the question could be asking for
					// literally has to survive it intact.
					Text: fmt.Sprintf(
						"Summarise the material below, keeping only what bears on this question: %s\n\n"+
							"Be specific and keep concrete details (names, dates, decisions). "+
							"Reproduce VERBATIM any literal the question could be asking for — an "+
							"identifier, a format or pattern, an example value, a path, a command, "+
							"a version, a number. Quote it exactly rather than describing it: this "+
							"summary replaces the original text, which will not be available again, "+
							"and a paraphrase of a literal is not an answer. "+
							"Answer in at most %d characters. "+
							reduceNoToolsSentence+"\n\n---\n%s", question, sub, src),
				}}}},
			})
			if err != nil {
				results[i] = reduced{err: fmt.Errorf("reduce (document %d of %d): %w", i+1, len(bodies), err)}
				return
			}
			s := extractText(reply)
			if s == "" {
				// A document that summarises to nothing contributes nothing; say so
				// rather than dropping it silently.
				s = "(no relevant content)"
			}
			s, dropped := TruncateToChars(s, sub)
			results[i] = reduced{summary: s, dropped: dropped}
		}(i, body)
	}
	wg.Wait()

	// The budget ended, or the backend failed, partway through: build the digest from
	// whichever documents came back rather than discarding all of them for the one (or
	// five) that did not. Only when NONE arrived is there nothing to summarise from —
	// the same "some is material, none is not" line the retrieval side already draws
	// (2026-09-08-no-candidates-is-no-candidates.md) — and that is reduceAllFailed, not
	// reduceOK with an empty digest.
	summaries := make([]string, len(bodies))
	var firstErr error
	ok := 0
	for i, r := range results {
		if r.err != nil {
			if firstErr == nil {
				firstErr = r.err
			}
			// Named as missing, not omitted: a digest one document short of what was
			// admitted must say so, the same way a dropped chunk already does
			// (DroppedDocs), rather than silently reading as a corpus with less in it.
			summaries[i] = fmt.Sprintf("(not summarised: %v)", r.err)
			continue
		}
		ok++
		summaries[i] = r.summary
		if r.dropped > 0 {
			tr.TruncatedChunks++
			tr.TruncatedChars += r.dropped
		}
	}
	if ok == 0 {
		log.Debug("librarian: every reduction failed", slog.Int("documents", len(bodies)), slog.Any("error", firstErr))
		return nil, 0, reduceAllFailed, firstErr
	}

	digestIntro := "Summarised material (the corpus exceeded the context budget, so each " +
		"document was condensed; nothing was discarded):"
	if ok < len(bodies) {
		digestIntro = fmt.Sprintf("Summarised material (the corpus exceeded the context budget, so "+
			"each document was condensed; %d of %d could not be condensed in time and are marked "+
			"below rather than dropped silently):", len(bodies)-ok, len(bodies))
	}
	digest := digestIntro + "\n\n" + strings.Join(summaries, "\n\n---\n\n")

	rebuilt := []llm.Message{
		{Role: llm.RoleUser, Content: []llm.Block{{Type: llm.BlockText, Text: question}}},
		{Role: llm.RoleUser, Content: []llm.Block{{Type: llm.BlockText, Text: digest}}},
	}
	newAdmitted := len(digest)

	// Still over? Recurse — that is Layer 3.
	if b.Exceeded(newAdmitted) {
		return reduceTranscript(ctx, client, system, question, rebuilt, b, tr, log)
	}
	return rebuilt, newAdmitted, reduceOK, nil
}

// convergedTranscript chooses what the converged synthesis is made from: the documents,
// or the summaries that replaced them.
//
// It returns the pre-reduction transcript whenever one was kept. That is sound ONLY at
// convergence, and convergence is exactly what makes it sound: a converged loop is one
// whose last search returned a result set every path of which had already been surfaced,
// so nothing admitted after the snapshot is material the snapshot lacks. Anywhere else in
// the loop this substitution would silently drop real findings, which is why it is not
// used at the step-budget final.
//
// Measured 2026-08-07 over ten cold starts: four runs reached their answer from the
// verbatim transcript and all four stated the corpus's own `ORD-<YYYYMMDD-HHMMSS>-<seq>`;
// six reached it from a digest and all six invented a format. Nothing else separated them.
func convergedTranscript(messages, verbatim []llm.Message, log *slog.Logger) []llm.Message {
	if len(verbatim) == 0 {
		return messages
	}
	log.Debug("librarian: synthesising from the pre-reduction transcript",
		slog.Int("verbatim_messages", len(verbatim)),
		slog.Int("reduced_messages", len(messages)))
	return verbatim
}

// forceFinalAnswer tries two strategies to get a text answer:
//  1. Keep tools + append a user nudge message ("answer now, no more tools").
//  2. If the model still returns tool_calls with no text, retry WITHOUT tools.
func forceFinalAnswer(ctx context.Context, client llm.Client, system string, messages []llm.Message, tools []llm.ToolDef, log *slog.Logger) (string, error) {
	log.Debug("librarian: forcing final answer")

	nudge := llm.Message{
		Role: llm.RoleUser,
		Content: []llm.Block{{
			Type: llm.BlockText,
			Text: "Based on what you have read, answer my original question now. Do not call any more tools.",
		}},
	}
	finalMessages := make([]llm.Message, len(messages)+1)
	copy(finalMessages, messages)
	finalMessages[len(messages)] = nudge

	// Attempt 1: with tools + nudge.
	reply, err := client.CreateMessage(ctx, llm.CreateMessageParams{
		System:   system,
		Messages: finalMessages,
		Tools:    tools,
	})
	if err != nil {
		return "", err
	}
	answer := extractText(reply)
	// A leaked argument blob is not an answer here either, and clearing it is what makes
	// attempt 2 — the one WITHOUT tools, which cannot produce a call to leak — actually run.
	if answerIsToolArguments(answer, tools) {
		log.Warn("librarian: force-final attempt 1 returned a tool-call argument blob, not an answer",
			slog.String("text", truncate(answer, 200)))
		answer = ""
	}
	log.Debug("librarian: force-final-answer attempt 1 (tools+nudge)",
		slog.Bool("answer_empty", answer == ""),
		slog.String("raw", reply.RawResponse))

	// Attempt 2: if the model returned tool_calls with no text, retry without tools.
	if answer == "" {
		log.Debug("librarian: force-final-answer attempt 2 (no tools)")
		reply2, err2 := client.CreateMessage(ctx, llm.CreateMessageParams{
			System:   system,
			Messages: finalMessages,
		})
		if err2 != nil {
			return "", err2
		}
		answer = extractText(reply2)
		if answerIsToolArguments(answer, tools) {
			log.Warn("librarian: force-final attempt 2 also returned a tool-call argument blob",
				slog.String("text", truncate(answer, 200)))
			answer = ""
		}
		log.Debug("librarian: force-final-answer attempt 2 result",
			slog.Bool("answer_empty", answer == ""),
			slog.String("raw", reply2.RawResponse))
	}

	log.Debug("librarian: loop complete (force-final-answer)",
		slog.Bool("answer_empty", answer == ""),
		slog.String("answer_preview", truncate(answer, 200)))

	return answer, nil
}

// answerIsToolArguments reports that a "final answer" is nothing but the JSON arguments
// of a tool call the backend failed to emit as one.
//
// Measured 2026-08-07: five of eight cold starts returned the literal string
// `{"limit":10,"query":"internal/orderid"}` as the answer to a question about Order-ID
// format. gpt-oss emits its tool calls on a separate harmony channel, and when the
// serving backend's parser does not recognise one it surfaces the arguments as ordinary
// assistant content instead. The loop then saw a reply with text and no tool_use blocks,
// which is its definition of "the model has answered", and returned the blob.
//
// stripModelArtifacts does not catch it: every pattern there anchors on syntax that is
// impossible in prose — a <|channel|> control token, `to=functions`, a bracketed
// `functions.search` — and this leak carries none of them. It is bare, valid JSON.
//
// The test is deliberately narrow. A bare JSON object is not enough on its own; EVERY key
// must be a property name of a tool actually registered for this loop. That is what
// separates a leaked call from a legitimate answer that happens to be JSON — an answer
// quoting a config fragment carries keys the tool schemas never declare — and it needs no
// list to maintain, because the schemas are the list.
func answerIsToolArguments(s string, tools []llm.ToolDef) bool {
	t := strings.TrimSpace(s)
	if !strings.HasPrefix(t, "{") || !strings.HasSuffix(t, "}") {
		return false
	}
	var obj map[string]json.RawMessage
	if json.Unmarshal([]byte(t), &obj) != nil || len(obj) == 0 {
		return false
	}
	known := map[string]bool{}
	for _, d := range tools {
		for name := range d.Properties {
			known[name] = true
		}
	}
	for k := range obj {
		if !known[k] {
			return false
		}
	}
	return true
}

// toolForArguments identifies WHICH tool a leaked argument blob was calling.
//
// It matches on the schema, not on a hard-coded list: a tool is a candidate when every
// key present is one of its declared properties AND every property it declares as
// required is present. With the librarian's {read, list, search} that is unambiguous —
// `query` belongs only to search, `path` only to read, `dir` only to list — and if a
// future tool set made it ambiguous, the function reports no match rather than guessing,
// and the caller falls back to forcing a synthesis.
func toolForArguments(obj map[string]json.RawMessage, tools []llm.ToolDef) (string, bool) {
	name, found := "", 0
	for _, d := range tools {
		ok := true
		for k := range obj {
			if _, declared := d.Properties[k]; !declared {
				ok = false
				break
			}
		}
		if !ok {
			continue
		}
		for _, req := range d.Required {
			if _, present := obj[req]; !present {
				ok = false
				break
			}
		}
		if ok {
			name, found = d.Name, found+1
		}
	}
	return name, found == 1
}

// recoverLeakedToolCall turns a reply whose only text is a tool-call argument blob back
// into the tool_use block the backend failed to emit, in place. It returns the recovered
// tool's name, or "" if nothing was recovered.
//
// This is the repair, and dropping the text was only the guard. The model DID make a
// call; ollama's harmony parser did not recognise it and surfaced the arguments as
// assistant content. Executing the call the model actually made costs no extra
// round-trip, degrades nothing, and needs no caveat — whereas discarding it leaves the
// loop asking a model that has already shown it wants to search to please answer instead,
// which in three of eight cold starts produced no answer at all.
//
// It only ever fires on a reply carrying NO tool_use block: a well-formed call is never
// second-guessed.
func recoverLeakedToolCall(reply *llm.Message, tools []llm.ToolDef) string {
	var text []string
	for _, b := range reply.Content {
		switch b.Type {
		case llm.BlockToolUse:
			return "" // a real call is present; nothing was lost
		case llm.BlockText:
			if strings.TrimSpace(b.Text) != "" {
				text = append(text, b.Text)
			}
		}
	}
	raw := strings.TrimSpace(strings.Join(text, "\n"))
	if !answerIsToolArguments(raw, tools) {
		return ""
	}
	var obj map[string]json.RawMessage
	if json.Unmarshal([]byte(raw), &obj) != nil {
		return ""
	}
	name, ok := toolForArguments(obj, tools)
	if !ok {
		return ""
	}
	reply.Content = []llm.Block{{
		Type:  llm.BlockToolUse,
		Name:  name,
		Input: json.RawMessage(raw),
	}}
	return name
}

func extractText(msg llm.Message) string {
	var parts []string
	for _, b := range msg.Content {
		if b.Type == llm.BlockText && strings.TrimSpace(b.Text) != "" {
			parts = append(parts, b.Text)
		}
	}
	return strings.TrimSpace(strings.Join(parts, "\n"))
}

// The chat-template leak signature is pkg/librarian/chatleak's, as of 2026-08-28.
//
// Declared here until this commit as `controlTokenRe` plus `harmonyArtifactRes` plus
// `harmonyPatternNames` plus `controlTokenPatternName` plus `artifactRemoval` — five
// package-level names, two of which (`LeaksControlToken`, `StripsAsHarmonyArtifact`) had to
// be EXPORTED so the bench could ask the same questions, which is how a private decision
// about width became a public choice a caller makes. The bench then made it differently, and
// two more copies of the control-token pattern went on standing in cmd/gate-multimodel and
// tests/ until a rule looked for them.
//
// One catalogue now, private, each form carrying whether it may be deleted; see chatleak.

func detailIf(cond bool, s string) string {
	if cond {
		return s
	}
	return ""
}

func blockTypeSummary(blocks []llm.Block) string {
	if len(blocks) == 0 {
		return "(empty)"
	}
	types := make([]string, len(blocks))
	for i, b := range blocks {
		types[i] = b.Type
	}
	return strings.Join(types, ",")
}

func textPreview(blocks []llm.Block, maxLen int) string {
	var parts []string
	for _, b := range blocks {
		if b.Type == llm.BlockText && strings.TrimSpace(b.Text) != "" {
			parts = append(parts, b.Text)
		}
	}
	if len(parts) == 0 {
		return "(no text)"
	}
	return truncate(strings.Join(parts, " "), maxLen)
}

func truncate(s string, maxLen int) string {
	if len(s) <= maxLen {
		return s
	}
	return s[:maxLen] + "…"
}

// deterministicToolCallID is the identifier Shoka substitutes for the one the backend
// minted, derived from the call's POSITION in the conversation: which round-trip it came
// from, and which tool call it was within that reply.
//
// The character set is deliberately dull — "call_", digits and underscores — because it has
// to survive every server Shoka speaks to. OpenAI's schema types the field as a bare string
// with no stated format (openai-openapi: ChatCompletionMessageToolCall.id, "The ID of the
// tool call"), and the constraint both OpenAI and Anthropic actually impose is INTERNAL
// consistency: the tool result's id must match the tool call's id in the messages the
// client SENDS. Both APIs are stateless — the whole conversation is resent each turn — so
// there is no server-side record of an issued id to contradict.
func deterministicToolCallID(step, idx int) string {
	return fmt.Sprintf("call_%d_%d", step, idx)
}

// normalizeToolCallIDs rewrites the tool-call IDs in one reply, in place.
//
// # Why this exists
//
// ollama mints a random `call_<8 chars>` for every tool call. Shoka echoed that value back
// TWICE per subsequent request — once as the assistant message's tool_calls[].id and once as
// the matching tool message's tool_call_id — so from the second request onward two runs of
// the SAME question were never byte-identical. Measured across six captured trials
// (8565b3a): normalising the ids collapsed every request index to a single distinct body,
// which is to say the ids were the ONLY thing that differed. That made requests
// impossible to byte-compare, to cache, or to replay, and it is why a study could not tell
// "the inputs differed" from "the backend differed".
//
// # Why position, and why it must stay unique
//
// The id binds a tool result to the call that requested it, so it cannot be dropped and two
// calls must never share one. Deriving it from (step, index within the reply) gives both
// properties: stable across runs of the same conversation, and distinct for every call —
// including a reply carrying several tool calls, which is exactly where a naive scheme
// collides. Collapsing two calls onto one id produces an invalid transcript, not a
// controlled change; 8565b3a §2.1 measured four different answers from doing so by accident.
//
// # Why here, and not in the provider adapters
//
// This is the one seam where a reply enters a transcript that will be resent, so rewriting
// here covers every provider at once — openai, anthropic and gemini all carry the value
// through the same neutral Block.ID. The other request-building paths do not need it:
// forceFinalAnswer only extracts text from its replies and never appends them to a resent
// transcript, and the reduce ladder sends a single user message with no tools at all.
// Doing it per adapter would need a conversation-scoped counter inside a per-message
// conversion, and two adapters would then have to agree on it.
//
// Gemini is the one provider whose ids were sometimes empty (it correlates by name and
// order); giving it a stable non-empty id is consistent with what resolvePendingCall
// already does, since both sides of the pairing are rewritten together.
func normalizeToolCallIDs(reply *llm.Message, step int) {
	idx := 0
	for i := range reply.Content {
		if reply.Content[i].Type != llm.BlockToolUse {
			continue
		}
		reply.Content[i].ID = deterministicToolCallID(step, idx)
		idx++
	}
}

// reduceNoToolsSentence is the one sentence the condensation request adds to say that it
// carries no tools. The request is sent under the librarian's system prompt, which tells the
// model to use the search, list and read tools, and declares none: measured on 2026-10-22
// against the recorded reduction requests of a Gemini run, 30 of 30 came back with no text
// (finishReason MALFORMED_FUNCTION_CALL - the model tried to call a tool it was not given),
// 30 of 30 with this sentence, and a local model and an Anthropic model answered 30 of 30
// either way. One prompt for every model: it is shared, because no model got worse with it.
const reduceNoToolsSentence = "No tools are available in this step: reply with the summary as plain text."
