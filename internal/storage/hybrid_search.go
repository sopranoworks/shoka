package storage

import (
	"context"
	"errors"
	"log/slog"

	"github.com/sopranoworks/shoka/pkg/search"
)

// Answer is what a search ANSWERS: the rows, the query's term coverage, and whether the
// answer stopped rather than ended. It is search.R, under the name this package's callers
// read it by.
//
// It is made by the set (search.C.MakeResult), takes nothing, and is the whole of what
// the path produces. Nothing here assembles a row, joins by path, re-sorts, trims or
// counts.
type Answer = search.R

// emptyHybridNotice is what an undegraded hybrid answer with no rows says. One sentence,
// stating what happened: both derivations ran, neither returned a row.
//
// CORRECTED 2026-09-11 (open.md item EI): said "all of the query's words" until this date,
// which is the conjunction's sentence and the term half is the union, not the conjunction
// (open.md items DT, DU — still open, and not what this sentence describes either way). Under
// the union an empty term half means no document contains ANY of the query's words, which is
// what the sentence now says; it is unaffected by whichever of DT/DU is eventually decided,
// because the union is what runs today.
const emptyHybridNotice = "No document contains any of the query's words, and none resembled the query closely enough to return."

// HybridSearchResult is the result of a hybrid (lexical + semantic) search_files call.
//
// # It is the ANSWER, plus what only the door knows
//
// Matches, Terms and Truncated are promoted from the embedded Answer, so every consumer
// reads them exactly as it did before. What is not in the Answer is this pair:
//
//   - Degraded is true when semantic search was requested but the embedding backend, the
//     classifier or the chunk index was unavailable — Matches are then the exact and term
//     matches only, with no Similarity attached, so the tool never becomes unusable when
//     the LLM backend is down.
//   - Notice is the human-facing reason for that.
//
// Neither is a fact about the answer's CONTENT. Both are facts about which derivation
// ran, and the door is what chose: the path's own material cannot tell a corpus with no
// embedder from one whose backend was unreachable, and the "still building" case is a
// property of this store's migration state and of no question. So they are the door's,
// they sit beside the answer rather than inside it, and the split is visible in the type
// rather than argued in a comment somewhere.
type HybridSearchResult struct {
	Answer
	Degraded bool
	Notice   string
	// Cause is the derivation's own error behind a degrade, carried from where it is
	// known (this function's own switch) rather than re-derived — nil whenever
	// Degraded is false. It is not serialised to the MCP surface (item CK): a cause
	// can carry an endpoint's URL and body, and whether that belongs on the wire is a
	// separate decision from whether an in-process reader (a reach probe, a trial
	// record) can see it at all, which is what not carrying it cost until now.
	Cause error
	// Unindexed is how many of this project's documents the chunk index does not hold,
	// as of the pass that last concluded. Zero is a whole index, and it is also what a
	// project whose first build has not finished reports — that state is Degraded's
	// still-building notice, which is a different sentence and is deliberately not
	// merged with this one.
	//
	// # It is not Degraded, and that is the decision
	//
	// Folding a short corpus into Degraded is the same move noteJudgeOutcome refused for a
	// ranking judge's refusal, and it is wrong for the same reason: that field means A
	// DERIVATION DID NOT RUN, and here the meaning derivation ran — over an index missing
	// a document. Against the readers Degraded actually has (checked 2026-09-02, not
	// carried from the earlier argument, two of whose three consumers have since stopped
	// reading it):
	//
	//   - internal/tools.searchFiles puts Degraded and Notice on the wire, and every
	//     notice this door can write ends "returning exact and term matches only" —
	//     false of an answer whose term and meaning halves both ran and fused. A client
	//     told that would re-ask a question that was answered.
	//   - internal/librariansrc.Corpus logs it beside a search, where "degraded" would
	//     name a derivation that in fact ran.
	//
	// And the reader it would REACH is the reason it must not be folded: the still-building
	// notice is the one Degraded condition that is also about the index rather than about a
	// derivation, and it says "results are partial" of an index that is still filling.
	// "Partial and filling" and "as whole as it will get, and short" are different
	// sentences, and a caller that waits on the first would wait forever on the second.
	//
	// The librarian's coverage check (since removed, with the not-found detection it fed)
	// did not read it either: it keyed on TermCoverage.Known from 2026-08-28, so a short
	// index could not blind it the way the old fold did. That was the state of the
	// consumers, not an argument for folding.
	//
	// # And it is not derived here
	//
	// The store counts it where a sweep pass concludes (FSGitStorage.VectorUnindexed) and
	// this reads it. A door that counted the corpus against the index itself would be the
	// second derivation manifest/never.md's *Shape* forbids — and it would be counting,
	// per query, what the sweep already knows.
	Unindexed int
}

// SearchFilesHybrid is the DOOR. It receives a request and raises a question; that is
// all the door does.
//
// Everything after the question is raised takes the question. No stage below takes a
// namespace, a project name or a resolved directory: the field the question opened
// holds the corpus, the corpus was bound to this project before the question existed,
// and search.Corpus is the interface that says so — read it and every method takes a Q.
//
// # The order things happen in
//
//	the door raises Q  →  Q opens its field  →  Q, within that field, selects and
//	                                            makes the candidates
//
// # The answer is made of candidates
//
// One set — the ranking, then every document only the substring walk found (C.Then) —
// walked once, one row per candidate. Each row's document, position and excerpt are the
// candidate's own, because a candidate carries the words at the position it names; each
// row's two numbers and its provenance are asked of the retrievals that measured them,
// because what a retrieval measured is the retrieval's business and a candidate holds
// one evaluation.
//
// Nothing is joined and nothing is accumulated on the side. The untruncated BM25 score
// map (`lex`), the position projected into a second map (`lexAt`), the walk's rows
// looked up in the term derivation's set by path (Holds, then Evaluation), and the map
// from path to row that the ordering consulted per comparison are all gone.
//
// # The three derivations
//
//	ToCexact : Q ⇒ C  =  Phrase(Q)
//	ToClex   : Q ⇒ C  =  BM25(Q)
//	ToCvec   : Q ⇒ C  =  RRF( MMR( Cosine(Q', D) ), MMR( Q.ToClex ) )
//
// All three are seated, and the numbers say different things: the first bounds the
// ANSWER (search.PhraseSeats — the caller's `limit` may not touch it, so the ceiling is
// the answer's own readable size, and reaching it is REPORTED), the other two bound a
// POOL, because a fusion needs to see both axes' evidence before deciding.
//
// Both return the same C. A question whose phrase could not be embedded — no embedder
// configured, or a backend that would not answer — is ToClex's, which is a whole
// derivation and not a damaged ToCvec; that distinction is the one 8cb435c lost, and
// it is now the difference between calling one function and calling the other.
//
// It DEGRADES, never fails: an absent embedder, an unreachable one and an unreadable
// index each return the term derivation's answer with Degraded=true and a Notice.
//
// # It takes no band, and that is the decision (2026-09-04, open.md BB)
//
// It carried one for a day. `search_files` RETURNS ROWS: the caller sees every row it
// gets, with the row's own two numbers and its provenance, and decides for itself what
// to open. A caller who has been handed all of that needs nothing from the product to
// help it ignore a weak row, and a band in front of it removes rows that caller could
// have judged. Where a floor decides something a reader cannot see is
// `ask_the_librarian`, whose caller is handed passages without their scores or provenance,
// and that is the door the band moved to.
//
// It asked at search.BandNormal from 2026-09-04, the value the retired
// defaultMinSimilarity carried, on the reasoning that nothing about the answer changed
// when the parameter left. That reasoning is about CONTINUITY and never engaged the
// argument two paragraphs up.
//
// # It asks at BandLoose instead, decided 2026-09-12 (open.md item BC)
//
// Applied to its own conclusion: a caller who sees every row and can judge it needs
// nothing excluded before it gets a chance to look, so this door now asks as loose as
// meaning retrieval goes; `limit` and the seats are this caller's own cut, exactly as
// they always were for the substring and term halves. Nothing changes about what those
// two halves return — only the meaning half's gathering widens, so a
// semantically-related-but-weak candidate that BandNormal excluded before fusion can
// now reach this caller's rows for it to judge.
func (s *FSGitStorage) SearchFilesHybrid(ctx context.Context, namespace, projectName, query, searchIn string, limit int, from, to string) (HybridSearchResult, error) {
	return s.searchHybrid(ctx, namespace, projectName, query, searchIn, limit, from, to, search.BandLoose, false, 0, nil)
}

// SearchFilesHybridAtBand is SearchFilesHybrid with the band exposed, added 2026-09-12
// (open.md item BC) for the one caller that needs to isolate a specific band's
// behaviour rather than take the door's own default: internal/librariansrc/libbench's
// TestDroppingLand_ARefusedSeatIsWhatTheAnswerSays constructs a corpus where the term
// half overflows and the meaning half does not, a separation BandLoose (this door's own
// default) makes unconstructible for any corpus large enough to overflow the term half,
// since Loose admits every document a vector was ever stored for. No production caller
// uses this; it exists so a test that needs "additions-only" semantics (not
// SearchFilesForAnswer's answer-bounding ones) at a band OTHER than this door's default
// does not have to reach past the package boundary for an unexported method.
func (s *FSGitStorage) SearchFilesHybridAtBand(ctx context.Context, namespace, projectName, query, searchIn string, limit int, from, to string, band search.Band) (HybridSearchResult, error) {
	return s.searchHybrid(ctx, namespace, projectName, query, searchIn, limit, from, to, band, false, 0, nil)
}

// SearchFilesForAnswer is SearchFilesHybrid for a caller whose `limit` bounds the whole
// ANSWER rather than the additions alone — ask_the_librarian, whose caller is handed a
// bounded set of passages rather than rows it can page through.
//
// It is the same door, the same question, the same corpus and the same ranking; the one
// difference is what the number bounds, and it is carried into the question
// (search.Q.BoundingTheAnswer) rather than applied to the answer afterwards. That
// afterwards is what this replaces: the librarian's adapter used to cut the rows it
// received, and a cut that also has to keep the newest document is a decision about what
// an answer offers taken outside the derivation that decided the rest of it.
//
// The contract is untouched. Clause search-superset is about search_files
// (docs/contracts/mcp-v1.md#clause-search-superset) and search_files still reaches this through
// SearchFilesHybrid, which bounds additions only.
//
// # It also says how many rows the caller will READ
//
// `places` is how many of the answer's rows this caller returns with the text found in the
// document (status read), and `alreadyRead` is what it has returned that way already. Both are carried
// into the QUESTION (search.Q.Reading) and the answer comes back saying which rows those
// places go to (search.R.Reading).
//
// They are here rather than in the caller because the choice needs two things that never
// cross this boundary — which documents the judge promoted, and what the meaning retrieval
// measured across the whole answer — and a caller choosing without them was measurably
// choosing wrongly. See search.C.reading. A caller that reads nothing passes 0 and is told
// nothing.
//
// # The band is this door's, and it is the caller's (2026-09-04, open.md BB)
//
// `band` is how far from the question a document may sit and still be gathered by the
// meaning half (search.Band). It is a parameter HERE and nowhere else on the product's
// surface, and the reason is what this door's caller sees: `search_files` hands its caller
// rows to judge, so a floor there only removes material the caller could have looked at;
// this tool's caller gets passages in the judge's order without their scores or
// provenance, so it cannot tell that a weak candidate was in the set, or that a good one
// was not. A caller who wants the judge to see
// everything the index holds says BandLoose; a caller who wants a narrow gathering says
// BandStrong; and the choice is theirs because it is theirs to live with.
//
// It arrives PARSED, as search.Band, because the word was refused or accepted at the MCP
// door (internal/tools.AskTheLibrarianHandler): a typo is a bad request, not a search.
//
// # The zero value is normal, and that is answered rather than inherited
//
// search.Band's zero is BandNormal (Q.AtBand), so a caller that names no band searches
// at the value the retired floor carried. That is a DECISION and not a leftover, and it
// closes open.md AZ. What the caller cannot see is an argument for giving
// the caller the choice — it is not an argument about which way the choice falls when
// nobody makes it. Not seeing the rows does not mean wanting more of them: a wider
// gathering spends the judge's pool and the caller's reading on material nobody asked
// for, and a caller who wants that spends one word to say so. Normal also keeps the
// parameter meaning the same thing at every door, so "a request that says nothing is a
// request at normal" is one rule rather than one rule per tool. The bench's reach tables
// were measured under this floor and are read on this band unchanged.
func (s *FSGitStorage) SearchFilesForAnswer(ctx context.Context, namespace, projectName, query, searchIn string, limit int, from, to string, band search.Band, places int, alreadyRead []string) (HybridSearchResult, error) {
	return s.searchHybrid(ctx, namespace, projectName, query, searchIn, limit, from, to, band, true, places, alreadyRead)
}

// noteJudgeOutcome is what the path does with search.RerankOutcome, and it is the whole
// of what anything does with it.
//
// # It is not this answer's Degraded, and that is the decision
//
// The obvious move is to fold a judge refusal into HybridSearchResult.Degraded, and it is
// wrong. That field means A DERIVATION DID NOT RUN, so recall is reduced; a judge refusal
// means the order within the judge's pool is the fusion's, over exactly the same
// documents. Three callers read Degraded and each one would be made WRONG by the fold:
//
//   - internal/tools.searchFiles puts Degraded and Notice straight into the MCP response,
//     where every notice this door can write ends "returning exact and term matches only"
//     — a false statement about an answer whose two halves both ran and fused.
//   - internal/librariansrc.coverageOf DISCARDS the term coverage when degraded. On a
//     judge refusal that coverage is fully known and wholly unaffected, so the fold would
//     blind the librarian to which of its terms exist in the corpus because a rerank
//     endpoint hiccuped.
//   - libbench's two runners DROP the measurement row when degraded, which would silently
//     delete a benchmark row whose answer is perfectly measurable.
//
// CORRECTED 2026-09-02: two of those three consumers no longer read this field, and the
// list is left standing rather than edited away because it is the argument's record and
// because the DECISION it reached is unchanged. `internal/librariansrc.coverageOf` was
// itself fixed on 2026-08-28 — it keys on TermCoverage.Known now, which is the property it
// always meant (its own doc records that), and `TestCoverageOf_UnmeasuredIsUnknownNotUncovered`
// is the pin — and libbench's runners read Known with it. (coverageOf has since been
// removed together with the not-found detection it fed.) So the readers of Degraded today
// are `internal/tools.searchFiles`, on the wire, and one log field in
// `internal/librariansrc.Corpus`. What still decides this is the FIRST bullet and the
// field's own meaning: the notices all end "returning exact and term matches only", which
// is false of an answer whose halves both ran. The same reasoning, on the same field,
// decided that a SHORT INDEX is not this field either — see HybridSearchResult.Unindexed.
//
// # And nothing new is carried instead
//
// Nothing is left over to carry. In the judge-refused case and the no-judge case the
// answer's content is identical — same documents, same count, same rows, same provenance,
// the same Similarity, Lexical, Terms, Truncated and Spread — and the one thing that does
// differ, WHICH candidates the judge promoted, is consumed inside the set (search.C.reading)
// before the answer is made. A field for it would have no reader but a test.
//
// # So it is said where an operator reads it, at the level the fact deserves
//
// A degrade is a Warn: a judge that was configured and stopped answering is an
// operational fault, and Debug is not where a fault goes. An ask that succeeded is a
// Debug: routine, and previously dropped entirely — Calls was the half of the outcome
// nothing read. Neither is silence, and silence covers the three states that are not
// faults: no judge installed, a verdict-cache hit, and fewer than two candidates to
// reorder.
//
// The complement is not here because it is not a search's fact: whether a judge was
// CONFIGURED AT ALL is answered once, at wiring time, by cmd/shoka. Together those two
// are the sentence search.RerankOutcome's own doc asks for — a judge that silently
// stopped answering must not look like one that was never configured.
func (s *FSGitStorage) noteJudgeOutcome(outcome search.RerankOutcome, query, corpus string) {
	switch {
	case outcome.Degraded > 0:
		s.log().Warn("hybrid search: the ranking judge would not answer, keeping the fused order",
			slog.String("query", query), slog.String("corpus", corpus),
			slog.Int("calls", outcome.Calls), slog.Int("degraded", outcome.Degraded),
			slog.String("error", outcome.Err.Error()))
	case outcome.Calls > 0:
		s.log().Debug("hybrid search: the ranking judge answered",
			slog.String("query", query), slog.String("corpus", corpus),
			slog.Int("calls", outcome.Calls))
	}
}

func (s *FSGitStorage) searchHybrid(ctx context.Context, namespace, projectName, query, searchIn string, limit int, from, to string, band search.Band, boundAnswer bool, places int, alreadyRead []string) (HybridSearchResult, error) {
	// The band arrives PARSED. It is a caller's word — "strong", "normal", "loose" —
	// and the door that took the word is the one that refused a fourth
	// (internal/tools.AskTheLibrarianHandler, search.ParseBand), so a band that reaches
	// here is one of the three and nothing here can default a typo into a search.
	//
	// The corpus is bound here and resolved when Ask opens the field. This is the
	// last line that names a project.
	corpus := s.corpusFor(namespace, projectName)
	q, err := search.Ask(corpus, query, searchIn, search.ModeHybrid, limit, from, to)
	if err != nil {
		return HybridSearchResult{}, err
	}
	q = q.AtBand(band)
	if boundAnswer {
		q = q.BoundingTheAnswer()
	}
	if places > 0 {
		q = q.Reading(places, alreadyRead)
	}

	// The derivation. ToCvec contains ToClex, so on the ordinary path the term
	// retrieval runs inside it, with the question that carries its embedding.
	ranked, outcome, derr := q.ToCvec(ctx)
	// The judge's outcome, consumed at the seam it arrives at — unconditionally, and
	// before anything is decided about the answer, so no arm of what follows can route
	// past it. noteJudgeOutcome is the whole of what anything does with it, and says
	// why none of it reaches the caller.
	s.noteJudgeOutcome(outcome, query, q.Corpus().String())
	degraded, notice := false, ""
	var cause error
	switch {
	case derr == nil:
		// Nothing. The judge is spent above and is deliberately not this answer's
		// Degraded: that field means a derivation did not run.
	case errors.Is(derr, search.ErrNotEmbedded), errors.Is(derr, search.ErrNotRetrieved):
		// The question is the term derivation's, which is a whole derivation and not
		// a damaged ToCvec. Running it here is running the other one, not repairing
		// this one.
		ranked, err = q.ToClex()
		if err != nil {
			return HybridSearchResult{}, err
		}
		degraded = true
		// Carried from where it is known, never re-derived (item CK) — nil when
		// !VectorConfigured, since that is a configuration fact and not a cause.
		if s.VectorConfigured() {
			cause = derr
		}
		var held *embedderHeldError
		switch {
		case errors.Is(derr, search.ErrNotRetrieved):
			notice = "Semantic search index could not be read; returning exact and term matches only."
		case !s.VectorConfigured():
			notice = "Semantic search is not configured; returning exact and term matches only."
		case errors.As(derr, &held):
			// The pool already knew, before this search ever asked — named rather
			// than a generic notice (item DN).
			notice = "Semantic search backend is unavailable (" + held.cause.Error() + "); returning exact and term matches only."
		default:
			notice = "Semantic search backend is unavailable; returning exact and term matches only."
		}
	default:
		return HybridSearchResult{}, derr
	}

	// The substring walk, which is a derivation like the other two and whose candidates
	// the contract bounds by nothing.
	exact, err := q.ToCexact()
	if err != nil {
		return HybridSearchResult{}, err
	}

	// One set: the ranking, then every document the walk found that it does not
	// already hold. The gate's duplicate rule is the merge, so nothing here joins two
	// lists by path — which is what the door used to do, twice, with a map of its own.
	held, err := ranked.Then(exact)
	if err != nil {
		return HybridSearchResult{}, err
	}

	// The answer is the SET's, made by it, taking nothing. Everything it needs it has:
	// the candidates and their order, the ranking's own length (C.Then wrote it), the
	// field's limit, the field's corpus for what the retrievals found, and its own cut
	// mark — which carries every derivation's overflow, the ranked halves' included:
	// a candidate that ranked outside a half's seats is the same fact as a substring
	// walk stopping short, and C.Then inherits it from either side (it used to take it
	// only from a side whose seats bound an ANSWER, which left a half's overflow with
	// no route to a reader at all).
	res := HybridSearchResult{
		Answer:   held.MakeResult(),
		Degraded: degraded,
		Notice:   notice,
		Cause:    cause,
	}
	// During migration a project's chunk index may be incomplete: results are partial
	// (whatever is built so far). Flag it so the caller knows recall is reduced;
	// mode:"exact" is unaffected and the exact matches are always full.
	if !res.Degraded && !s.vectorProjectReady(namespace, projectName) {
		res.Degraded = true
		res.Notice = "Semantic index is still building; results are partial."
	}
	// AN EMPTY ANSWER STATES ITSELF (2026-09-09, docs/contracts/mcp-v1.md
	// clause-search-empty-hybrid). `exact` has said so since 2026-07-26
	// (internal/tools/discovery.go); hybrid said nothing, because until the term half
	// could return nothing an empty hybrid answer was not a state this door really
	// produced. It is now, and the not-found predicate that used to stand in for it is
	// deleted (pkg/librarian/coverage.go).
	//
	// Only when Degraded is FALSE. A degraded empty answer is empty because a half did
	// not run, and telling that caller "nothing resembled it" would be false; the degrade
	// sentence keeps the field, exactly as it does above. It says what is true and it is
	// not a verdict: not "searched and not found", and no statement about what the
	// project contains.
	if !res.Degraded && len(res.Matches) == 0 {
		res.Notice = emptyHybridNotice
	}
	// What the last concluded pass left. Read, never derived — and read whatever Degraded
	// says, because the two are different facts: an answer can be degraded over a whole
	// index (the backend was unreachable) and undegraded over a short one (a document
	// could not be embedded, and everything else ranked normally).
	res.Unindexed, _ = s.VectorUnindexed(namespace, projectName)
	return res, nil
}
