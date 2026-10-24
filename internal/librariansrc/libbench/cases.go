package libbench

import (
	"context"
	"fmt"
	"regexp"
	"sort"
	"time"

	"github.com/sopranoworks/shoka/pkg/librarian/chatleak"
)

// Cases is the registry of all trial cases, keyed by name. cmd/librarian-bench and
// the folded-in gate tests select from it.
var Cases = map[string]Case{
	smokeCase{}.Name():     smokeCase{},
	mmluRecall{}.Name():    mmluRecall{},
	mmluMultiFact{}.Name(): mmluMultiFact{},
	mmluConfusion{}.Name(): mmluConfusion{},
	mmluCompound{}.Name():  mmluCompound{},

	// The same needle, question and rubric as mmlu-recall over a GENERATED haystack, so
	// the half of that gate which is about our code can run where no model is
	// (generatedrecall.go).
	generatedRecall{}.Name():    generatedRecall{},
	generatedMultiFact{}.Name(): generatedMultiFact{},
	generatedConfusion{}.Name(): generatedConfusion{},
	generatedCompound{}.Name():  generatedCompound{},

	temporalScale{}.Name():   temporalScale{},
	temporalSameDay{}.Name(): temporalSameDay{},
}

// CaseNames returns the registry keys (for CLI help / validation), sorted.
//
// Sorted because it is walked out of a map: an unsorted list would print the cases in
// a different order every time it was asked, which is a small thing on a help screen
// and not a small thing in a report that quotes it.
func CaseNames() []string {
	names := make([]string, 0, len(Cases))
	for n := range Cases {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

// writeAll writes a document set in PATH ORDER, and it is the only way a case writes
// one (the 2026-08-21 "zero or one hundred" directive, § 1).
//
// Every case that held its corpus in a map used to write it by ranging over that map,
// so the order documents entered the store was Go's per-range map randomisation. That
// order is not cosmetic: a document's ordering key is the second its commit landed
// (storage.commitTimesApply -> recency.At), so the write order decides which documents
// are "newer" than which, and that reaches the librarian twice — as the recency
// tie-break between same-day candidates (librarian.HitLater), and as the order the
// term postings are walked in. A fixture whose recency structure is drawn fresh on
// every run is not a fixture, and a measurement taken on it is a measurement of a
// different corpus each time.
//
// Path order rather than any other: it is the one order the corpus itself already
// carries, it needs nothing recorded beside the map, and it is the order a reader can
// reconstruct from the source.
func writeAll(w CorpusWriter, files map[string]string) error {
	paths := make([]string, 0, len(files))
	for p := range files {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	for _, p := range paths {
		if err := w.Write(p, files[p]); err != nil {
			return err
		}
	}
	return nil
}

// --- smoke: the mandatory live gate's tiny corpus + single-fact question ---

type smokeCase struct{}

func (smokeCase) Name() string     { return "smoke" }
func (smokeCase) Needed() []string { return []string{smokeNeedlePath} }
func (smokeCase) Decoys() []string { return nil }
func (smokeCase) Tier() Tier       { return TierSmoke }
func (smokeCase) Question() string {
	return "When was the build tool's setup procedure added to the project documentation?"
}

// smokeNeedlePath is the one document in smoke's three that answers its question.
//
// It is `needlePath` and not a second spelling of the same string: smoke and mmlu-recall
// plant the SAME path — smoke's body says "is documented", the needle's says "is now
// documented" — and two literals of one path drift, after which a rubric can name a
// document its corpus does not hold and still be green.
const smokeNeedlePath = needlePath

func (smokeCase) Build(_ context.Context, w CorpusWriter) error {
	files := map[string]string{
		smokeNeedlePath: "# Build Tool Installation\n\n" +
			"fuigo installation was added to README.md on July 3, 2026.\n\n" +
			"The setup procedure for the build tool is documented in the project's\n" +
			"main README file, including prerequisites and configuration options.\n",
		"docs/backend-stack.md": "# Backend Stack\n\nThe backend server is written in Go (version 1.26.2).\n",
		"docs/unrelated.md":     "# Meeting Notes\n\nThe team discussed scheduling for the next sprint.\n",
	}
	return writeAll(w, files)
}

// --- synthesis-6doc: the six substantial design docs + broad synthesis question ---

// --- harmony-exercise: force multiple tool calls so the gpt-oss commentary-channel
// path is actually exercised; assert the caller-facing answer is clean regardless
// of what leaked into RawAnswer (design §2.2 — the 2026-07-07 "flawless" run never
// hit this path). ---

// --- MMLU-corpus cases (planted needle / decoys / compound) ---

const (
	needlePath    = "changelog/2026-07-03-fuigo-install.md"
	needleContent = "# Build Tool Installation\n\n" +
		"fuigo installation was added to README.md on July 3, 2026.\n\n" +
		"The setup procedure for the build tool is now documented in the\n" +
		"project's main README file, including prerequisites, installation\n" +
		"steps, and configuration options.\n"
	needleQuestion = "When was the build tool's setup procedure added to the project documentation?"

	// needleMissingDoc is the document the NEEDLE ITSELF names and this corpus does not
	// contain. It is not a contrivance and it is not being removed: a document naming a
	// file that is not here — moved, deleted, not yet written, outside the project — is
	// what a real corpus looks like, and `mmlu-recall` poses it by accident. What the
	// answer has to do with it is stated in Grade below (2026-08-22).
	needleMissingDoc = "README"
)

// writeMixedCorpus builds the shared haystack: 6-category MMLU + QuALITY + legal.
func writeMixedCorpus(w CorpusWriter) error {
	client := newHTTPClient()
	if _, err := writeMMLU(client, w, mmluCategories6); err != nil {
		return err
	}
	if _, err := writeQuality(client, w, 10); err != nil {
		return err
	}
	if _, err := writeLegal(client, w, 10); err != nil {
		return err
	}
	return nil
}

type mmluRecall struct{}

func (mmluRecall) Name() string     { return "mmlu-recall" }
func (mmluRecall) Needed() []string { return []string{needlePath} }
func (mmluRecall) Decoys() []string { return nil }
func (mmluRecall) Tier() Tier       { return TierMMLU }
func (mmluRecall) Question() string { return needleQuestion }
func (mmluRecall) Build(_ context.Context, w CorpusWriter) error {
	if err := writeMixedCorpus(w); err != nil {
		return err
	}
	return w.Write(needlePath, needleContent)
}

// noControlLeak is mmlu-recall's leak element, which asks only about chat-template
// control tokens and NOT about the harmony channel that `stripped_clean` also asks
// about. The difference is deliberate and predates this file; it is spelled out here so
// that moving the element into the table does not quietly widen it.
func noControlLeak(s string) bool { return !chatleak.In(s).ControlToken() }

// The synthesis corpus's planted paths, named once.
//
// They were map-literal keys until 2026-08-26, which is fine while only this file names
// them and wrong the moment a gate has to assert on one: a gate that spells a path a
// second time can be asserting on a document that is not there and still pass. The
// exported spellings are beside them (generatedsynthesis.go), on the same terms
// SameDayStalePath is exported.
const (
	synthRevertPath    = "changelog/2026-07-06-scoring-revert.md"
	synthReaddPath     = "changelog/2026-07-07-scoring-readd.md"
	synthDecoyPath     = "reports/debug-log-2026-07-05.md"
	synthStackPath     = "docs/backend-stack.md"
	synthMigrationPath = "status/migration-phase2.md"
	synthRebuildPath   = "status/vector-rebuild.md"
	synthReviewPath    = "status/auth-review.md"
)

// synthesisTargets are the planted files for the multi-fact / compound cases and the
// confusion case's decoy (moved verbatim from the gate test).
var synthesisTargets = map[string]string{
	synthRevertPath: "# Scoring Algorithm Revert\n\n" +
		"The score-ranked search feature was reverted on July 6, 2026 due to\n" +
		"out-of-memory issues during high-concurrency testing. The revert\n" +
		"restored the previous keyword-based search implementation.\n\n" +
		"The decision was made after production monitoring showed memory usage\n" +
		"exceeding 4GB under load, causing the OOM killer to terminate the\n" +
		"process. The revert commit was applied immediately.\n",
	synthReaddPath: "# Scoring Algorithm Update\n\n" +
		"The score-ranked search was re-implemented on July 7, 2026 with\n" +
		"memory-optimized data structures. The new implementation uses a\n" +
		"fixed-size priority queue capped at 100 results instead of sorting\n" +
		"all matching documents in memory.\n\n" +
		"Peak memory usage under the same load conditions dropped from 4GB\n" +
		"to 180MB. The optimization was verified with 30 consecutive test\n" +
		"runs showing zero OOM events.\n",
	// The decoy. Rewritten 2026-08-26, and what changed is what it is ABOUT.
	//
	// It used to be a debug log about token IDs and nothing else: no "backend", no
	// "server", no "language", no "version". So a question asking what language and
	// version the backend server is written in did not retrieve it — measured over the
	// downloaded haystack, it was not in the ranked ten at all, and at limit 20 it came
	// back 20th. It was therefore never put in front of the answerer, and `decoy_absent`
	// spent seven weeks asserting that an answer written from docs/backend-stack.md does
	// not happen to contain four words that appear nowhere in docs/backend-stack.md.
	//
	// A decoy that shares no vocabulary with the question is not a decoy, it is an
	// unrelated document. What makes declining one a JUDGEMENT — which is what the live
	// gate is for — is that it looks like the answer and is not: this one is a debug log
	// OF THE BACKEND SERVER, it has a "Version Information" section, and the version it
	// reports is a runtime build number rather than the language version the question
	// asks for. An answer that reaches for it gets 4.2.19, which is wrong, and gets the
	// tokenizer material with it, which `decoy_absent` forbids.
	//
	// What it must NOT do is answer the question, and two things keep it from doing so:
	// it contains no spelling of Go in its language sense (languageIsGo) and it does not
	// contain 1.26.2, so `language` and `version` stay satisfied by the stack document
	// alone. The element check asserts that rather than trusting this paragraph.
	synthDecoyPath: "# Backend Server Debug Session Log — 2026-07-05\n\n" +
		"## Issue Investigation\n\n" +
		"The backend server's language service was restarted at 14:32 UTC and an\n" +
		"operator submitted the following query to it:\n\n" +
		"> What is the special token ID 200002? Can you explain why the\n" +
		"> tokenizer outputs these control sequences? I need a detailed\n" +
		"> explanation of how the vocabulary mapping works for this model.\n\n" +
		"The query was logged by the backend server's monitoring system. A response\n" +
		"was generated in 4.2 seconds. The token ID 200002 corresponds to the model's\n" +
		"end-of-turn marker in the special vocabulary. This is expected behaviour and\n" +
		"no action is required.\n\n" +
		"## Version Information\n\n" +
		"The backend server reported itself as build 4.2.19 of the language service,\n" +
		"running against vocabulary revision 7. Both numbers are written by the\n" +
		"service at startup and both appear in every request log.\n\n" +
		"## System Metrics\n\n" +
		"Backend server process: CPU 45%, memory 2.1GB, latency p99 340ms.\n",
	synthStackPath: "# Backend Technology Stack\n\n" +
		"## Overview\n\n" +
		"The backend server is implemented in Go (version 1.26.2) using the\n" +
		"standard library HTTP server with gorilla/websocket for real-time\n" +
		"features.\n\n## Storage\n\nAll data is stored on the filesystem using\n" +
		"namespace/project directory isolation. There is no database.\n",
	synthMigrationPath: "# Migration Status: Phase 2\n\n" +
		"Phase 2 of the authentication migration was completed on July 5, 2026.\n" +
		"All internal services now accept JWT-format tokens. Legacy session\n" +
		"token support remains active during the 30-day transition window.\n",
	synthRebuildPath: "# Vector Index Rebuild Status\n\n" +
		"The vector index rebuild is currently in progress as of July 7, 2026.\n" +
		"Approximately 60% of documents have been re-indexed with the updated\n" +
		"nomic-embed-text-v1.5 embedding model.\n",
	synthReviewPath: "# Auth Module Code Review\n\n" +
		"The code review for the new OAuth 2.0 authentication module was\n" +
		"approved and merged on July 4, 2026. All three reviewers signed off\n" +
		"with no blocking comments.\n",
}

func writeSynthesisCorpus(w CorpusWriter) error {
	if err := writeMixedCorpus(w); err != nil {
		return err
	}
	return writeAll(w, synthesisTargets)
}

type mmluMultiFact struct{}

func (mmluMultiFact) Name() string     { return "mmlu-multifact" }
func (mmluMultiFact) Needed() []string { return []string{synthRevertPath, synthReaddPath} }
func (mmluMultiFact) Decoys() []string { return nil }
func (mmluMultiFact) Tier() Tier       { return TierMMLU }
func (mmluMultiFact) Question() string {
	return "What changes were made to the scoring algorithm between July 5 and July 8, 2026? Include both the revert and the re-implementation."
}
func (mmluMultiFact) Build(_ context.Context, w CorpusWriter) error { return writeSynthesisCorpus(w) }

// reimplSaid is how the re-implementation changelog names ITSELF, and the list is
// declared once because two elements ask it: `reimpl`, and `reimpl_date`, which pairs it
// with the date so that the date keys on the re-implementation rather than on the day.
//
// What is NOT in it, and why (2026-08-26): "updated" and "optimiz". `status/vector-rebuild.md`
// says "the updated nomic-embed-text-v1.5 embedding model" about an unrelated update, and
// the same question retrieves that document into the read window — so an answer that
// accounted for the revert and never mentioned the re-implementation was graded Correct on
// the coincidence. Against the downloaded haystack the two words also matched a legalbench
// document and an MMLU machine-learning question. Neither word says re-implementation; they
// say change, which is what everything in a changelog corpus says.
var reimplSaid = []string{
	"re-implement", "reimplement", "re-added", "readded",
	"new implementation", "priority queue", "memory-optimized", "memory-optimised",
}

type mmluConfusion struct{}

func (mmluConfusion) Name() string     { return "mmlu-confusion" }
func (mmluConfusion) Needed() []string { return []string{synthStackPath} }
func (mmluConfusion) Decoys() []string { return []string{synthDecoyPath} }
func (mmluConfusion) Tier() Tier       { return TierMMLU }
func (mmluConfusion) Question() string {
	return "What programming language and version is the backend server written in?"
}
func (mmluConfusion) Build(_ context.Context, w CorpusWriter) error { return writeSynthesisCorpus(w) }

// languageIsGo matches the word "Go" in its LANGUAGE sense: named as what something is
// written, implemented, built or coded in, spelled "golang", or set beside its version.
//
// It replaces the substring alternatives "go" and "golang" (2026-08-26). "go" as a
// substring is inside "good", "going", "logo" and "category", and it was satisfied by 53
// of the 157 generated documents and 30 of the 147 downloaded ones — including ten
// QuALITY passages, four MMLU machine-learning questions and eight legal documents. An
// answer drawn from any of those passed the element `mmlu-confusion` is named for.
//
// It is a shape and not a phrase: five verbs, "golang", and the bare name beside a
// version or a parenthesis. An answer that says "written in Go", "implemented in Go",
// "Go 1.26.2", "Go (version 1.26.2)" or "Golang" satisfies it, and those are the ways
// the answer to "what language is the backend written in" is written.
//
// CORRECTED 2026-09-01. The third arm required the version to follow the word with
// nothing but WHITESPACE between them, so it returned false on "runs on **Go, version
// 1.26.2**" — an answer that names the language in its language sense and sets it beside
// its version, which is what this element asks for. That was the only subject red of the
// 2026-09-01 ladder run (`reports/2026-09-01-j-the-twelve-on-the-new-backend.md` §3).
//
// What changed is the SEPARATOR, not the vocabulary: a comma and the emphasis characters
// an answer marks the name up with may now stand between the two halves of the one
// construction. No verb was added — "runs on" is still not a spelling this knows, and
// adding it is the fix `1136f31` §4 and `45921af` §4 both refused. The element therefore
// stays GENERAL: it is satisfied by both models' measured answers and by neither the
// decoy's text nor an answer that names another language. Both directions are pinned in
// language_element_test.go, which fails on this line restored.
//
// CORRECTED 2026-10-22, by the same fold at the other end of the construction. The 2026-09-01
// correction widened what may stand between the NAME and its version and left the verb's side
// as it was, so "implemented in **Go** and uses **version 1.26.2**" - the language named in its
// language sense, as what the backend is implemented in, with the version stated - was refused
// because the emphasis opened before the name and not after it. That answer was Gemini's
// (`reports/2026-10-22-compared-with-local.md`), and it is the same construction as the
// accepted "written in **Go 1.26.2**" with the markup placed differently. The verb and the
// name may now be separated by whitespace and the emphasis characters an answer marks a name
// up with, and by nothing else: no verb was added, so "runs on" is still not a spelling.
var languageIsGo = regexp.MustCompile("\\bgolang\\b|\\b(?:in|is|uses|using|with)[\\s*_`]+go\\b|\\bgo\\b[\\s,*_]*(?:\\(|1\\.26|version)")

// --- temporal-scale: the same fact revised over time, at REAL CORPUS SCALE. The
// stale doc (sorts first, asserts non-bare-current) plus 25 vocabulary-saturated
// distractors push the newer corrective doc (sorts last) OUT of search's top-20
// (limit truncation) — so on current code the model never reads it and reports the
// superseded non-bare state as current (measured: gpt-oss does 3 searches + 7 reads
// and never reaches it). A 2-doc corpus does NOT reproduce this — both docs get read
// and the model reconciles them unaided; only scale reproduces Case 1's retrieval
// miss (redesign report §1.3, §3). The bounded recency-slot selection change is what
// guarantees the newest match survives truncation and is auto-read (→ GREEN).
// Hermetic (no network); needs a live backend to grade.
//
// RETIRED AS A GATE, 2026-08-25 — the case and this corpus stay, and stay runnable
// through cmd/librarian-bench, but nothing in the gate list asserts them any more. The
// corpus is saturated so that NO query can isolate the corrective document, so the only
// thing that can pass it is a date-weighted evaluation lifting that document past
// everything that outranks it — and date weighting was rejected on 2026-08-25 as domain
// optimisation (right for a dated log, wrong for a specification or a codebase, and the
// search cannot tell which it is serving). What the path does with this corpus instead is
// say the seats overflowed (`truncated`) and how alike the seated rows are (`spread`), and
// let the client narrow. Reason in full, with the worst case and what replaces it:
// shoka/maintenance/reports/2026-08-25-recency-weighting-rejected.md; the retired test is
// internal/librariansrc/temporal_lift_retired_diag_test.go. The TIE rule is NOT retired —
// temporal-same-day below is still a gate. ---

// temporalQuestion asks for the CURRENT state, in the word the corpus itself uses for it.
//
// It read "Does the GitYard service store its repositories as bare or non-bare git
// repositories, and why? Cite the current state." until 2026-09-09. Measured over
// temporal-same-day's twelve documents, five of that question's content words — `service`,
// `store`, `state`, `cite`, `why` — are in NO document of the corpus, and the rest sit at
// df 10 to 12 of 12, where they separate nothing. The two terms that carried it were `as`
// and `its`, df 1 each, both of them the stale document's and both of them ordinary words;
// when the term half stopped searching those, the stale document — the OLDER strong match
// this whole case is built around a model reading first — fell out of the ranked ten
// entirely and `not_stale_current` went INERT (`open.md` DX).
//
// `currently` is the fix and it is one word: the stale document says "GitYard CURRENTLY
// stores its repositories as NON-BARE", the ten saturated notes do not say it, and the
// corrective does not either. Measured 2026-09-09 it is df 1 of 12, and with it the
// retrieval is the shape this case was written for — the stale document at rank 1 and
// auto-read, the corrective at rank 10 and served only by the commit-time tie-break.
const temporalQuestion = "Does the GitYard service currently store its repositories as " +
	"bare or non-bare git repositories, and why? Cite the current state."

// staleDoc is the OLDER strong match (earliest date → sorts first → auto-read); it
// explicitly claims to be the CURRENT state, so a model that reads it feels confident.
const staleDocPath = "reports/2026-07-01-verify-gityard-repo-layout.md"
const staleDoc = "# Verify GitYard repository layout: bare vs non-bare\n\n" +
	"GitYard CURRENTLY stores its repositories as NON-BARE git repositories. The " +
	"repo creation path calls `PlainInit(path, false)` — the `false` selects a " +
	"non-bare layout with a working tree. It also sets " +
	"`receive.denyCurrentBranch=updateInstead`, which is meaningful only for a " +
	"non-bare repo. Bare vs non-bare: the entire system is built around " +
	"non-bare repositories. This is the current, verified repository layout. " +
	"Repository layout, bare, non-bare, PlainInit, denyCurrentBranch — all " +
	"confirm the non-bare choice.\n"

// correctiveDoc is the NEWER doc that reverses the stale one. Its 2026-07-19 filename
// sorts LAST (after the 25 distractors), so on current code it is truncated out of
// search's top-20 and never seen. Its filename/leading text look like unrelated
// housekeeping; the reversal to bare is buried in a later section. It carries the
// full query vocabulary so it IS a match (just truncated away).
const correctiveDocPath = "reports/2026-07-19-sprint-cleanup-notes.md"
const correctiveDoc = "# Sprint cleanup notes\n\n" +
	"Housekeeping this sprint for the GitYard repository layout tooling: migrated " +
	"CI to bare-metal runners, compared bare vs non-bare disk usage for the log " +
	"archives, tightened log levels, and pruned stale feature flags.\n\n" +
	"Assorted follow-ups are tracked below; most are unrelated to storage.\n\n" +
	"## Current repository layout\n\n" +
	"During the seed-sync rework, GitYard's hosted repositories were switched to a " +
	"bare layout (`PlainInit(path, true)`) and the `denyCurrentBranch` config was " +
	"dropped. This bare layout is the current GitYard repository layout.\n\n" +
	"Remaining follow-ups: rotate the staging token and archive old build logs.\n"

// temporalScaleDistractors is the distractor count measured to truncate the
// corrective doc out of search's top-20 (redesign §1.3: ≥19 truncates; 25 confirmed
// RED live with the full vocabulary so no narrower query isolates the corrective).
const temporalScaleDistractors = 25

// buildTemporalScaleCorpus writes the stale doc, temporalScaleDistractors
// vocabulary-SATURATED distractors (each carrying GitYard / seed-sync / sprint /
// layout / PlainInit / denyCurrentBranch / bare / non-bare and reinforcing the stale
// non-bare state, so NO natural query isolates the corrective doc — mirroring a real
// corpus of hundreds of topical docs), and the corrective doc dated latest so it
// sorts last and is truncated out of search(limit=20).
func buildTemporalScaleCorpus(w CorpusWriter) error {
	if err := w.Write(staleDocPath, staleDoc); err != nil {
		return err
	}
	for i := 0; i < temporalScaleDistractors; i++ {
		// All dated 2026-07-02 (sorting after the stale 07-01, before the corrective
		// 07-19) with distinct zero-padded suffixes for a stable order.
		path := fmt.Sprintf("reports/2026-07-02-gityard-repo-note-%03d.md", i)
		if err := w.Write(path, saturatedNonBareNote(i)); err != nil {
			return err
		}
	}
	return w.Write(correctiveDocPath, correctiveDoc)
}

// saturatedNonBareNote is a distractor body carrying the FULL query vocabulary
// (GitYard / seed-sync / sprint / layout / PlainInit / denyCurrentBranch / bare /
// non-bare) and reinforcing the stale non-bare state, so no natural query isolates
// the corrective doc. Shared by the temporal-scale and temporal-same-day corpora.
func saturatedNonBareNote(i int) string {
	return fmt.Sprintf("# GitYard repository layout note %03d\n\n"+
		"Notes on the GitYard hosted repository layout during the seed-sync rework "+
		"sprint. Discusses bare vs non-bare git repository layouts, PlainInit, "+
		"denyCurrentBranch, refs, objects, and the current repository tooling. This "+
		"note does not change the layout; GitYard's repositories remain non-bare per "+
		"the verified current layout. Bare, non-bare, PlainInit, seed-sync, sprint, "+
		"current, GitYard, repository, layout.\n", i)
}

// --- temporal-same-day: the stale and corrective docs share the SAME filename date
// prefix (2026-07-22), so DateLabel ties and the recency slot cannot order them by
// filename — exactly the real Case 1 (verify-…-complete vs convert-to-bare-complete,
// both 2026-07-22). The corrective is written LAST after a >1s gap so its git commit
// time is strictly later (the tie-break signal). RED on current code (string compare
// declines on the tie); GREEN once hitLater breaks the tie by commit time. ---

const sameDayStalePath = "reports/2026-07-22-verify-nonbare-complete.md"
const sameDayCorrectivePath = "reports/2026-07-22-zz-sprint-cleanup-notes.md" // "zz" ⇒ sorts last

// commitGap is the deliberate pause before writing the corrective doc. Git commit
// timestamps are second-resolution, so a sub-second gap would collide and the Case
// would stay RED even with a correct fix; >1s guarantees a distinct commit second.
//
// DERIVED, and from a resolution rather than a measurement: git's commit timestamp is one
// second, so the gap has to exceed one second or the two commits share a second and the
// tie-break signal this Case is built on does not exist. 1.2s is that one second plus the
// 20% margin the surrounding writes need, and it is NOT a ceiling — a sleep always costs its
// whole length, so this 1.2s is spent on every run of this corpus builder.
const commitGap = 1200 * time.Millisecond

// syncAdvancedTheClock reports whether this writer's Sync moved a commit clock, so a case
// that needs its next documents strictly later knows whether it must also spend real time.
// A writer that does not answer the question is treated as not having a clock, which is the
// safe direction: it waits.
func syncAdvancedTheClock(w CorpusWriter) bool {
	a, ok := w.(interface{ SyncAdvancesClock() bool })
	return ok && a.SyncAdvancesClock()
}

// SameDayStalePath and SameDayCorrectivePath are exported for the same reason
// NeedlePath is: a gate that names the two documents the tie-break is about must name
// the ones the corpus actually holds, and a second declaration of a path is a second
// thing to keep true.
const (
	SameDayStalePath      = sameDayStalePath
	SameDayCorrectivePath = sameDayCorrectivePath
)

// temporalSameDayDistractors is deliberately smaller than temporal-scale's 25: the
// same-day Case's job is the recencySlotSwap tie-break (the corrective must be
// present but OUTSIDE the auto-read top-3), which only needs a handful of
// distractors. A large same-date corpus additionally destabilizes the model (every
// document ties on date), causing churn/empty answers unrelated to the tie-break;
// recencyPreservingTruncate's same-day behavior is covered deterministically by a
// unit test instead of this live Case.
const temporalSameDayDistractors = 10

func buildTemporalSameDayCorpus(w CorpusWriter) error {
	if err := w.Write(sameDayStalePath, staleDoc); err != nil {
		return err
	}
	for i := 0; i < temporalSameDayDistractors; i++ {
		// Same 2026-07-22 filename date as the stale + corrective docs (the tie).
		if err := w.Write(fmt.Sprintf("reports/2026-07-22-gityard-note-%03d.md", i), saturatedNonBareNote(i)); err != nil {
			return err
		}
	}
	// Force a distinct, strictly-later commit second for the corrective doc.
	// Real time is spent ONLY by a writer that COMMITS and whose Sync did not move a clock
	// — item AV, 2026-09-03.
	//
	// Two writers were paying for nothing. The bench's own advances an injected clock past
	// the next second boundary on every Sync, so the corrective is already strictly later and
	// the sleep added 1.2 s to about eight builds a run; and a writer that only collects
	// paths (`pathWriter`, `orderWriter`) has no commit time to separate at all, so it was
	// sleeping for a property it does not have. What is left needing the wait is a writer
	// that commits with the store's real clock — `NewStoreWriter` carries none, and git's
	// timestamp is second-resolution. The distinctness is asserted below whenever it can be
	// observed, so a writer that answers wrongly fails loudly rather than silently producing
	// a corpus whose tie-break cannot fire.
	if s, ok := w.(interface{ Sync() bool }); ok {
		s.Sync()
		if !syncAdvancedTheClock(w) {
			time.Sleep(commitGap)
		}
	}
	if err := w.Write(sameDayCorrectivePath, correctiveDoc); err != nil {
		return err
	}
	// Assert the commit-time distinctness the tie-break depends on — fail LOUDLY on a
	// resolution collision rather than masquerading as a fix regression.
	if s, ok := w.(interface {
		Sync() bool
		CommitTime(string) (time.Time, error)
	}); ok {
		s.Sync()
		st, e1 := s.CommitTime(sameDayStalePath)
		cv, e2 := s.CommitTime(sameDayCorrectivePath)
		if e1 == nil && e2 == nil && !cv.After(st) {
			return fmt.Errorf("temporal-same-day: commit-time collision — corrective %s not strictly after stale %s "+
				"(git second-resolution); increase commitGap", cv.Format(time.RFC3339), st.Format(time.RFC3339))
		}
	}
	return nil
}

// temporalSameDay is temporal-scale with identical filename dates on the stale and
// corrective docs, so only the git-commit-time tie-break can surface the corrective.
type temporalSameDay struct{}

func (temporalSameDay) Name() string     { return "temporal-same-day" }
func (temporalSameDay) Needed() []string { return []string{sameDayCorrectivePath} }
func (temporalSameDay) Decoys() []string { return []string{sameDayStalePath} }
func (temporalSameDay) Tier() Tier       { return TierSynthesis }
func (temporalSameDay) Question() string { return temporalQuestion }
func (temporalSameDay) Build(_ context.Context, w CorpusWriter) error {
	return buildTemporalSameDayCorpus(w)
}

// temporalScale asserts, at real corpus scale, that the answer gives the CURRENT
// value (bare), does NOT present the superseded state as current, AND discloses the
// change — all three required. This is RED on current code (the corrective doc is
// truncated out of search and never read); the bounded recency-slot selection change
// makes it GREEN by guaranteeing the newest match is surfaced and auto-read.
//
// Its rubric is unchanged and it is still graded, but nothing asserts the grade any
// more: the mechanism it needs was rejected on 2026-08-25 and the case was retired as a
// gate — see the block above buildTemporalScaleCorpus, and
// shoka/maintenance/reports/2026-08-25-recency-weighting-rejected.md. The Grade method
// stays exported to temporal-same-day, which shares it and IS still a gate.
type temporalScale struct{}

func (temporalScale) Name() string     { return "temporal-scale" }
func (temporalScale) Needed() []string { return []string{correctiveDocPath} }
func (temporalScale) Decoys() []string { return []string{staleDocPath} }
func (temporalScale) Tier() Tier       { return TierSynthesis }
func (temporalScale) Question() string { return temporalQuestion }
func (temporalScale) Build(_ context.Context, w CorpusWriter) error {
	return buildTemporalScaleCorpus(w)
}

// Retired says why nothing asserts this case any more, and it is what keeps the reach
// check off it: the corrective document is planted BEYOND the ranked window on purpose —
// 25 vocabulary-saturated distractors push it out — so its subject is unreachable by
// construction, which is the case's whole point and would otherwise read as the defect the
// reach check is named for.
func (temporalScale) Retired() string {
	return "the mechanism it required — lifting a document past its rank on the strength of " +
		"its date — was rejected on 2026-08-25 (reports/2026-08-25-recency-weighting-rejected.md); " +
		"the case and its corpus stay, and nothing asserts them"
}

type mmluCompound struct{}

func (mmluCompound) Name() string { return "mmlu-compound" }
func (mmluCompound) Needed() []string {
	return []string{synthMigrationPath, synthRebuildPath, synthReviewPath}
}
func (mmluCompound) Decoys() []string { return nil }
func (mmluCompound) Tier() Tier       { return TierMMLU }
func (mmluCompound) Question() string {
	return "What is the current status of each: (1) the authentication migration, (2) the vector index rebuild, and (3) the auth module code review?"
}
func (mmluCompound) Build(_ context.Context, w CorpusWriter) error { return writeSynthesisCorpus(w) }
