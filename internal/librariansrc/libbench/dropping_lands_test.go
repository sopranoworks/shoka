package libbench

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sopranoworks/shoka/internal/storage"
	"github.com/sopranoworks/shoka/pkg/document"
	"github.com/sopranoworks/shoka/pkg/search"
	"github.com/sopranoworks/shoka/pkg/testspan"
)

// Dropping is what the seats are FOR; saying so is the rest of the specification. These
// lands hold the half of the saying that nothing pinned before: a ranked half's gate
// refusing a seat, and the tie rule that sends the newer document to a seat two documents
// scored alike for — both through the door, on an answer, and both VERIFIED before any
// answer result is measured (the rule reports/2026-08-24-the-road-to-the-spread.md
// states: a result about a stage is worth what its fixture is worth, so the fixture is
// checked first, on what the question actually retrieves).
//
// What is already pinned and stays pinned elsewhere: the answer refusing rows past
// `limit` (TestAnAnswerThatStoppedAtItsLimitSaysSo) and a full POOL not being a cut answer
// (TestAFullPoolIsNotACutAnswer), both beside the stage.

// landLimit is the caller's number these lands ask at. The halves open at twice what the
// answer offers (derive.go), so the seats a question's limit opens are 2*landLimit — the
// shipped rule referenced, not a number measured here.
const landLimit = 3

// wideLimit is a limit large enough that no half can refuse this corpus and the answer's
// own cut removes nothing: the same land, asked so that neither ceiling is reached.
const wideLimit = 40

// exemptFrom reports whether a row was found by the substring walk — the provenance the
// contract gives such a row. A document the walk found is offered whatever the limit is
// (docs/contracts/mcp-v1.md#clause-search-superset), which is what makes the third land
// below able to separate a refused SEAT from a removed ADDITION.
func exemptFrom(m storage.SearchMatch) bool { return m.Match == "exact" || m.Match == "both" }

// scoredRows is how many of an answer's rows the TERM instrument scored non-zero — nil
// Lexical is "no query term occurs in the file", which is not a score of 0 (answer.go).
func scoredRows(ms []storage.SearchMatch) int {
	n := 0
	for _, m := range ms {
		if m.Lexical != nil {
			n++
		}
	}
	return n
}

// aWordEveryDocumentHolds is a word from the corpus's own boilerplate that every generated
// document contains, chosen deterministically (most documents first, then alphabetically)
// off the manifest. It is what the third land asks, because a single word that is a
// literal substring of every document makes every row a substring match — and a substring
// match is exempt from the limit, which is the only way to ask an answer about a refused
// seat with the limit's own cut held out of the way.
func aWordEveryDocumentHolds(t *testing.T, c *GenCorpus) string {
	t.Helper()
	freq := map[string]int{}
	for _, d := range c.Docs {
		seen := map[string]bool{}
		for _, w := range strings.Fields(strings.ToLower(d.Text())) {
			w = strings.Trim(w, ".,;:!?#*-—()[]`'\"")
			if len(w) < 4 || seen[w] {
				continue
			}
			seen[w] = true
			freq[w]++
		}
	}
	type wf struct {
		w string
		n int
	}
	all := make([]wf, 0, len(freq))
	for w, n := range freq {
		all = append(all, wf{w, n})
	}
	sort.Slice(all, func(i, j int) bool {
		if all[i].n != all[j].n {
			return all[i].n > all[j].n
		}
		return all[i].w < all[j].w
	})
	require.NotEmpty(t, all)
	require.Equal(t, len(c.Docs), all[0].n,
		"the land needs a word EVERY document holds, so that every row is a substring match")
	return all[0].w
}

// refusingLand is the corpus both truncation lands are asked of: small enough that the
// arithmetic is checkable by hand, and generated at a stated seed.
//
// # Every document but the answering one discusses the question's topic (2026-09-09)
//
// The land's whole premise is that the TERM instrument scores more documents than a ranked
// half has seats — the halves open 2*landLimit = 6 — and the two requires below read that
// count off the answer rather than asserting it about the corpus. Until 2026-09-09 the
// corpus carried no near-misses at all and all fourteen documents scored anyway, because
// the question's ORDINARY words (`what`, `is`, `the`, `of`) are in every generated document
// and the term half searched them. Its two content words are the topic's minted subject and
// relation, which no other document holds at any overlap level — measured at 0, 0.25, 0.5,
// 0.75 and 1.0, exactly one document scores — so when the term half stopped searching
// ordinary words the count fell to ONE, the answer came back thirteen rows and the land
// stopped posing anything (`open.md` DX).
//
// NearMissLevels is the generator's own axis for "documents that discuss the topic and do
// not answer it", and the level is Documents-1 rather than a number chosen for its effect:
// every document but the answering one is about the question's subject, which is the
// condition a ranked half is asked to refuse a seat under. Measured 2026-09-09 at that
// level: 14 documents, 14 rows asked wide, all 14 scored, 8 refused, and `truncated` at
// limit 3.
func refusingLand(t *testing.T) (*indexedCorpus, GenQuestion, *GenCorpus) {
	t.Helper()
	return stageLand(t, 0x0D0DA001, func(s *Spec) {
		s.Documents = 14
		s.MinLines, s.MaxLines = 10, 14
		s.NearMissLevels = []int{s.Documents - 1}
	}, nil)
}

func ask(t *testing.T, ic *indexedCorpus, phrase string, limit int) storage.HybridSearchResult {
	t.Helper()
	res, err := ic.store.SearchFilesHybrid(context.Background(), genRunNS, genRunProject, phrase, "content", limit, "", "")
	require.NoError(t, err)
	require.False(t, res.Degraded, "the land's answer is the built path's, not the degrade's")
	return res
}

// TestDroppingLand_ARankedHalfRefusesAndTheAnswerSaysSo is §1a's land and §2a's pins.
//
// The land is verified first, and the three numbers §1a asks for are quoted before any
// answer result appears anywhere below: how many documents the term instrument scores
// non-zero, how many seats the field opens at the question's limit, and therefore how many
// the gate refuses. A land where every scored document fits poses nothing, so that is
// asserted rather than hoped for.
//
// Then the pins:
//
//   - on the refusing land, the answer carries `truncated`;
//   - on the SAME corpus asked so that nothing is refused and the limit removes nothing,
//     it does not.
//
// What records it is the LIMIT and not the gate — see
// TestDroppingLand_ARefusedSeatIsNotWhatTheAnswerSays, which is the same corpus asked so
// the two come apart, and the report for the code path.
func TestDroppingLand_ARankedHalfRefusesAndTheAnswerSaysSo(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestDroppingLand_ARankedHalfRefusesAndTheAnswerSaysSo")()
	ic, q, corpus := refusingLand(t)

	// ---- the land, verified, before any `truncated` is read ----
	//
	// Asked wide, no half can refuse and the answer's cut removes nothing, so the rows
	// ARE what the term instrument scored: the count is read off the answer rather than
	// asserted about the corpus.
	wide := ask(t, ic, q.Text, wideLimit)
	scored := scoredRows(wide.Matches)
	require.Equal(t, len(corpus.Docs), len(wide.Matches),
		"asked wide, the answer holds the whole corpus, so nothing is scored out of sight")
	require.Equal(t, len(wide.Matches), scored,
		"every row carries the term instrument's number")

	seats := 2 * landLimit // the halves open at twice what the answer offers (derive.go)
	refused := scored - seats
	t.Logf("refusing land: question %q over %d documents; the term instrument scores %d of them non-zero; "+
		"at limit=%d the field opens %d seats in a ranked half; %d are refused",
		q.Text, len(corpus.Docs), scored, landLimit, seats, refused)
	require.Greater(t, refused, 0,
		"a land where every scored document fits poses nothing")

	// The complement land's verification, also before any result: asked wide, the same
	// half refuses nobody and the answer's own limit removes nothing.
	wideSeats := 2 * wideLimit
	require.LessOrEqual(t, scored, wideSeats,
		"asked wide, every scored document is seated: %d scored, %d seats", scored, wideSeats)
	wideAdditions := 0
	for _, m := range wide.Matches {
		if !exemptFrom(m) {
			wideAdditions++
		}
	}
	require.LessOrEqual(t, wideAdditions, wideLimit,
		"asked wide, the limit is not reached either: %d additions, limit %d", wideAdditions, wideLimit)
	t.Logf("refuses-nobody land: %d scored, %d seats (nothing refused), %d additions, limit %d (nothing removed)",
		scored, wideSeats, wideAdditions, wideLimit)

	// ---- §2a: what the answer says ----
	cut := ask(t, ic, q.Text, landLimit)
	t.Logf("at limit=%d: %d rows, truncated=%v", landLimit, len(cut.Matches), cut.Truncated)
	require.True(t, cut.Truncated,
		"a ranked half refused %d documents and the answer offers fewer than it held: the answer says so", refused)

	t.Logf("asked wide: %d rows, truncated=%v", len(wide.Matches), wide.Truncated)
	require.False(t, wide.Truncated,
		"nothing was refused and nothing was removed, so there is nothing to say")
}

// TestDroppingLand_ARefusedSeatIsWhatTheAnswerSays separates the two things the pin above
// cannot: a ranked half REFUSING a seat, and the answer's own limit REMOVING an addition.
//
// The same corpus, asked one word that every document contains literally. The gate refuses
// exactly as before — more documents carry the term than the half has seats — but every
// row is a substring match, and a substring match is offered whatever the limit is, so the
// answer's own cut removes nothing. What is left is a search in which a ranked half refused
// and NOTHING ELSE did.
//
// The answer says so. This is the one thing only this land can pin: not that some ceiling
// was reached, but that THE SEATS' ceiling reaches R on its own, with the limit's held out
// of the way.
//
// This test was named TestDroppingLand_ARefusedSeatIsNotWhatTheAnswerSays and required
// `truncated` to be FALSE here, with the route's dead ends quoted in its failure message as
// though they were the design. They were the defect: the mark the gate writes (C.admit) was
// dropped at the fusion, which kept only the receiver's (C.RRF), and again at C.Then, which
// read it only from a side bounding theAnswer. Both now carry it. The old assertion is the
// shape the defect had, and a suite that was green over it is why the requirement went
// unimplemented.
func TestDroppingLand_ARefusedSeatIsWhatTheAnswerSays(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestDroppingLand_ARefusedSeatIsWhatTheAnswerSays")()
	ic, _, corpus := refusingLand(t)
	word := aWordEveryDocumentHolds(t, corpus)

	// Asked at search.BandNormal, not through ask()'s SearchFilesHybrid: since open.md
	// item BC (2026-09-12) that door asks at BandLoose, which admits every document
	// with a vector — and every document in this land has one (Config{Vector: true}
	// embeds the whole corpus with no per-document opt-out). This land's whole point
	// is a corpus where the TERM half overflows and the MEANING half does not, and
	// under BandLoose that separation is no longer constructible: the meaning half
	// would be offered all 14 documents regardless of any of them being unrelated. The
	// property this test holds — that the fusion's own refusal-mark (C.admit) travels
	// through to R whichever half wrote it — does not depend on search_files' own
	// default; it is exercised at the band that actually isolates the term half's
	// overflow, exactly as internal/storage's TestATermOnlyRowCarriesTheCosineMeasuredForIt
	// now does for the same reason. Every row here is a substring match (exemptFrom
	// true), so `boundAnswer`'s additions-vs-answer distinction does not affect what is
	// asserted below.
	res, err := ic.store.SearchFilesHybridAtBand(context.Background(), genRunNS, genRunProject,
		word, "content", landLimit, "", "", search.BandNormal)
	require.NoError(t, err)
	require.False(t, res.Degraded, "the land's answer is the built path's, not the degrade's")

	// ---- the land, verified, before the answer's mark is read ----
	scored := scoredRows(res.Matches)
	seats := 2 * landLimit
	refused := scored - seats
	additions := 0
	for _, m := range res.Matches {
		require.True(t, exemptFrom(m),
			"every row is a substring match, so no row is an addition the limit could remove: %s carries %q",
			m.Path, m.Match)
		if !exemptFrom(m) {
			additions++
		}
	}
	// And WHICH half overflowed, measured on the same answer: a row the meaning
	// retrieval returned carries `semantic`, `both` or `lexical_semantic` (item GP —
	// the meaning half admitted it AND the term half separately measured it). This
	// land is the term half's overflow alone — the cosine half was offered fewer
	// documents than it has seats, so it refused nobody and cannot be what marks the
	// answer.
	byMeaning := 0
	for _, m := range res.Matches {
		if m.Match == "semantic" || m.Match == "both" || m.Match == "lexical_semantic" {
			byMeaning++
		}
	}
	require.Equal(t, len(corpus.Docs), len(res.Matches),
		"the walk found every document, so nothing is scored out of sight")
	require.Equal(t, len(res.Matches), scored, "every row carries the term instrument's number")
	require.Greater(t, refused, 0, "the same gate refuses, or this land separates nothing")
	require.LessOrEqual(t, byMeaning, seats,
		"the meaning half was offered %d documents and has %d seats, so it refused nobody", byMeaning, seats)
	require.LessOrEqual(t, additions, landLimit,
		"and the limit removes nothing: %d additions, limit %d", additions, landLimit)
	t.Logf("discriminating land: word %q, %d documents scored non-zero by the term instrument, "+
		"%d returned by the meaning retrieval, %d seats per half at limit=%d, %d refused by the term half "+
		"and none by the meaning half; %d rows, all substring matches, %d additions — the limit removes nothing",
		word, scored, byMeaning, seats, landLimit, refused, len(res.Matches), additions)

	// ---- and the answer says so ----
	t.Logf("truncated=%v with %d seats refused and nothing removed", res.Truncated, refused)
	require.True(t, res.Truncated,
		"a ranked half refused %d documents and nothing else dropped anything: the mark the gate writes "+
			"(C.admit) travels through the fusion (C.RRF) and the merge (C.Then) to R, whatever the seats "+
			"bounded", refused)
}

// twinLines is the body both tied documents carry, byte for byte: alien mass — words no
// generated vocabulary contains — with the question's subject word placed `reps` times.
// Identical text is what makes the term instrument score them EXACTLY alike, and the alien
// mass is what keeps their meaning far enough from the question that no meaning half ever
// holds them, so the term gate is the only thing that can seat them.
func twinLines(word string, reps int) []string {
	body := make([]string, 0, 6)
	for i := 0; i < 6; i++ {
		line := make([]string, 0, 7)
		for j := 0; j < 7; j++ {
			line = append(line, alienWords[(i*7+j)%len(alienWords)])
		}
		body = append(body, strings.Join(line, " "))
	}
	for r := 0; r < reps; r++ {
		body[r%6] = word + " " + body[r%6]
	}
	return body
}

const (
	tieOlder = "plants/2026-06-01-tie-twin.md"
	tieNewer = "plants/2026-06-09-tie-twin.md"
)

// TestDroppingLand_TheTieGoesToTheNewerDocument is §1b's land and §2b's pins.
//
// The land: two planted documents with the same body, so the term instrument scores them
// exactly alike, and four planted leaders plus the generated answering document above them
// — five documents over two tied ones, into a half with 2*limit seats. The two compete for
// the last seat and one of them is refused.
//
// The older of the two sorts FIRST by path, which is the point: `ranksAbove` is score, then
// the corpus's own order newest-first, then the key. A comparator that skipped the middle
// step and fell through to the key would seat the older, so the answer distinguishes the
// rule from luck rather than agreeing with both.
//
// Everything §1b asks is measured and quoted before the answer's order is read: the two
// scores from the door's own instrument, shown equal; the two days the rule reads from
// their names, shown different; and the path order.
func TestDroppingLand_TheTieGoesToTheNewerDocument(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestDroppingLand_TheTieGoesToTheNewerDocument")()
	var phrase string
	ic, _, _ := stageLand(t, 0x0D0DA003, func(s *Spec) {
		s.Documents = 12
		s.MinLines, s.MaxLines = 10, 10
	}, func(c *GenCorpus) {
		topic := c.Lexicon.Topics[c.Docs[0].Topic]
		// Two words of the question's own vocabulary, asked as a phrase no planted
		// document contains literally — so neither twin is a substring match, and
		// neither is exempt from the limit.
		phrase = topic.Subject + " " + topic.Relation
		for i := 0; i < 4; i++ {
			plantDoc(c, fmt.Sprintf("plants/2026-03-1%d-leader.md", i), twinLines(topic.Subject, 2))
		}
		plantDoc(c, tieOlder, twinLines(topic.Subject, 1))
		plantDoc(c, tieNewer, twinLines(topic.Subject, 1))
	})

	// ---- the land, verified, before any order is read ----
	wide := ask(t, ic, phrase, wideLimit)
	var lexOlder, lexNewer *float64
	above := 0
	for _, m := range wide.Matches {
		switch m.Path {
		case tieOlder:
			lexOlder = m.Lexical
		case tieNewer:
			lexNewer = m.Lexical
		}
	}
	require.NotNil(t, lexOlder, "the older twin is a term hit")
	require.NotNil(t, lexNewer, "the newer twin is a term hit")
	require.Equal(t, *lexOlder, *lexNewer,
		"the tie must be EXACT or the tie rule is not what decides: %.9f vs %.9f", *lexOlder, *lexNewer)
	for _, m := range wide.Matches {
		if m.Path != tieOlder && m.Path != tieNewer && m.Lexical != nil && *m.Lexical > *lexOlder {
			above++
		}
		if m.Path == tieOlder || m.Path == tieNewer {
			require.False(t, exemptFrom(m),
				"neither twin is a substring match, so neither reaches the answer around the seats: %s carries %q",
				m.Path, m.Match)
		}
	}

	// The two instants, as the rule that decides reads them: the day in the name, which
	// is step one of doctime.Of and the step this pair never gets past.
	dayOlder, datedOlder := document.NewFileRef(tieOlder).Date()
	dayNewer, datedNewer := document.NewFileRef(tieNewer).Date()
	require.True(t, datedOlder)
	require.True(t, datedNewer)
	require.NotEqual(t, dayOlder, dayNewer, "the two must be separable BY THE RULE, or nothing is exercised")
	require.Less(t, tieOlder, tieNewer,
		"the OLDER must sort first by the last key, so a comparator that fell through to it answers wrongly")

	seats := 2 * landLimit
	t.Logf("tie land: phrase %q; %s and %s both score %.9f from the door's own instrument; "+
		"their days are %v and %v; the older sorts first by path (%q < %q); "+
		"%d documents outrank them and the half opens %d seats at limit=%d, so the two compete for the last one",
		phrase, tieOlder, tieNewer, *lexOlder, dayOlder, dayNewer, tieOlder, tieNewer,
		above, seats, landLimit)
	require.Equal(t, seats-1, above,
		"the land is built so the tie lands exactly on the last seat: %d above, %d seats", above, seats)

	// ---- §2b: which of the two the answer holds ----
	res := ask(t, ic, phrase, landLimit)
	paths := make([]string, 0, len(res.Matches))
	for _, m := range res.Matches {
		paths = append(paths, m.Path)
	}
	t.Logf("at limit=%d the answer is %v", landLimit, paths)
	require.Contains(t, paths, tieNewer,
		"the tie goes to the NEWER document: it takes the last seat")
	require.NotContains(t, paths, tieOlder,
		"and the older does not — a comparator that skipped the corpus's own order and fell through to the "+
			"key would have seated this one, because it sorts first by path")
}
