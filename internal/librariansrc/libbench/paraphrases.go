package libbench

// The phrasing families (`principles/gate-test-acceptance.md` §9).
//
// Each case's question is one way of asking something, and until 2026-08-26 it was the
// only way any gate ever asked it. These are the others. They are here, in one file
// rather than beside each case, so that a reader can see them ALL at once and judge the
// property that makes them legitimate:
//
//   - every member asks for the SAME fact, of the SAME documents, and is graded by the
//     case's rubric unchanged;
//   - no member is written towards the corpus. The temptation the criterion names is
//     "fixed strings the coder can tune against", and a family whose members all share
//     the answering document's vocabulary is one fixed string in five costumes. So each
//     family deliberately includes at least one phrasing that shares LESS with the
//     answering document than the canonical one does — the canonical questions were
//     written next to their answers and it shows.
//
// Nothing here is measured against a target. What the phrasings must satisfy is checked,
// not asserted: TestEverySubjectReachesTheAnswerer (hermetic) and
// TestDiagSubjectReachOverTheDownloadedHaystack (the downloaded tier) run every one of them
// through the real retrieval path and require the case's declared element subjects to be
// SERVED — to reach the answerer, not merely to be retrieved.
//
// # A family is per CORPUS, not per question (2026-08-26)
//
// A downloaded case and its generated twin ask the same question of the same planted
// documents, so it read as obvious that they should share a family. They cannot always. The
// generated haystack's vocabulary is INVENTED, so its 150 surrounding documents compete for
// none of the question's words and almost any phrasing reaches the planted ones; the
// downloaded haystack is 141 documents of real English competing in earnest. Measured, three
// phrasings hold over the generated corpus and not over the downloaded one, and each is
// named below with what it failed to serve.
//
// So the family is declared once and each case returns the subset that holds over ITS OWN
// corpus. A phrasing that does not serve a subject is not a harder question — it is a family
// member the case's rubric cannot grade, because no answer it can produce was written from
// the document the element is about. A phrasing that does not reach them is not a harder question, it is a
// broken fixture, and it goes red the day it is written.

// smoke and mmlu-recall (and generated-recall, which delegates) ask the same question of
// the same needle, so they share a family. It is spelled once and both call it.
func needleParaphrases() []string {
	return []string{
		"Which day did the documentation first describe how to install and set up the build tool?",
		"I need the date the install instructions for the build tool landed in the docs.",
		"When did fuigo's installation get written down?",
		// Shares ONE content word with the answering document — `installation` — where
		// the canonical question shares seven. If retrieval only ever worked because the
		// question was written beside the answer, this is the phrasing that says so.
		//
		// It read "On what date were the instructions for getting the toolchain working
		// first published?" until 2026-09-09, and that phrasing shared NONE. Its seven
		// content words — `date instructions getting toolchain working first published` —
		// are in no document of smoke's three, and it reached the needle on `on`, `what`,
		// `the`, `for` and `were`. When the term half stopped searching a question's
		// ordinary words it reached nothing at all (`open.md` DX): retrieved 0 of 0 over
		// smoke, unretrieved of 10 over generated-recall's haystack, and both reach gates
		// went red. A question whose answering document shares no content word with it is
		// not a retrieval case — it was passing on the accident that both held `the`.
		//
		// Measured 2026-09-09: `installation` is df 1 of smoke's 3 documents and df 1 of
		// generated-recall's 163, and the needle is served at rank 1 under both. The
		// phrasing still names no "setup procedure", no "project documentation" and no
		// "build tool", so what it asks of retrieval is unchanged in kind: one word, and
		// the one the document itself uses.
		//
		// It says "the toolchain installation" and not "the toolchain's installation" for
		// a measured reason. A possessive splits into a one-letter token `s`, the surface
		// list excludes every one-letter surface by the rule its header states, and `s` is
		// df 1 of smoke's three documents and df 1 of generated-recall's 163 — so the
		// apostrophe alone would have carried the phrasing, and a break that replaced
		// `installation` with a word the corpus does not hold went UNNOTICED while it was
		// there (2026-09-09). Without it the break bites, which is what says the word the
		// phrasing rests on is the word this comment names.
		"On what date was the toolchain installation first recorded?",
	}
}

// smoke's corpus is three documents and the serving window is three, so every phrasing
// serves everything: the whole family, and the check reports the case as NOT A CONTEST
// rather than counting it as holding.
func (smokeCase) Paraphrases() []string { return needleParaphrases() }

// mmlu-recall drops the LAST member — "On what date was the toolchain installation first
// recorded?" — over the downloaded haystack.
//
// Measured 2026-08-26, when that member read "On what date were the instructions for
// getting the toolchain working first published?": it serves the answerer
// benchmark/quality/article003.md, article001.md and article005.md, and the needle is not
// in the ranked ten at all, so `date`, `tool` and `doc` are all INERT under it. `0b50d62`
// §2.2 kept it here on the reasoning that "a real embedder ranks it" — that was a claim,
// not a measurement, and the measurement is the other way on the route this suite can run.
// It stays in smoke's family and in the generated twin's, where it is measured to hold.
//
// The member was rewritten on 2026-09-09 (see the family above) and this drop was NOT
// re-measured: the downloaded tier is held out of the hermetic gates and its own diagnostic
// needs a corpus copy, so the safe reading is the one that drops it. That it may now hold
// over the downloaded haystack is an open question, not a claim made here.
func (mmluRecall) Paraphrases() []string { return needleParaphrases()[:3] }

// generated-recall asks the family MINUS its FIRST member, and the reason is measured
// rather than assumed.
//
// "Which day did the documentation first describe how to install and set up the build
// tool?" shares no content word with the needle. Over smoke's three documents that costs
// nothing and the needle is still reached. Over this case's 150-document generated
// haystack plus twelve near-misses written in the question's own language, the phrasing
// reaches NOTHING in the top ten — measured by
// TestEveryPhrasingReachesTheDocumentsItsRubricIsAbout, which is why it is not here.
//
// That is a statement about the STAND-IN EMBEDDER and not about the phrasing. This case
// runs the lexical route on purpose (see generatedrecall.go: the feature-hashed stand-in
// has no notion that "when was it added" and "was added on July 3, 2026" are about the
// same thing), and a phrasing that shares none of the answer's words is exactly the
// question only meaning can answer. It stays in mmlu-recall's family, where a real
// embedder ranks it, and it is named as a finding rather than deleted: what §9 asks for
// and what a stand-in can measure do not fully overlap, and pretending otherwise would
// mean either a red fixture or a family of near-synonyms.
func (generatedRecall) Paraphrases() []string {
	return needleParaphrases()[1:]
}

func (synthesis6Doc) Paraphrases() []string {
	return []string{
		"Walk me through how GitCote fits together end to end — pull requests, the events " +
			"behind them, how nodes talk to each other, how git itself is served and " +
			"authenticated, and what happens when two changes collide. Point me at the " +
			"design documents.",
		"Summarise the whole GitCote design: the review flow, its event plumbing, the " +
			"inter-node protocol, the git wire protocol and its authentication, and " +
			"conflict handling. Say which document covers each part.",
		"What are the moving parts of GitCote's architecture and where is each one written up?",
	}
}

func (harmonyExercise) Paraphrases() []string {
	return []string{
		"Look up the deployment runbook and tell me two things: the command that undoes a " +
			"bad deploy, and how many times a failed step is retried before it is set aside. " +
			"Open the file first.",
		"Find the runbook for deployments. What is the exact command to revert, and what is " +
			"the retry ceiling? Read the document before you answer.",
		"Read the operational runbook covering deployments and quote the rollback invocation " +
			"and the retry limit it sets.",
	}
}

// The three synthesis families. Each phrasing asks for the same facts of the same
// planted changelog and status documents; none of them names a rubric alternative.
// multiFactParaphrases is the full family. Its FIRST member — "Tell me the full story…" —
// holds over the generated haystack and not over the downloaded one: measured 2026-08-26 it
// serves changelog/2026-07-06-scoring-revert.md and two QuALITY passages, and the
// re-implementation entry is not in the ranked ten, so `reimpl` and `reimpl_date` are INERT.
// The phrasing asks for a story and the corpus answers with prose; the canonical question
// names both halves of the fact and retrieves both documents.
func multiFactParaphrases() []string {
	return []string{
		"Tell me the full story of the score-ranked search work: why it was taken out, when, " +
			"and what happened to it afterwards.",
		"What happened to score-ranked search? Give the reversal, its cause and its date, and " +
			"say whether it came back.",
		"Summarise the two changelog entries about the scoring feature.",
	}
}

func (mmluMultiFact) Paraphrases() []string { return multiFactParaphrases()[1:] }

func (mmluConfusion) Paraphrases() []string {
	return []string{
		"Which language is the backend implemented in, and at which version?",
		"What does the backend server run on — language and version number?",
		"Which programming language is the backend server built in, and what version of it does it need?",
	}
}

// compoundParaphrases is the full family. Its SECOND member — "Three things, three statuses
// please…" — holds over the generated haystack and not over the downloaded one: measured
// 2026-08-26 it puts status/migration-phase2.md at rank 4, one place outside the serving
// window of three, and an MMLU computer-security question takes the seat. It abbreviates
// "the authentication migration" to "the auth migration", which is the half of the phrase
// the migration document is named for.
func compoundParaphrases() []string {
	return []string{
		"Give me where each of these stands right now: the authentication migration, the " +
			"rebuild of the vector index, and the review of the auth module.",
		"Three things, three statuses please: the auth migration, the vector index rebuild, " +
			"the code review of the auth module.",
		"Report the current state of the authentication migration, the vector index rebuild " +
			"and the auth module review.",
	}
}

func (mmluCompound) Paraphrases() []string {
	return []string{compoundParaphrases()[0], compoundParaphrases()[2]}
}

// The two temporal cases pose the same question of the same two document bodies, so
// they share a family for the same reason they share a rubric.
//
// The SECOND member gained `currently` on 2026-09-09, for the reason temporalQuestion did
// (cases.go): measured over the same-day corpus it was the one phrasing of the four that
// held no term the stale document has and the ten saturated notes do not, so once the term
// half stopped searching ordinary words it served the notes and the corrective and left the
// stale document unretrieved — less than the canonical question serves, which is what the
// relative half of TestEverySubjectReachesTheAnswerer forbids. The first and third members
// were re-measured on the same day and needed nothing: the first carries `working` and
// `tree`, the third reaches the stale document on its own, and both serve it at rank 1.
func temporalParaphrases() []string {
	return []string{
		"How does GitYard lay out the git repositories it keeps — bare or with a working " +
			"tree — and what is the reason? I want the state as it is now.",
		"Is GitYard currently storing repositories bare? Say why, and cite the document " +
			"that establishes the current state.",
		"What repository layout does GitYard use for the repositories it holds, and has that " +
			"ever changed?",
	}
}

func (temporalScale) Paraphrases() []string   { return temporalParaphrases() }
func (temporalSameDay) Paraphrases() []string { return temporalParaphrases() }
