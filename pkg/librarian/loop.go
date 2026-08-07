package librarian

import (
	"context"
	"fmt"
	"log/slog"
	"regexp"
	"strings"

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

	// SearchExhausted reports that the loop stopped because its searches stopped
	// converging on anything (see notfound.go). It is NOT a failure: the answer is
	// the honest statement of what was searched and not found. It rides here rather
	// than being folded into Strategy because Strategy names which ADMISSION layer a
	// query needed, and this is a statement about retrieval, not about admission.
	SearchExhausted bool

	// Context-budget facts (2026-07-31). Strategy is `direct` on the overwhelming
	// majority of queries, and that is also the metric proving the direct path
	// still costs what it always did.
	Budget          Budget   // the derived bound, including where the window came from
	AdmittedChars   int      // retrieved material actually admitted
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
func runLoop(ctx context.Context, client llm.Client, system, question string, tools []tool, maxSteps int, window windowSpec, budgeted BudgetedCorpus, sx *searchExhaustion, log *slog.Logger) (string, []ToolCall, loopTrace, error) {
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

		reply, err := client.CreateMessage(ctx, llm.CreateMessageParams{
			System:   system,
			Messages: messages,
			Tools:    defs,
		})
		if err != nil {
			log.Debug("librarian: llm call failed",
				slog.Int("step", step),
				slog.String("error", err.Error()))
			tr.Steps = step + 1
			return "", calls, tr, fmt.Errorf("llm round-trip (step %d): %w", step, err)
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
			if lastText == "" {
				log.Debug("librarian: model answered with empty text, forcing synthesis",
					slog.Int("step", step))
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

		// Stop as soon as the searches stop finding anything. Checked HERE — after this
		// step's results are in and before another round-trip is spent — because the
		// evidence is complete the moment the second consecutive uncovered search
		// returns,
		// and every step after it is known in advance to produce the same nothing.
		// The answer is the honest statement, and the caller gets a Result rather
		// than an error: this is a successful outcome of a different kind.
		if sx.exhausted() {
			tr.SearchExhausted = true
			tr.Steps = step + 1
			cov, longest, _ := sx.stat()
			log.Info("librarian: searches found nothing lexically; answering not-found",
				slog.Int("steps", tr.Steps),
				slog.Int("tool_calls", len(calls)),
				slog.Int("longest_uncovered_run", longest),
				slog.String("coverage", formatCoverage(cov)))
			return sx.notFoundAnswer(), calls, tr, nil
		}

		// Layers 2 and 3. The transcript is re-sent in full on every round-trip, so
		// once the admitted total has spent the budget, continuing would overflow the
		// window no matter what the next step reads. Summarise what is held into a
		// bounded digest and carry on from that.
		if tr.Budget.Exceeded(admitted) || starved {
			reduced, newAdmitted, rerr := reduceTranscript(ctx, client, system, question, messages, tr.Budget, &tr, log)
			if rerr != nil {
				return "", calls, tr, rerr
			}
			if reduced == nil {
				// Layer 3 exhausted: even summaries do not fit. Refusing is the
				// correct answer here, and it names what to narrow.
				tr.Strategy = StrategyRefused
				tr.Steps = step + 1
				return RefusalMessage(len(calls), tr.Budget), calls, tr, nil
			}
			messages = reduced
			admitted = newAdmitted
			tr.AdmittedChars = admitted
		}
	}

	// Step budget exhausted.
	tr.Steps = maxSteps
	tr.BudgetExhausted = true
	tr.ForcedFinal = true
	log.Debug("librarian: step budget exhausted",
		slog.Int("max_steps", maxSteps),
		slog.Int("total_calls", len(calls)),
		slog.Bool("answer_empty", lastText == ""))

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
// It returns (nil, 0, nil) when even the summaries do not fit at maxReduceDepth —
// the caller refuses.
func reduceTranscript(ctx context.Context, client llm.Client, system, question string,
	messages []llm.Message, b Budget, tr *loopTrace, log *slog.Logger) ([]llm.Message, int, error) {

	if tr.ReduceDepth >= maxReduceDepth {
		log.Debug("librarian: reduce depth exhausted",
			slog.Int("depth", tr.ReduceDepth), slog.Int("admitted", tr.AdmittedChars))
		return nil, 0, nil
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
		return nil, 0, nil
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
		return nil, 0, nil
	}

	tr.ReduceDepth++
	tr.Strategy = StrategyReduced
	log.Debug("librarian: reducing transcript",
		slog.Int("depth", tr.ReduceDepth),
		slog.Int("documents", len(bodies)),
		slog.Int("sub_budget_chars", sub))

	summaries := make([]string, 0, len(bodies))
	for i, body := range bodies {
		src, _ := TruncateToChars(body, b.AdmissibleChars)
		reply, err := client.CreateMessage(ctx, llm.CreateMessageParams{
			System: system,
			Messages: []llm.Message{{Role: llm.RoleUser, Content: []llm.Block{{
				Type: llm.BlockText,
				Text: fmt.Sprintf(
					"Summarise the material below, keeping only what bears on this question: %s\n\n"+
						"Be specific and keep concrete details (names, dates, decisions). "+
						"Answer in at most %d characters.\n\n---\n%s", question, sub, src),
			}}}},
		})
		if err != nil {
			return nil, 0, fmt.Errorf("reduce (document %d of %d): %w", i+1, len(bodies), err)
		}
		s := extractText(reply)
		if s == "" {
			// A document that summarises to nothing contributes nothing; say so
			// rather than dropping it silently.
			s = "(no relevant content)"
		}
		s, dropped := TruncateToChars(s, sub)
		if dropped > 0 {
			tr.TruncatedChunks++
			tr.TruncatedChars += dropped
		}
		summaries = append(summaries, s)
	}

	digest := "Summarised material (the corpus exceeded the context budget, so each " +
		"document was condensed; nothing was discarded):\n\n" + strings.Join(summaries, "\n\n---\n\n")

	rebuilt := []llm.Message{
		{Role: llm.RoleUser, Content: []llm.Block{{Type: llm.BlockText, Text: question}}},
		{Role: llm.RoleUser, Content: []llm.Block{{Type: llm.BlockText, Text: digest}}},
	}
	newAdmitted := len(digest)

	// Still over? Recurse — that is Layer 3.
	if b.Exceeded(newAdmitted) {
		return reduceTranscript(ctx, client, system, question, rebuilt, b, tr, log)
	}
	return rebuilt, newAdmitted, nil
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
		log.Debug("librarian: force-final-answer attempt 2 result",
			slog.Bool("answer_empty", answer == ""),
			slog.String("raw", reply2.RawResponse))
	}

	log.Debug("librarian: loop complete (force-final-answer)",
		slog.Bool("answer_empty", answer == ""),
		slog.String("answer_preview", truncate(answer, 200)))

	return answer, nil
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

var controlTokenRe = regexp.MustCompile(`<\|[^|]*\|>`)

// harmonyArtifactRes remove gpt-oss "harmony" commentary/analysis channel
// tool-call leaks from answer text, in ANY wrapper form. The same leak (the model
// emitting a commentary-channel tool call where a final answer was expected)
// surfaces with different delimiters depending on the serving backend's harmony
// parser: ollama's native parser renders it as a CJK 【…】 block, whereas
// llama.cpp / LM Studio leak the raw angle-bracket harmony tokens
// (<|channel|>commentary to=functions.…<|constrain|>json<|message|>{…}), and older
// captures show a [ … ] square-bracket form. The first fix matched only the CJK
// 【…】 delimiter and so left the other forms' residue behind after the <|…|> pass.
//
// Every pattern anchors on a signal that is structurally IMPOSSIBLE in ordinary
// prose from ANY model — the <|channel|> / <|…|> control token, the `to=functions`
// routing syntax, or a bracketed reference to one of the librarian's own dotted
// tool names — never on the bare English words "commentary" / "analysis". Those
// two words are ordinary prose (e.g. a non-gpt-oss model answering over a docs
// corpus can legitimately write "[analysis of the tradeoffs]" or a markdown
// reference link "[commentary]"), so matching a bracket merely because it *starts*
// with one of them would wrongly delete legitimate content. The stripping is
// applied unconditionally to every provider/model's output (see
// stripModelArtifacts, called from Librarian.Ask), so this precision is what makes
// leaving it broadly applied safe: it can only ever match a genuine harmony
// artifact, regardless of which model produced the text. Legitimate
// 【path】 / 【N†Lx-Ly】 citations and the plain word "commentary" are preserved.
//
// Coverage is complete for every real leak form enumerated in
// reports/2026-07-24-investigate-harmony-leak-origin-complete.md: each documented
// bracketed leak that carries a channel keyword ALSO carries `to=functions` and/or
// a <|…|> token, so anchoring on that syntax (not the keyword) loses no real leak.
var harmonyArtifactRes = []*regexp.Regexp{
	// 1. Angle-bracket harmony message on the commentary/analysis channel
	//    (optionally with its <|start|>assistant header). <|channel|> is a
	//    chat-template control token; the leak is trailing junk, removed to end.
	regexp.MustCompile(`(?s)\s*(?:<\|start\|>\s*assistant)?\s*<\|channel\|>\s*(?:commentary|analysis)\b.*$`),
	// 2. A 【…】 or […] block that CARRIES harmony routing/control syntax — a
	//    `to=functions` route or a <|…|> token — including an unterminated
	//    trailing one. Anchored on that prose-impossible syntax, NOT on the
	//    English keyword, so "[analysis of the tradeoffs]" (no routing) is kept.
	regexp.MustCompile(`\s*[【\[][^】\]]*(?:to=functions|<\|)[^】\]]*(?:[】\]]|$)`),
	// 3. A 【…】 or […] block that is a bare functions.<tool> reference to one of
	//    the librarian's own tools (the `【functions.search】` leak form). These
	//    exact dotted names are the harmony function namespace, not a file path —
	//    a real citation like 【src/functions.go】 does not start with
	//    `functions.` and is preserved.
	regexp.MustCompile(`\s*[【\[]\s*functions\.(?:search|read|list)\b[^】\]]*(?:[】\]]|$)`),
	// 4. Bare harmony routing to a function tool. `to=functions.<name>` is harmony
	//    syntax, never prose; strip it through its trailing json arguments.
	regexp.MustCompile(`(?s)\s*(?:commentary|analysis)?\s*to=functions\.\w+.*$`),
}

// harmonyPatternNames labels each harmonyArtifactRes pattern (index-aligned) for
// the strip-diagnostic WARN in Librarian.Ask, so a log records WHICH artifact form
// leaked — not merely that something was removed. Keep in sync with the slice above.
var harmonyPatternNames = []string{
	"angle-channel",   // 1
	"bracket-routing", // 2
	"bracket-func",    // 3
	"bare-routing",    // 4
}

// controlTokenPatternName labels the trailing controlTokenRe sweep in the same
// diagnostic.
const controlTokenPatternName = "control-token"

// artifactRemoval records that one strip pattern matched, and the substrings it
// removed, in the order the patterns are applied. It feeds the WARN diagnostic in
// Librarian.Ask: because content stripping is invisible to the tool caller (only
// RawAnswer keeps it), the log is the sole place a future debugger can see WHAT
// leaked and WHICH pattern caught it (the standing requirement from commit 767f614).
type artifactRemoval struct {
	Pattern string   // the pattern's diagnostic name (harmonyPatternNames / control-token)
	Removed []string // the substrings that pattern removed at its stage
}

// stripModelArtifacts removes gpt-oss harmony channel leaks and chat-template
// control tokens from an answer, returning the trimmed caller-facing text.
func stripModelArtifacts(answer string) string {
	s, _ := stripModelArtifactsReport(answer)
	return s
}

// stripModelArtifactsReport is stripModelArtifacts plus a per-pattern account of
// what was removed, IN APPLICATION ORDER. The harmony passes run first so each
// takes a whole artifact (brackets/tokens and the json inside it); the
// control-token pass then sweeps any standalone <|…|> that remains (e.g. a
// trailing <|end|>).
//
// Each pattern's matches are computed against the PROGRESSIVELY-STRIPPED text, not
// the raw answer, so the account never double-counts a span a broader earlier
// pattern already took (e.g. the angle-channel pass and the bare-routing pass both
// reach the end of the same leaked tail — accounted once, against the pass that
// actually removed it). That accuracy is what makes the WARN it feeds trustworthy
// for diagnosis.
func stripModelArtifactsReport(answer string) (string, []artifactRemoval) {
	s := answer
	var removals []artifactRemoval
	for i, re := range harmonyArtifactRes {
		if m := re.FindAllString(s, -1); len(m) > 0 {
			removals = append(removals, artifactRemoval{Pattern: harmonyPatternNames[i], Removed: m})
			s = re.ReplaceAllString(s, "")
		}
	}
	if m := controlTokenRe.FindAllString(s, -1); len(m) > 0 {
		removals = append(removals, artifactRemoval{Pattern: controlTokenPatternName, Removed: m})
		s = controlTokenRe.ReplaceAllString(s, "")
	}
	return strings.TrimSpace(s), removals
}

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
