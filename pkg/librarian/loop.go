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
}

// runLoop drives the agentic tool-call loop: send the running conversation +
// the tool defs; if the reply has tool_use blocks, dispatch each through its
// guard-wrapped tool and feed the tool_result blocks back; stop at a final text
// answer or when maxSteps round-trips are spent.
func runLoop(ctx context.Context, client llm.Client, system, question string, tools []tool, maxSteps int, log *slog.Logger) (string, []ToolCall, loopTrace, error) {
	byName := make(map[string]tool, len(tools))
	defs := make([]llm.ToolDef, 0, len(tools))
	for _, t := range tools {
		byName[t.def.Name] = t
		defs = append(defs, t.def)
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

		// Dispatch every tool_use and feed the results back.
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
			resultBlocks = append(resultBlocks, llm.Block{
				Type:      llm.BlockToolResult,
				ToolUseID: tu.ID,
				Content:   res.content,
				IsError:   res.isError,
			})
		}
		messages = append(messages, llm.Message{Role: llm.RoleUser, Content: resultBlocks})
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
