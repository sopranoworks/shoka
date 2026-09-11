package storage

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sopranoworks/shoka/internal/storage/wal"
	"github.com/sopranoworks/shoka/pkg/recency"
	"github.com/sopranoworks/shoka/pkg/testspan"
)

// The ordering key in the postings is written TWICE, and both writes are the record's
// value. These pin what each of the two writes puts there, and what each operation leaves
// behind — §3 of the directive.
//
// The order of the two, stated once here and shown by every test below:
//
//	write API (indexPut, under the per-file lock, after the catalog op)
//	    the postings are written with the record AS IT STANDS — the document's previous
//	    landed instant, or unlanded for one that has never landed. The commit for THIS
//	    write does not exist yet: the WAL entry was appended a moment ago and the
//	    walworker commits it asynchronously.
//	commit-land (commitTimesApply, then indexOrderApply)
//	    the record is stamped with the landed commit's instant, and then read back and
//	    the document's postings are moved to the key it names.

// orderInPostings is where a document's postings actually sit, read out of the index
// rather than derived. Nothing in this file recomputes a key.
func orderInPostings(t *testing.T, s *FSGitStorage, path string) (string, bool) {
	t.Helper()
	ix := s.indexForRead("ns", "proj")
	require.NotNil(t, ix)
	return ix.LexOrderOf(path)
}

// recordedOrderKey is the key the RECORD names for a path — the value the postings must
// carry once the commit has landed.
func recordedOrderKey(t *testing.T, s *FSGitStorage, path string) string {
	t.Helper()
	cat := s.catalogForRead("ns", "proj")
	require.NotNil(t, cat)
	times, err := cat.CommitTimes([]string{path})
	require.NoError(t, err)
	ts, ok := times[path]
	require.True(t, ok, "%s has no record", path)
	return recency.At(ts).Key()
}

// TestTheKeyWrittenIsTheRecordsValue: after the commit lands, the key in the postings is
// the key the record's instant names — not an instant taken from a clock beside it.
func TestTheKeyWrittenIsTheRecordsValue(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheKeyWrittenIsTheRecordsValue")()
	s, _ := newStore(t, Options{})
	require.NoError(t, s.CreateProject("ns", "proj"))
	_, err := s.Write(context.Background(), "sess", "ns", "proj", "a.md", "the beacon", nil)
	require.NoError(t, err)
	require.True(t, s.WaitForWAL(WALDrainCeiling), "WAL drain")

	got, had := orderInPostings(t, s, "a.md")
	require.True(t, had)
	require.Equal(t, recordedOrderKey(t, s, "a.md"), got)
	require.Len(t, got, recency.KeyLen)
}

// TestAPostingIsWrittenUnlandedAndReKeyedAtLand is the two writes, seen one at a time,
// by calling the two hooks themselves — the write API's and the commit-land funnel's.
//
// Going through Write and waiting would only ever show the second state: the walworker
// commits within microseconds and the window between the two writes is not observable
// from outside. So this drives them directly, in the order commit.go drives them, and
// asserts what each leaves in the postings.
func TestAPostingIsWrittenUnlandedAndReKeyedAtLand(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestAPostingIsWrittenUnlandedAndReKeyedAtLand")()
	s, _ := newStore(t, Options{})
	require.NoError(t, s.CreateProject("ns", "proj"))

	// Write API: the postings exist before any commit does — a search made in that
	// window finds the document — and they sit at the unlanded key, the front of every
	// term's range.
	s.indexPut("ns", "proj", "a.md", []byte("the beacon"), "etag")
	before, had := orderInPostings(t, s, "a.md")
	require.True(t, had, "the postings exist before the commit lands")
	require.Equal(t, recency.Unlanded().Key(), before,
		"a document whose commit has not landed sits at the unlanded key")

	// Commit-land: the record is stamped, and then read back.
	landed := time.Date(2026, 8, 19, 14, 30, 5, 0, time.UTC)
	cat, err := s.catalogFor("ns", "proj")
	require.NoError(t, err)
	require.NoError(t, cat.PutCommitTime("a.md", landed))
	s.indexOrderApply(wal.Entry{Namespace: "ns", Project: "proj", Path: "a.md", Op: "write"})

	after, had := orderInPostings(t, s, "a.md")
	require.True(t, had)
	require.Equal(t, recency.At(landed).Key(), after, "the record's value, read back")
	require.Equal(t, recordedOrderKey(t, s, "a.md"), after)
	require.NotEqual(t, before, after, "landing moved it")

	// And every one of the document's postings moved with it, not just the lex_docs
	// header. It is read off the KEY SPACE, because a lookup resolves a stale key
	// forward on purpose (index.TestAStaleOrderingKeyStillFindsTheDocument) and so
	// would answer under either.
	ix := s.indexForRead("ns", "proj")
	require.NotNil(t, ix)
	require.Equal(t, after, ix.LexPostingsAt([]string{"beacon"}, before, "a.md")["beacon"].Order,
		"the stale key resolves forward")
	var keys []string
	for p := range ix.LexStream("beacon", nil, "", "") {
		keys = append(keys, p.Order)
	}
	require.Equal(t, []string{after}, keys, "nothing is stored under the old key any more")
}

// TestAnIdenticalRewriteMovesNoPosting: an identical rewrite lands NO commit (commitEntry
// returns early when the tree does not change), so the record does not move — and because
// the write-API key is the record's value rather than a clock reading, the postings do
// not move either. This is the case that would break if indexPut invented an instant.
func TestAnIdenticalRewriteMovesNoPosting(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestAnIdenticalRewriteMovesNoPosting")()
	s, _ := newStore(t, Options{})
	require.NoError(t, s.CreateProject("ns", "proj"))
	ctx := context.Background()
	_, err := s.Write(ctx, "sess", "ns", "proj", "a.md", "the beacon", nil)
	require.NoError(t, err)
	require.True(t, s.WaitForWAL(WALDrainCeiling), "WAL drain")
	before, had := orderInPostings(t, s, "a.md")
	require.True(t, had)

	_, err = s.Write(ctx, "sess", "ns", "proj", "a.md", "the beacon", nil)
	require.NoError(t, err)
	require.True(t, s.WaitForWAL(WALDrainCeiling), "WAL drain")

	after, had := orderInPostings(t, s, "a.md")
	require.True(t, had)
	require.Equal(t, before, after, "an identical rewrite moves nothing")
	require.Equal(t, recordedOrderKey(t, s, "a.md"), after)
}

// TestAMoveTakesTheDestinationsLandedOrder: the record retires the source and stamps the
// destination, and the postings follow. The source keeps nothing — its postings were
// deleted outright — and the destination's key is the move commit's, which is what
// "the move commit is the last commit that changed this path" means in the order.
func TestAMoveTakesTheDestinationsLandedOrder(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestAMoveTakesTheDestinationsLandedOrder")()
	s, _ := newStore(t, Options{})
	require.NoError(t, s.CreateProject("ns", "proj"))
	ctx := context.Background()
	_, err := s.Write(ctx, "sess", "ns", "proj", "a.md", "the beacon", nil)
	require.NoError(t, err)
	require.True(t, s.WaitForWAL(WALDrainCeiling), "WAL drain")
	// Back-date the source so the move's own instant is unmistakably different from it.
	markComplete(t, s)
	landedAt(t, s, "a.md", time.Date(2001, 3, 4, 5, 6, 7, 0, time.UTC))
	old, _ := orderInPostings(t, s, "a.md")

	_, _, merr := s.Move(ctx, "sess", "ns", "proj", "a.md", "b.md", nil)
	require.NoError(t, merr)
	require.True(t, s.WaitForWAL(WALDrainCeiling), "WAL drain")

	_, hadSource := orderInPostings(t, s, "a.md")
	require.False(t, hadSource, "the move source keeps no statistics at all")
	dst, hadDst := orderInPostings(t, s, "b.md")
	require.True(t, hadDst)
	require.Equal(t, recordedOrderKey(t, s, "b.md"), dst)
	require.NotEqual(t, old, dst, "the destination sits at the MOVE commit's instant")
}

// TestADocumentWithNoRecordSitsAtTheUnlandedKey is the record's absent case reaching the
// postings, under a COMPLETE marker — where a bucket miss IS the fact "this path has no
// landed commit" rather than "nothing has been derived yet".
func TestADocumentWithNoRecordSitsAtTheUnlandedKey(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestADocumentWithNoRecordSitsAtTheUnlandedKey")()
	s, _ := newStore(t, Options{})
	require.NoError(t, s.CreateProject("ns", "proj"))
	_, err := s.Write(context.Background(), "sess", "ns", "proj", "a.md", "the beacon", nil)
	require.NoError(t, err)
	require.True(t, s.WaitForWAL(WALDrainCeiling), "WAL drain")
	markComplete(t, s)

	neverLanded(t, s, "a.md")
	got, had := orderInPostings(t, s, "a.md")
	require.True(t, had, "it is still a document with statistics")
	require.Equal(t, recency.Unlanded().Key(), got)

	// And it is first in its term's range, and inside no range.
	qterms := lexicalTokens("beacon")
	src := s.termSourceFor("ns", "proj", qterms)
	require.NotNil(t, src)
	var order []string
	for h := range termStream(src, qterms, recency.Range{}) {
		order = append(order, h.Path)
	}
	require.Equal(t, []string{"a.md"}, order)
	var narrowed []string
	for h := range termStream(src, qterms, recency.RangeOf(recency.EarliestLabel, recency.LatestLabel)) {
		narrowed = append(narrowed, h.Path)
	}
	require.Empty(t, narrowed)
}
