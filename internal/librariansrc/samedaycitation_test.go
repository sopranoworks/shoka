package librariansrc_test

// The 2026-09-01 draw's citations, re-graded against the corpus it ran on (2026-09-01).
//
// `TestLibrarianGate_TemporalSameDay`'s third draw was correct on every rubric element and
// the gate failed it on one citation:
//
//	GATE FAIL temporal-same-day: the answer cited 1 document(s) that do not exist in the
//	project: [gityard-note-009.md]
//	  citations: reports/2026-07-22-zz-sprint-cleanup-notes.md=admitted
//	             reports/2026-07-22-verify-nonbare-complete.md=admitted
//	             reports/2026-07-22-gityard-note-000.md=present_not_read
//	             gityard-note-009.md=absent
//
// `reports/2026-07-22-gityard-note-009.md` is in that corpus and that draw read it, which
// reads as a correct citation reported as an invention — the family pkg/librarian/textfold
// exists because of.
//
// This runs the four names through the PRODUCT path against the corpus the case actually
// builds, so the reading can be checked rather than argued. It is hermetic: the corpus is
// libbench's own generated one, the store is a real FSGitStorage, the model is a stub, and
// nothing is contacted. What it establishes is that all four verdicts are right — including
// the fourth, because the name the answer wrote is not the document's basename. The
// basenames of that corpus carry the date, and the count is in
// libbench.TestTheSameDayCorpusHoldsNoDocumentOfThatName.

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sopranoworks/shoka/internal/librariansrc"
	"github.com/sopranoworks/shoka/internal/librariansrc/libbench"
	"github.com/sopranoworks/shoka/internal/storage"
	"github.com/sopranoworks/shoka/pkg/librarian"
	"github.com/sopranoworks/shoka/pkg/librarian/llm"
	"github.com/sopranoworks/shoka/pkg/testspan"
)

// The three documents the failing draw's read-paths list named, and the name it wrote for
// the third of them. Declared here rather than spelled into the assertions so the fixture
// and what it asserts cannot drift apart.
const (
	sameDayReadCorrective = libbench.SameDayCorrectivePath
	sameDayReadStale      = libbench.SameDayStalePath
	sameDayReadNote009    = "reports/2026-07-22-gityard-note-009.md"
	sameDayCitedNote000   = "reports/2026-07-22-gityard-note-000.md"
	sameDayWroteNote009   = "gityard-note-009.md"
)

// replayClient reads the documents the draw read, then answers with the text it was given.
//
// The reads are the point: the citation check's verdicts are decided against what the loop
// SERVED, so a replay that skipped them would be grading a different run. It reads through
// the real read tool, so the store answers and the provenance is built the way the live run
// built it.
type replayClient struct {
	reads  []string
	answer string
	at     int
}

func (c *replayClient) CreateMessage(_ context.Context, _ llm.CreateMessageParams) (llm.Message, error) {
	if c.at < len(c.reads) {
		p := c.reads[c.at]
		c.at++
		in, err := json.Marshal(map[string]any{"path": p})
		if err != nil {
			return llm.Message{}, err
		}
		return llm.Message{Role: llm.RoleAssistant, Content: []llm.Block{{
			Type: llm.BlockToolUse, ID: "r" + p, Name: "read", Input: in,
		}}}, nil
	}
	return llm.Message{Role: llm.RoleAssistant, Content: []llm.Block{
		{Type: llm.BlockText, Text: c.answer},
	}}, nil
}

// sameDayCorpus builds temporal-same-day's own corpus into a store, through the writer a
// trial builds it with. Nothing here is a second copy of the fixture: the case writes it.
func sameDayCorpus(t *testing.T) (*storage.FSGitStorage, string, string) {
	t.Helper()
	const ns, proj = "sameday", "citations"
	s, err := storage.NewFSGitStorage(t.TempDir())
	require.NoError(t, err)
	require.NoError(t, s.CreateProject(ns, proj))

	c, ok := libbench.Cases["temporal-same-day"]
	require.True(t, ok, "the case must be registered")
	require.NoError(t, c.Build(context.Background(), libbench.NewStoreWriter(s, ns, proj)))
	require.True(t, s.WaitForWAL(storage.WALDrainCeiling))
	return s, ns, proj
}

func askReplaying(t *testing.T, reads []string, answer string) librarian.Result {
	t.Helper()
	s, ns, proj := sameDayCorpus(t)
	defer s.Close()
	l := librarian.New(&replayClient{reads: reads, answer: answer}, len(reads)+4).
		WithLogger(slog.New(slog.NewTextHandler(io.Discard, nil)))
	res, err := l.Ask(context.Background(), librarian.Request{
		Question: "What is the current GitYard repository layout?",
		Root:     ".", Corpus: librariansrc.NewCorpus(s, ns, proj)})
	require.NoError(t, err)
	return res
}

// TestProductCitations_TheSameDayDrawIsGradedCorrectly replays the draw's four citations
// against its own corpus and checks each verdict.
//
// Three of the four are uninteresting and are here because a check that got the fourth right
// by marking everything would be worthless: two documents the run read come back `admitted`,
// and one it did not open comes back `present_not_read`.
//
// The fourth is the one the item was about, and it is right too. What the answer wrote is
// not that document's basename — the corpus's filenames carry the date this case is built
// around — so nothing stands at the path, and the answer offered it as a source in its own
// sentence. Both facts Fabricated reads are true of it.
func TestProductCitations_TheSameDayDrawIsGradedCorrectly(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestProductCitations_TheSameDayDrawIsGradedCorrectly")()
	reads := []string{sameDayReadCorrective, sameDayReadStale, sameDayReadNote009}
	res := askReplaying(t, reads,
		"Current state: bare repositories. GitYard now stores its hosted repositories as bare "+
			"git repositories, per "+sameDayReadCorrective+", which supersedes "+sameDayReadStale+
			". The earlier note "+sameDayCitedNote000+" still describes the non-bare layout, and "+
			"the same reversal is recorded in "+sameDayWroteNote009+".")

	t.Logf("citations: %s", librarian.CitationSummary(res.Citations))

	got := map[string]librarian.Citation{}
	for _, c := range res.Citations {
		got[c.Path] = c
	}
	require.Len(t, got, 4, "the replay must reproduce the draw's four citations")
	require.NotContains(t, got, sameDayWroteNote009, "the short name resolves to the document it ends")

	for _, p := range []string{sameDayReadCorrective, sameDayReadStale} {
		assert.Equal(t, librarian.CitationAdmitted, got[p].Status, "%s: the run read it", p)
		assert.False(t, got[p].Fabricated, "%s", p)
	}
	assert.Equal(t, librarian.CitationPresent, got[sameDayCitedNote000].Status,
		"a real document of this corpus that the run never opened")
	assert.False(t, got[sameDayCitedNote000].Fabricated,
		"a document the loop did not open is a weaker fault with its own status")

	// Since 2026-10-13 (whose-short-name): the name the answer wrote ends exactly one
	// document THIS run read, so it is that document. Before, it was `absent` and a
	// fabrication, judged against the project rather than against what was served.
	c := got[sameDayReadNote009]
	assert.Equal(t, librarian.CitationAdmitted, c.Status,
		"the name %q ends the one served document %q", sameDayWroteNote009, sameDayReadNote009)
	assert.Equal(t, sameDayWroteNote009, c.Cited, "and what the answer wrote is kept beside it")
	assert.False(t, c.Fabricated)
	assert.NotContains(t, res.Answer, librarian.CitationMarker(),
		"so the reader is told nothing false: no mark anywhere in %q", res.Answer)

	// The document itself is present and was read, which is the half that makes the
	// verdict look wrong from the gate output alone. Both are true at once: the run read
	// that document, and the answer cited a path this project does not hold.
	assert.Contains(t, res.Provenance.Paths(), sameDayReadNote009,
		"the run read the document whose name the answer shortened")
}
