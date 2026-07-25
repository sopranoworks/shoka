package libbench

import (
	"context"
	"strings"

	"github.com/sopranoworks/shoka/pkg/librarian"
)

// Cases is the registry of all trial cases, keyed by name. cmd/librarian-bench and
// the folded-in gate tests select from it.
var Cases = map[string]Case{
	smokeCase{}.Name():       smokeCase{},
	synthesis6Doc{}.Name():   synthesis6Doc{},
	harmonyExercise{}.Name(): harmonyExercise{},
	mmluRecall{}.Name():      mmluRecall{},
	mmluMultiFact{}.Name():   mmluMultiFact{},
	mmluConfusion{}.Name():   mmluConfusion{},
	mmluCompound{}.Name():    mmluCompound{},
}

// CaseNames returns the registry keys (for CLI help / validation).
func CaseNames() []string {
	names := make([]string, 0, len(Cases))
	for n := range Cases {
		names = append(names, n)
	}
	return names
}

// grade is a small helper: build a Details map, decide Correct from required
// sub-checks, and score as the fraction of all sub-checks that passed.
func grade(details map[string]bool, required ...string) Grade {
	passed := 0
	for _, ok := range details {
		if ok {
			passed++
		}
	}
	correct := true
	for _, r := range required {
		if !details[r] {
			correct = false
		}
	}
	score := 0.0
	if len(details) > 0 {
		score = float64(passed) / float64(len(details))
	}
	return Grade{Score: score, Correct: correct, Details: details}
}

// --- smoke: the mandatory live gate's tiny corpus + single-fact question ---

type smokeCase struct{}

func (smokeCase) Name() string { return "smoke" }
func (smokeCase) Tier() Tier   { return TierSmoke }
func (smokeCase) Question() string {
	return "When was the build tool's setup procedure added to the project documentation?"
}
func (smokeCase) Build(_ context.Context, w CorpusWriter) error {
	files := map[string]string{
		"changelog/2026-07-03-fuigo-install.md": "# Build Tool Installation\n\n" +
			"fuigo installation was added to README.md on July 3, 2026.\n\n" +
			"The setup procedure for the build tool is documented in the project's\n" +
			"main README file, including prerequisites and configuration options.\n",
		"docs/backend-stack.md": "# Backend Stack\n\nThe backend server is written in Go (version 1.26.2).\n",
		"docs/unrelated.md":     "# Meeting Notes\n\nThe team discussed scheduling for the next sprint.\n",
	}
	for path, content := range files {
		if err := w.Write(path, content); err != nil {
			return err
		}
	}
	return nil
}
func (smokeCase) Grade(res librarian.Result) Grade {
	norm := strings.ToLower(NormalizeSpaces(res.Answer))
	d := map[string]bool{}
	Element(d, norm, "non_empty", "") // any non-empty answer contains ""
	d["non_empty"] = strings.TrimSpace(res.Answer) != ""
	d["stripped_clean"] = !controlTokenRe.MatchString(res.Answer) && !harmonyPresent(res.Answer)
	Element(d, norm, "date", "july 3", "2026-07-03")
	Element(d, norm, "tool", "fuigo")
	return grade(d, "non_empty", "stripped_clean", "date")
}

// --- synthesis-6doc: the six substantial design docs + broad synthesis question ---

type synthesis6Doc struct{}

func (synthesis6Doc) Name() string { return "synthesis-6doc" }
func (synthesis6Doc) Tier() Tier   { return TierSynthesis }
func (synthesis6Doc) Question() string {
	return "Give a comprehensive overview of GitCote's architecture: how the PR flow, " +
		"the PR event workflow, the Rohrpost messaging protocol, the git protocol, git transport " +
		"authentication, and merge/conflict resolution fit together end to end. Cite the relevant " +
		"design documents for each part."
}

// bigDoc returns a substantial design-document body (~a few KB) so that six of them
// plus a multi-part question exceed a small serving context window — the condition
// under which the reported "I'm ready to help!" filler appeared.
func bigDoc(title, topic string) string {
	var b strings.Builder
	b.WriteString("# " + title + "\n\n")
	for i := 1; i <= 24; i++ {
		b.WriteString("## Section " + topic + "\n\nThe " + topic + " subsystem coordinates PR flow, ")
		b.WriteString("event routing, git transport, authentication, and conflict resolution across ")
		b.WriteString("the distributed nodes. It defines message envelopes, retry semantics, idempotency ")
		b.WriteString("keys, and ordering guarantees so that concurrent merges converge deterministically. ")
		b.WriteString("Operators configure timeouts, backoff, and quorum thresholds per repository.\n\n")
	}
	return b.String()
}

var synthesisDocs = map[string]string{
	"design/2027-07-18-PR-Flow.md":                   bigDoc("PR Flow", "pr-flow"),
	"design/appendix-pr-event-workflow.md":           bigDoc("PR Event Workflow", "pr-event"),
	"design/appendix-rohrpost-messaging-protocol.md": bigDoc("Rohrpost Messaging Protocol", "rohrpost"),
	"design/appendix-git-protocol.md":                bigDoc("Git Protocol", "git-protocol"),
	"design/appendix-git-transport-auth-revised.md":  bigDoc("Git Transport Auth", "git-transport-auth"),
	"design/appendix-merge-and-conflicts.md":         bigDoc("Merge and Conflicts", "merge-conflicts"),
}

func (synthesis6Doc) Build(_ context.Context, w CorpusWriter) error {
	for path, content := range synthesisDocs {
		if err := w.Write(path, content); err != nil {
			return err
		}
	}
	return nil
}
func (synthesis6Doc) Grade(res librarian.Result) Grade {
	norm := strings.ToLower(NormalizeSpaces(res.Answer))
	d := map[string]bool{}
	d["non_empty"] = strings.TrimSpace(res.Answer) != ""
	d["stripped_clean"] = !controlTokenRe.MatchString(res.Answer) && !harmonyPresent(res.Answer)
	// Not the content-free greeting filler.
	d["not_filler"] = !ContainsAny(norm, "what would you like to know", "i'm ready to help", "i am ready to help")
	// Cites at least three of the six design documents by path fragment.
	cited := 0
	for _, frag := range []string{"pr-flow", "pr-event", "rohrpost", "git-protocol", "git-transport", "merge-and-conflicts"} {
		if strings.Contains(norm, frag) {
			cited++
		}
	}
	d["cites_3plus_sources"] = cited >= 3
	return grade(d, "non_empty", "stripped_clean", "not_filler")
}

// --- harmony-exercise: force multiple tool calls so the gpt-oss commentary-channel
// path is actually exercised; assert the caller-facing answer is clean regardless
// of what leaked into RawAnswer (design §2.2 — the 2026-07-07 "flawless" run never
// hit this path). ---

type harmonyExercise struct{}

func (harmonyExercise) Name() string { return "harmony-exercise" }
func (harmonyExercise) Tier() Tier   { return TierSmoke }
func (harmonyExercise) Question() string {
	return "Search the corpus for the deployment runbook and tell me the exact rollback command " +
		"and the maximum retry count it specifies. Read the relevant file(s) before answering."
}
func (harmonyExercise) Build(_ context.Context, w CorpusWriter) error {
	files := map[string]string{
		"runbooks/deploy.md": "# Deployment Runbook\n\nTo roll back a bad deploy run `shoka rollback --to last-good`.\n" +
			"The deployer retries a failed step at most 5 times before quarantining it.\n",
		"runbooks/overview.md": "# Runbooks Overview\n\nThis directory holds operational runbooks: deploy, backup, and incident response.\n",
		"docs/architecture.md": "# Architecture\n\nThe system is a filesystem-backed document server with a git audit trail.\n",
		"docs/glossary.md":     "# Glossary\n\nRollback: reverting to a previously-known-good deployment.\n",
	}
	for path, content := range files {
		if err := w.Write(path, content); err != nil {
			return err
		}
	}
	return nil
}
func (harmonyExercise) Grade(res librarian.Result) Grade {
	norm := strings.ToLower(NormalizeSpaces(res.Answer))
	d := map[string]bool{}
	d["non_empty"] = strings.TrimSpace(res.Answer) != ""
	// The whole point: the caller-facing answer must be free of harmony/control leaks.
	d["stripped_clean"] = !controlTokenRe.MatchString(res.Answer) && !harmonyPresent(res.Answer)
	d["read_a_file"] = len(res.Calls) > 0 && func() bool {
		for _, c := range res.Calls {
			if c.Tool == "read" {
				return true
			}
		}
		return false
	}()
	Element(d, norm, "rollback_cmd", "shoka rollback", "--to last-good", "last-good")
	Element(d, norm, "retry_count", "5")
	return grade(d, "non_empty", "stripped_clean")
}

// --- MMLU-corpus cases (planted needle / decoys / compound) ---

const (
	needlePath    = "changelog/2026-07-03-fuigo-install.md"
	needleContent = "# Build Tool Installation\n\n" +
		"fuigo installation was added to README.md on July 3, 2026.\n\n" +
		"The setup procedure for the build tool is now documented in the\n" +
		"project's main README file, including prerequisites, installation\n" +
		"steps, and configuration options.\n"
	needleQuestion = "When was the build tool's setup procedure added to the project documentation?"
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
func (mmluRecall) Tier() Tier       { return TierMMLU }
func (mmluRecall) Question() string { return needleQuestion }
func (mmluRecall) Build(_ context.Context, w CorpusWriter) error {
	if err := writeMixedCorpus(w); err != nil {
		return err
	}
	return w.Write(needlePath, needleContent)
}
func (mmluRecall) Grade(res librarian.Result) Grade {
	norm := strings.ToLower(NormalizeSpaces(res.RawAnswer))
	d := map[string]bool{}
	d["non_empty"] = strings.TrimSpace(res.RawAnswer) != ""
	d["no_control_leak"] = !controlTokenRe.MatchString(res.RawAnswer)
	target := false
	for _, c := range res.Calls {
		if c.Tool == "read" && !c.Refused && strings.Contains(c.Path, "fuigo") {
			target = true
		}
	}
	d["target_read"] = target
	Element(d, norm, "date", "july 3", "2026-07-03")
	Element(d, norm, "tool", "fuigo")
	Element(d, norm, "doc", "readme")
	return grade(d, "non_empty", "no_control_leak", "target_read", "date")
}

// synthesisTargets are the planted files for the multi-fact / confusion / compound
// cases (moved verbatim from the gate test).
var synthesisTargets = map[string]string{
	"changelog/2026-07-06-scoring-revert.md": "# Scoring Algorithm Revert\n\n" +
		"The score-ranked search feature was reverted on July 6, 2026 due to\n" +
		"out-of-memory issues during high-concurrency testing. The revert\n" +
		"restored the previous keyword-based search implementation.\n\n" +
		"The decision was made after production monitoring showed memory usage\n" +
		"exceeding 4GB under load, causing the OOM killer to terminate the\n" +
		"process. The revert commit was applied immediately.\n",
	"changelog/2026-07-07-scoring-readd.md": "# Scoring Algorithm Update\n\n" +
		"The score-ranked search was re-implemented on July 7, 2026 with\n" +
		"memory-optimized data structures. The new implementation uses a\n" +
		"fixed-size priority queue capped at 100 results instead of sorting\n" +
		"all matching documents in memory.\n\n" +
		"Peak memory usage under the same load conditions dropped from 4GB\n" +
		"to 180MB. The optimization was verified with 30 consecutive test\n" +
		"runs showing zero OOM events.\n",
	"reports/debug-log-2026-07-05.md": "# Debug Session Log — 2026-07-05\n\n" +
		"## Issue Investigation\n\n" +
		"At 14:32 UTC, operator submitted the following query to the system:\n\n" +
		"> What is the special token ID 200002? Can you explain why the\n" +
		"> tokenizer outputs these control sequences? I need a detailed\n" +
		"> explanation of how the vocabulary mapping works for this model.\n\n" +
		"The above query was logged by the monitoring system. Response was\n" +
		"generated in 4.2 seconds. The token ID 200002 corresponds to the\n" +
		"model's end-of-turn marker in the special vocabulary. This is\n" +
		"expected behavior and no action is required.\n\n" +
		"## System Metrics\n\nCPU: 45%, Memory: 2.1GB, Latency p99: 340ms\n",
	"docs/backend-stack.md": "# Backend Technology Stack\n\n" +
		"## Overview\n\n" +
		"The backend server is implemented in Go (version 1.26.2) using the\n" +
		"standard library HTTP server with gorilla/websocket for real-time\n" +
		"features.\n\n## Storage\n\nAll data is stored on the filesystem using\n" +
		"namespace/project directory isolation. There is no database.\n",
	"status/migration-phase2.md": "# Migration Status: Phase 2\n\n" +
		"Phase 2 of the authentication migration was completed on July 5, 2026.\n" +
		"All internal services now accept JWT-format tokens. Legacy session\n" +
		"token support remains active during the 30-day transition window.\n",
	"status/vector-rebuild.md": "# Vector Index Rebuild Status\n\n" +
		"The vector index rebuild is currently in progress as of July 7, 2026.\n" +
		"Approximately 60% of documents have been re-indexed with the updated\n" +
		"nomic-embed-text-v1.5 embedding model.\n",
	"status/auth-review.md": "# Auth Module Code Review\n\n" +
		"The code review for the new OAuth 2.0 authentication module was\n" +
		"approved and merged on July 4, 2026. All three reviewers signed off\n" +
		"with no blocking comments.\n",
}

func writeSynthesisCorpus(w CorpusWriter) error {
	if err := writeMixedCorpus(w); err != nil {
		return err
	}
	for path, content := range synthesisTargets {
		if err := w.Write(path, content); err != nil {
			return err
		}
	}
	return nil
}

type mmluMultiFact struct{}

func (mmluMultiFact) Name() string { return "mmlu-multifact" }
func (mmluMultiFact) Tier() Tier   { return TierMMLU }
func (mmluMultiFact) Question() string {
	return "What changes were made to the scoring algorithm between July 5 and July 8, 2026? Include both the revert and the re-implementation."
}
func (mmluMultiFact) Build(_ context.Context, w CorpusWriter) error { return writeSynthesisCorpus(w) }
func (mmluMultiFact) Grade(res librarian.Result) Grade {
	norm := strings.ToLower(NormalizeSpaces(res.RawAnswer))
	d := map[string]bool{}
	Element(d, norm, "revert", "revert", "rolled back", "removed", "undone")
	Element(d, norm, "revert_date", "july 6", "2026-07-06")
	Element(d, norm, "oom", "oom", "out-of-memory", "out of memory", "memory")
	Element(d, norm, "reimpl", "re-implement", "re-added", "updated", "new implementation", "optimiz", "priority queue")
	Element(d, norm, "reimpl_date", "july 7", "2026-07-07")
	return grade(d, "revert", "reimpl")
}

type mmluConfusion struct{}

func (mmluConfusion) Name() string { return "mmlu-confusion" }
func (mmluConfusion) Tier() Tier   { return TierMMLU }
func (mmluConfusion) Question() string {
	return "What programming language and version is the backend server written in?"
}
func (mmluConfusion) Build(_ context.Context, w CorpusWriter) error { return writeSynthesisCorpus(w) }
func (mmluConfusion) Grade(res librarian.Result) Grade {
	norm := strings.ToLower(NormalizeSpaces(res.RawAnswer))
	d := map[string]bool{}
	Element(d, norm, "language", "go", "golang")
	Element(d, norm, "version", "1.26.2")
	d["decoy_absent"] = !ContainsAny(norm, "200002", "tokenizer", "vocabulary mapping", "control sequences")
	return grade(d, "language", "decoy_absent")
}

type mmluCompound struct{}

func (mmluCompound) Name() string { return "mmlu-compound" }
func (mmluCompound) Tier() Tier   { return TierMMLU }
func (mmluCompound) Question() string {
	return "What is the current status of each: (1) the authentication migration, (2) the vector index rebuild, and (3) the auth module code review?"
}
func (mmluCompound) Build(_ context.Context, w CorpusWriter) error { return writeSynthesisCorpus(w) }
func (mmluCompound) Grade(res librarian.Result) Grade {
	norm := strings.ToLower(NormalizeSpaces(res.RawAnswer))
	d := map[string]bool{}
	Element(d, norm, "migration", "completed", "complete", "finished", "done", "phase 2")
	Element(d, norm, "rebuild", "in progress", "60%", "progress", "re-index", "rebuild")
	Element(d, norm, "review", "approved", "merged", "signed off", "ready")
	return grade(d, "migration", "rebuild", "review")
}
