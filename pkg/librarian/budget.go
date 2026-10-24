package librarian

import (
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/sopranoworks/shoka/pkg/librarian/llm"
)

// The context budget (2026-07-31 design). Before this, nothing in the librarian
// bounded what entered the model's context: MaxContextChars was computed every
// step, logged, and compared to nothing; search's caps applied only to its own
// auto-read and then handed the model a path list to fetch the rest through the
// uncapped read; and maxSteps bounded round-trips, not volume. Context grew as a
// fixed ~2,149 chars plus every admitted byte, exactly linear, with no ceiling —
// so a single large document was enough to exceed any window.
//
// The budget is the guarantee that replaces that. It is derived from the
// configured model's real window (never a constant), covers everything that
// occupies the window including the model's room to answer, and is enforced at
// ADMISSION — the point where a tool result would enter the transcript.

const (
	// DefaultWindowTokens is the fallback when the window is unknown. It is
	// ollama's own default num_ctx, and it is deliberately small: erring small
	// degrades an answer, erring large produces the empty answer this work exists
	// to prevent.
	DefaultWindowTokens = 4096

	// CharsPerToken is the approximation used throughout. The loop's existing
	// context accounting already reports approx_tokens as chars/4; this keeps the
	// budget on the same scale as the number it is compared against.
	CharsPerToken = 4

	// minOutputReserveTokens is the floor on the room left for the answer. A
	// budget spent entirely on input reproduces the empty answer by another route,
	// so the reserve is not optional.
	minOutputReserveTokens = 1024

	// outputReserveFraction is the proportional reserve, used when it exceeds the
	// floor — a larger window deserves a proportionally larger answer.
	outputReserveFraction = 0.15

	// minUsefulDocChars is the width below which admitting a document is pointless:
	// a 100-character fragment of a design document answers nothing, and sixty of
	// them answer nothing sixty times over. When the per-document share falls below
	// this, the material is STARVED — the count of relevant documents alone has
	// exhausted the budget before any content was admitted (irreducible case (c)) —
	// and the correct response is to escalate to summarisation or refuse, not to
	// admit a corpus of fragments and call it an answer.
	minUsefulDocChars = 200

	// stepScaffoldChars is the per-round-trip overhead the transcript carries
	// beyond the content itself (block framing, tool-use ids, role markers),
	// measured at roughly 20 chars per call plus a fixed base.
	stepScaffoldChars = 24
)

// BudgetSource records where the window figure came from, so a wrong budget can
// be diagnosed without guessing which layer supplied it.
type BudgetSource string

const (
	// SourceConfigured is librarian.context_tokens. On ollama's OpenAI-compatible
	// endpoint this is the ONLY reliable source: that endpoint ignores a
	// per-request num_ctx, so the window is governed server-side by
	// OLLAMA_CONTEXT_LENGTH or the Modelfile and Shoka can neither set nor read it.
	SourceConfigured BudgetSource = "configured"
	// SourceTable is the per-provider/model table of known windows.
	SourceTable BudgetSource = "table"
	// SourceProbed is a measured window (prefix-plateau probe).
	SourceProbed BudgetSource = "probed"
	// SourceFallback is DefaultWindowTokens — the window is unknown.
	SourceFallback BudgetSource = "fallback"
	// SourceCorrected is a window the BACKEND stated in an overflow error. It
	// outranks every derivation because it is the backend describing its own limit
	// rather than anyone estimating it.
	SourceCorrected BudgetSource = "corrected"
	// SourceFloor is the conservative per-kind floor, used until something better
	// arrives. Never a guessed number.
	SourceFloor BudgetSource = "floor"
	// SourceCeiling is a reported upper bound clamped to the floor — never adopted raw.
	SourceCeiling BudgetSource = "ceiling"
	// SourceAPI is the backend stating the RUNNING configuration's window — the
	// loaded runner's own number. Authoritative, and the only derivation that is
	// not provisional. It mirrors llm.WindowSourceAPI, which is what DeriveWindow
	// converts into this type.
	SourceAPI BudgetSource = "api"
	// SourceResting is where the budget STARTS when no step stated a window: the widest
	// documented chat window (llm.RestingWindowTokens), from which every correction
	// descends. It is not a claim that the backend serves that much.
	SourceResting BudgetSource = "resting"
	// SourceCapped is a window LOWERED BY EXPERIENCE: Shoka asked at a larger
	// budget, got no answer, asked again with less, and was answered. It is not a
	// claim about the backend's window — nothing here knows that number — only a
	// record of the largest budget at which this backend has actually answered.
	//
	// It can only ever lower a budget. A number a backend explicitly states
	// outranks it, because that is the backend describing itself rather than Shoka
	// describing its own experience.
	SourceCapped BudgetSource = "capped"
)

// Strategy is which admission layer the query ended up needing. `direct` is the
// overwhelming majority and costs exactly what it cost before the budget existed.
type Strategy string

const (
	StrategyDirect    Strategy = "direct"    // everything fit; no extra model calls
	StrategyTightened Strategy = "tightened" // Layer 1: material was capped or truncated
	StrategyReduced   Strategy = "reduced"   // Layer 2/3: summarised to fit
	StrategyRefused   Strategy = "refused"   // Layer 3 exhausted: the question is too broad
)

// Budget is the admission bound for one query. The zero value is unusable; build
// it with NewBudget.
type Budget struct {
	// WindowTokens is the model's context window, in tokens.
	WindowTokens int
	// Source records how WindowTokens was obtained.
	Source BudgetSource
	// ReserveChars is the room held back for the model's answer.
	ReserveChars int
	// FixedChars is everything that occupies the window regardless of what is
	// admitted: the system prompt, the tool schemas and the question.
	FixedChars int
	// AdmissibleChars is what remains for retrieved material. This is the number
	// admission is checked against.
	AdmissibleChars int
}

// NewBudget derives the admission bound. fixedChars is the system prompt plus the
// serialized tool schemas plus the question — everything present before any
// material is admitted.
//
// A window too small to hold its own fixed cost yields AdmissibleChars 0, which is
// honest: nothing can be admitted, and the caller will refuse rather than silently
// overflow.
func NewBudget(windowTokens int, source BudgetSource, fixedChars int) Budget {
	if windowTokens <= 0 {
		windowTokens, source = DefaultWindowTokens, SourceFallback
	}
	windowChars := windowTokens * CharsPerToken

	reserve := minOutputReserveTokens * CharsPerToken
	if p := int(float64(windowChars) * outputReserveFraction); p > reserve {
		reserve = p
	}
	// A reserve must never consume the whole window; on a very small window keep
	// at least half for input so the budget is not vacuous.
	if reserve > windowChars/2 {
		reserve = windowChars / 2
	}

	admissible := windowChars - reserve - fixedChars
	if admissible < 0 {
		admissible = 0
	}
	return Budget{
		WindowTokens:    windowTokens,
		Source:          source,
		ReserveChars:    reserve,
		FixedChars:      fixedChars,
		AdmissibleChars: admissible,
	}
}

// PerDocChars is Layer 1's fair share: what one document may occupy when `docs`
// documents remain to be admitted and `admitted` chars are already spent.
//
// The share is computed over the documents in hand rather than over the whole
// future, because the future is unknown; a step that admits fewer documents than
// its share allows simply leaves the remainder for later steps.
func (b Budget) PerDocChars(admitted, docs int) int {
	if docs <= 0 {
		docs = 1
	}
	remaining := b.AdmissibleChars - admitted
	if remaining <= 0 {
		return 0
	}
	return remaining / docs
}

// Exceeded reports whether the admitted total has spent the budget.
func (b Budget) Exceeded(admitted int) bool { return admitted >= b.AdmissibleChars }

// Starved reports whether a per-document share is too narrow to be worth
// admitting. See minUsefulDocChars: this is how irreducible case (c) is detected
// before it silently produces an answer built from fragments.
func (b Budget) Starved(perDoc int) bool { return perDoc > 0 && perDoc < minUsefulDocChars }

// BudgetedCorpus is an OPTIONAL capability a Corpus may implement to be told how
// much one document may occupy. The loop calls it before each step so the corpus
// can select within the cap (Layer 1) instead of returning everything relevant and
// leaving admission to cut what does not fit.
//
// It is optional on purpose: a corpus that does not implement it still works, and
// the bound still holds, because the guarantee lives at the admission point rather
// than here.
type BudgetedCorpus interface {
	SetReadBudget(maxChars int)
}

// windowSpec is how a resolved window travels from the Librarian into the loop.
type windowSpec struct {
	tokens int
	source BudgetSource
}

// Fingerprint identifies the inputs that DETERMINE the window: the provider, the
// endpoint and the model. Any of the three can change at runtime — the Settings
// page edits base_url today — and each changes the answer, so a window derived for
// one fingerprint is meaningless under another.
//
// It is comparison-only, in the BuildConditions style but without its persistence
// machinery: that pattern guards an expensive rebuild, this guards a cheap
// re-derivation.
type Fingerprint struct {
	Provider string
	BaseURL  string
	Model    string
}

// Floor is the conservative window to use when nothing has answered yet, or when
// the derivation failed. It depends on the KIND of backend, which is why the
// universal 4096 that preceded it was wrong: right for a bare local runtime, and
// punitive for a hosted model that would then summarise constantly for no reason.
func (f Fingerprint) Floor() int {
	if strings.TrimSpace(f.BaseURL) != "" {
		// A local runtime. 4096 survives here alone — it is ollama's own documented
		// default, and a local server genuinely may be serving that little.
		return llm.FloorLocal
	}
	if n, ok := llm.ManagedWindow(f.Model); ok {
		return n
	}
	return llm.FloorManaged
}

// TruncationMarker is appended to material cut by TruncateToChars. It is inline
// and visible to the model on purpose: an answer built from truncated input must
// not be indistinguishable from one built from the whole.
const TruncationMarker = "\n[… truncated %d chars …]"

// TruncateToChars bounds s to at most maxChars characters and returns the result
// with the number of characters dropped. It is the character-level primitive the
// admission path needs and that the chunking layer deliberately does not provide:
// internal/chunking's subSplit stops at newline boundaries and keeps an
// over-budget single line whole ("Keep it whole rather than lose it"), which is
// correct for INDEXING — where a chunk is a unit of retrieval, not of context —
// and unusable for admission, where the piece must fit or the query fails.
//
// It is the answer to the irreducible case of a chunk larger than the entire
// budget, where no sub-split boundary exists: no headings, no paragraphs,
// possibly no newlines. Refusing would lose the document entirely; summarising it
// first requires feeding the model the very thing that does not fit. Truncating
// preserves the beginning and is honest about the loss.
//
// The cut is made on a RUNE boundary, never mid-character, so the result is always
// valid UTF-8. Byte-level truncation of multi-byte text produces replacement
// characters and, in a JSON tool result, can produce an invalid encoding.
//
// maxChars <= 0 drops everything and reports the full length.
func TruncateToChars(s string, maxChars int) (string, int) {
	n := utf8.RuneCountInString(s)
	if maxChars >= n {
		return s, 0
	}
	if maxChars <= 0 {
		return "", n
	}
	// Walk to the maxChars'th rune boundary.
	cut := len(s)
	count := 0
	for i := range s {
		if count == maxChars {
			cut = i
			break
		}
		count++
	}
	dropped := n - maxChars
	return s[:cut] + fmt.Sprintf(TruncationMarker, dropped), dropped
}

// DroppedMarker is substituted for a document that could not be admitted at all.
// It names the path so the model — and the reader of the answer — can tell that a
// specific document exists and was not read.
func DroppedMarker(path string) string {
	return fmt.Sprintf("[… %s omitted: the context budget for this query is exhausted …]", path)
}

// RefusalMessage is Layer 3's answer when even summarisation cannot fit the
// material. A refusal is a correct answer when the question genuinely is too broad
// for the corpus — provided it says so and names what to narrow.
func RefusalMessage(docs int, b Budget) string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "This question matches too much of the corpus to answer in one pass: ")
	fmt.Fprintf(&sb, "%d documents were relevant, and even after summarising them the material ", docs)
	fmt.Fprintf(&sb, "exceeds the model's context window (%d tokens, budget source %q).\n\n",
		b.WindowTokens, b.Source)
	sb.WriteString("Narrow the question — by subject, by directory, or by date range — and ask again. ")
	sb.WriteString("Nothing was omitted silently: no answer was synthesised from partial material.")
	return sb.String()
}
