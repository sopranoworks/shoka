package storage

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sopranoworks/shoka/pkg/document"
	"github.com/sopranoworks/shoka/pkg/recency"
	"github.com/sopranoworks/shoka/pkg/testspan"
)

// The pins for "the score decides, the date breaks ties".
//
// # The fixture, and why it is shaped this way
//
// One corpus, three populations, and a query of two terms that are BOTH common enough
// that neither is offered first because it is rare:
//
//	100 documents, NEWEST, containing "lantern" only
//	100 documents, older,  containing "beacon" only
//	  1 document,  OLDEST, containing BOTH
//
// Under selection by ARRIVAL — the terms most informative first, each term's documents
// newest first — the stream offers the 100 newest lantern documents before it reaches
// the oldest one, so with 30 seats the document that carries the whole query never gets
// in. Under selection by SCORE it is first, because it is the only document BM25 can
// score on both terms.
//
// That is the shape of the failure this change exists for, and it is why the fixture
// needs a hundred rivals rather than a handful: fewer than the seats and arrival order
// seats the answering document anyway, which measures nothing.
func scoreFixture(t *testing.T) *FSGitStorage {
	t.Helper()
	s, _ := newStore(t, Options{})
	require.NoError(t, s.CreateProject("ns", "proj"))
	write := func(path, text string) {
		_, err := s.Write(context.Background(), "sess", "ns", "proj", path, text, nil)
		require.NoError(t, err)
	}
	for i := 0; i < 100; i++ {
		write(fmt.Sprintf("2026-08-%02d-newer%03d.md", i%28+1, i),
			"this document mentions the lantern and says nothing further")
	}
	for i := 0; i < 100; i++ {
		write(fmt.Sprintf("2025-08-%02d-older%03d.md", i%28+1, i),
			"this document mentions the beacon and says nothing further")
	}
	write("2020-01-01-oldest-answer.md",
		"this document mentions the beacon and the lantern and says nothing further")
	require.True(t, s.WaitForWAL(WALDrainCeiling), "WAL drain: the postings must hold the writes")
	return s
}

// TestAnOldDocumentCarryingEveryTermIsSeated is §1's first reason, as a measurement.
//
// The answering document is the OLDEST in the corpus and a hundred newer documents carry
// one of the query's two terms. It takes a seat because BM25 ranks it first, and it takes
// the FIRST seat.
//
// It fails on d8c04e4's behaviour. With the gate keeping arrivals rather than the best
// (search's keepArrival), the document is offered at position 101 of the most informative
// term's stream, thirty seats are already taken by then, and it is not held at all.
func TestAnOldDocumentCarryingEveryTermIsSeated(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestAnOldDocumentCarryingEveryTermIsSeated")()
	s := scoreFixture(t)
	const answer = "2020-01-01-oldest-answer.md"

	c := termsOf(t, s, "ns", "proj", "beacon lantern")
	require.Greater(t, c.Len(), searchSeats(t, s, "ns", "proj"),
		"the ranked half is not seated at the caller's number: it is opened at twice "+
			"it, and `limit` is applied by the answer (search.C.arranged)")
	require.Contains(t, c.Keys(), answer, "the document carrying every query term must be held")
	require.Equal(t, answer, c.Keys()[0], "and the score puts it first")

	// It is not first because it is old — it is first in spite of that. Every place
	// behind it went to a NEWER document, which is what the date deciding ties looks
	// like once the score has decided everything it can.
	for _, k := range c.Keys()[1:] {
		require.NotEqual(t, answer, k)
	}
}

// TestAddingATermRaisesADocumentsRank is §1's second reason, and it is the property that
// makes narrowing a broad answer a usable move: a reader who gets too much adds a word,
// and the document containing both words must rise.
//
// One term: two hundred and one documents carry "beacon" or "lantern" alike, the answering
// one is the OLDEST of them, and every place in the half goes to a newer document that
// scores the same — so it is not retrieved at all. Two terms: it is first.
//
// The first assertion says "not held" again. It said so until f34d796, which opened the
// half at no width and made every document the term stream reached a member; the
// assertion then became one about the document's RANK, since the only thing that had
// changed was where it sat. The half is bounded again, so the fact is read where it is
// again the fact — a document a hundred places down is not in a set of twenty — and
// indexOfKey went with the assertion that needed it.
//
// Either form holds the same thing, which is the second assertion: what a reader does to
// reach that document is ADD A TERM, and the score must answer.
func TestAddingATermRaisesADocumentsRank(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestAddingATermRaisesADocumentsRank")()
	s := scoreFixture(t)
	const answer = "2020-01-01-oldest-answer.md"

	one := termsOf(t, s, "ns", "proj", "lantern")
	require.NotContains(t, one.Keys(), answer,
		"one term: it ties with a hundred newer documents, the date puts it last, and "+
			"the half is not wide enough to reach it")

	two := termsOf(t, s, "ns", "proj", "beacon lantern")
	require.Equal(t, answer, two.Keys()[0],
		"adding a term the document contains and its rivals do not must raise its rank")
}

// TestTheDateBreaksATieAndOnlyATie holds the other half of the score rule: where the
// score cannot separate two documents, the newer one takes the seat, and a reader can
// name why.
//
// The lantern documents are identical but for their dates, so BM25 scores them alike to
// the bit. The seats go to the newest of them, in date order.
func TestTheDateBreaksATieAndOnlyATie(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheDateBreaksATieAndOnlyATie")()
	s := scoreFixture(t)
	c := termsOf(t, s, "ns", "proj", "lantern")

	// The TYING documents, which are the ranking's leading run: the half is opened at
	// twice what the answer offers and every place in it goes to one of them, so the
	// fixture's one document with a different score is behind all of them or outside
	// the half entirely.
	keys := c.Keys()
	best := evaluationOf(c, keys[0])
	for i, k := range keys {
		if evaluationOf(c, k) != best {
			keys = keys[:i]
			break
		}
	}
	require.Greater(t, len(keys), 2)
	var prev string
	for i, k := range keys {
		got := evaluationOf(c, k)
		require.Equal(t, best, got, "%s: the fixture's scores must tie", k)
		d, ok := document.NewFileRef(k).Date()
		require.True(t, ok)
		if i > 0 {
			require.LessOrEqual(t, d, prev, "the tie is broken newest first")
		}
		prev = d
	}
}

// TestTheDateBreaksATieBetweenTwoNamesThatSayTheSameDay is the case the tie-break could
// not make until the rule's second step reached it.
//
// Two documents carry the SAME day in their names and score identically. A filename date
// has no time of day, so step 1 has nothing left to say about them — and until this the
// comparison fell through to a path comparison, which ordered a same-day pair by what it
// is called. The record can separate them, to the second, and now does.
//
// It fails without the fix in the only way that matters. The two documents share an
// ordering key (the same day in both names), so the postings' cursor hands them over in
// PATH order — a.md, then b.md — and the tie-break is the only thing that can reorder
// them. b.md landed later, so the answer is b.md first, and a comparison that fell
// through to the path leaves them exactly as they arrived.
func TestTheDateBreaksATieBetweenTwoNamesThatSayTheSameDay(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheDateBreaksATieBetweenTwoNamesThatSayTheSameDay")()
	s, _ := newStore(t, Options{})
	require.NoError(t, s.CreateProject("ns", "proj"))
	const text = "this document mentions the lantern and says nothing further"
	for _, p := range []string{"2026-08-19-a.md", "2026-08-19-b.md"} {
		_, err := s.Write(context.Background(), "sess", "ns", "proj", p, text, nil)
		require.NoError(t, err)
	}
	require.True(t, s.WaitForWAL(WALDrainCeiling), "WAL drain")
	markComplete(t, s)
	// The one that sorts LAST by path landed LATEST, so "newest first" and "by path"
	// give opposite answers and the assertion can only pass one way.
	landedAt(t, s, "2026-08-19-a.md", time.Date(2026, 8, 19, 9, 0, 0, 0, time.UTC))
	landedAt(t, s, "2026-08-19-b.md", time.Date(2026, 8, 19, 17, 0, 0, 0, time.UTC))

	c := termsOf(t, s, "ns", "proj", "lantern")
	keys := c.Keys()
	require.Len(t, keys, 2)
	require.Equal(t, evaluationOf(c, keys[0]), evaluationOf(c, keys[1]),
		"the two documents must score alike, or this is not a tie")
	require.Equal(t, []string{"2026-08-19-b.md", "2026-08-19-a.md"}, keys,
		"the same day in both names, so the RECORD orders them: b.md landed at 17:00 and "+
			"a.md at 09:00. A tie-break that fell through to the path would leave them in "+
			"the order the postings handed them over, which is a.md first.")
}

// TestTheTermRetrievalDecodesTheTermsPostingsAndReadsOnlyItsSeats is §2's statement, as
// numbers, and it is the honest half of what selecting by score costs.
//
// What the retrieval TOUCHES follows the query terms' document frequencies: a keepBest
// set cannot stop early, so every posting of every present term is decoded. What it HOLDS
// is the seats, and what it READS — the document, to find the part that answers — is one
// per seat. The report states both; this pins both.
func TestTheTermRetrievalDecodesTheTermsPostingsAndReadsOnlyItsSeats(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheTermRetrievalDecodesTheTermsPostingsAndReadsOnlyItsSeats")()
	const docs = 200
	s := termFixture(t, docs, func(i int) (string, string) {
		text := "the beacon is mentioned here, and nothing else is"
		if i == 0 {
			text += " lantern"
		}
		return fmt.Sprintf("2026-08-%02d-doc%03d.md", i%28+1, i), text
	})

	qterms := lexicalTokens("beacon lantern")
	src := s.termSourceFor("ns", "proj", qterms)
	require.NotNil(t, src)
	require.IsType(t, &indexTerms{}, src, "this test must measure the postings, not the fallback walk")
	require.Equal(t, docs, src.df("beacon"))
	require.Equal(t, 1, src.df("lantern"))

	counted := &countingSource{inner: src}
	taken := 0
	for range termStream(counted, qterms, recency.Range{}) {
		taken++
	}

	require.Equal(t, docs, taken, "every document either term names is offered")
	require.Equal(t, docs+1, counted.pulled,
		"and every posting of both terms is decoded: df(beacon)=%d plus df(lantern)=1", docs)
}

// TestLexicalIsPresentForExactlyTheDocumentsAQueryTermOccursIn is the contract clause at
// docs/contracts/mcp-v1.md#clause-search-lexical, held as written for the first time.
//
// It said "absent when no query term occurs in the file". Until this change it was
// absent for a good deal more than that: the number came from a table of what the term
// retrieval had YIELDED, so a substring match the retrieval never reached carried no
// `lexical` even when the query's words were in it. The number is now asked of the
// instrument for the rows the answer holds, so the clause and the code say the same
// thing.
func TestLexicalIsPresentForExactlyTheDocumentsAQueryTermOccursIn(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestLexicalIsPresentForExactlyTheDocumentsAQueryTermOccursIn")()
	s, _ := newStore(t, Options{})
	require.NoError(t, s.CreateProject("ns", "proj"))
	write := func(path, text string) {
		_, err := s.Write(context.Background(), "sess", "ns", "proj", path, text, nil)
		require.NoError(t, err)
	}
	// A hundred documents carrying the term, so the substring walk returns far more
	// than the ranked halves can seat and the two populations differ.
	for i := 0; i < 100; i++ {
		write(fmt.Sprintf("2026-08-%02d-has%03d.md", i%28+1, i),
			"the beacon is mentioned here and nothing else is")
	}
	write("2026-08-01-none.md", "nothing of the sort is written in this document")
	require.True(t, s.WaitForWAL(WALDrainCeiling), "WAL drain")

	res, err := s.SearchFilesHybrid(context.Background(), "ns", "proj", "beacon", "content", 10, "", "")
	require.NoError(t, err)
	require.Greater(t, len(res.Matches), searchSeats(t, s, "ns", "proj"),
		"the answer must hold more substring matches than the ranked halves seat")

	for _, m := range res.Matches {
		body, rerr := s.ReadFile("ns", "proj", m.Path)
		require.NoError(t, rerr)
		occurs := false
		for _, term := range lexicalTokens(body + " " + m.Path) {
			if term == "beacon" {
				occurs = true
				break
			}
		}
		if occurs {
			require.NotNil(t, m.Lexical, "%s: the query's term occurs in it", m.Path)
			require.Greater(t, *m.Lexical, 0.0, m.Path)
		} else {
			require.Nil(t, m.Lexical, "%s: no query term occurs in it", m.Path)
		}
	}
}
