package search

// slotRelevanceBand is how far below the best cosine in an answer a document may sit and
// still be allowed to win the recency place.
//
// It is the midpoint of a measured separation, not a tuned constant. On the 2026-08-06
// reproduction pair the document that SHOULD win the place sat 0.008 and 0.035 below the
// best row on the two queries; the unrelated newer document that actually took it sat
// 0.156 and 0.219 below. 0.10 is as near the middle of 0.035…0.156 as a round number
// gets, so it carries roughly equal margin against admitting the wrong document and
// against excluding the right one.
//
// A RELATIVE band, not an absolute floor: cosines are not comparable across queries —
// 0ac046b measured a working query's spread at 0.0966 against a failing one's 0.0246 — so
// "within this far of the best answer we found" is a question the numbers can answer, and
// "above 0.6" is not.
//
// It was pkg/librarian's, and it moved here with the decision it belongs to. The value and
// the measurement behind it are unchanged.
//
// # Re-examined 2026-09-04 (open.md H), when the cosine threshold left the product
//
// The question put to it: what does it band, do the seats subsume it as they subsume the
// similarity floor, and if not, why is it not a threshold on the same footing?
//
// What it bands is ELIGIBILITY for one read place — whether the newest row of the answer
// may take the temporally oldest of the caller's read places — and nothing else. The
// seats do not subsume it: the place exists to reach PAST the answer's head, into the
// remainder the seats hand on (C.diversified keeps it for exactly this), so "within the
// seats" is every row in the ranking and says nothing about whether the newest of them
// is about the question. Without the band the measured failure returns — over twelve
// real queries an unconstrained place promoted an off-query document 4, then 8, 8, 8
// times as the pool widened (2026-08-06 §2.5) — and the seats were in place for all of
// it.
//
// It is not on the retired floor's footing, on three counts. It REMOVES NOTHING: a row
// it declines stays in the answer at its rank and the judge saw exactly what it would
// have seen — the floor's harm, material taken from the reranker, has no counterpart
// here. It is RELATIVE, a gap from the answer's own best rather than a place on the
// scale, so it does not carry an embedder's offset. And it acts on ONE place, so what
// it costs is one read of one document and never the answer's content.
//
// What it shares with the floor is that its VALUE is a measured number — the midpoint
// of one reproduction pair — and knowing the right value is knowing the answer applies
// to it as much as to any cosine. It is kept because the rule it enforces is needed and
// the seats cannot enforce it; its value is provisional and is recorded as such in
// open.md rather than promoted to a calibrated property.
//
// # Decided 2026-09-12 (open.md item BA): the fixed midpoint stays; a spread-derived band
// was considered and rejected
//
// The one candidate for "what the gap is a function of" is the answer's own dispersion
// (spreadOf, spread.go) — a band of, say, some multiple of the answer's spread instead of
// a fixed 0.10. It was rejected here, not adopted, because it does not remove the
// measurement problem it was meant to fix: it moves the single number this comment already
// admits is provisional (0.10, one reproduction pair's midpoint) onto a NEW single number
// (a coefficient on spreadOf) that would need grounding from the same one pair — no
// second corpus, no second failure mode, and no argument from what a slot IS rather than
// from what one pair measured. never.md's *Numbers and measurement* forbids tuning a
// constant to make a case pass; deriving a spread coefficient from the same case that
// produced 0.10 would be exactly that, wearing a relative shape instead of an absolute
// one. A provisional constant, stated as provisional and dated, is the more honest form
// until a second, independent measurement exists to argue a function from.
const slotRelevanceBand = 0.10

// slotBandEpsilon absorbs binary floating-point representation error at the band's edge.
// Neither 0.1 nor 0.7 nor 0.8 is exactly representable, and 0.8 - 0.7 evaluates to
// 0.10000000000000009 — strictly greater than 0.1 — so a document sitting exactly one band
// below the best would be rejected by an exact comparison, for reasons that have nothing
// to do with relevance.
const slotBandEpsilon = 1e-9

// reading is WHICH of the answer's rows the caller is to read, as positions in the rows
// it is being handed.
//
// # Why the path decides this at all
//
// Because two of the three things the decision needs are the path's and cross no boundary
// otherwise: what the JUDGE promoted, and what the meaning retrieval MEASURED. A consumer
// that chose read places from the rows alone was choosing without them — which is what
// pkg/librarian.recencySlotReads had become. It had a `protected` set once (the paths the
// cross-encoder picked) and lost it when the judge moved inside the derivation, because "the
// judge moved me" is not a thing a row carries or should carry. The consequence was a
// consumer able to spend a read place on a date that the judge had seated by reading the
// query and the passage together.
//
// The third thing — how many places there are, and what the caller has already put in front
// of its reader — IS the consumer's, and it arrives in the QUESTION (Q.Reading), which is
// where a caller says what kind of caller it is. That is the same seam Q.BoundingTheAnswer
// uses and for the same reason.
//
// # The rule, unchanged in substance
//
// The top `places` rows are read. At most ONE of those places may instead go to a row
// further down (the bounded recency slot, redesign §2.3), and only when that row is
// STRICTLY newer than every row already inside the places. The place it takes is the
// temporally OLDEST of them, never the first — evicting the oldest makes "never evict the
// newest inside" a theorem rather than a special case, and index 0 is inviolable because
// the best row is what the whole ranking exists to find.
//
// Three conditions decline the promotion outright:
//
//   - Nothing outside is strictly newer than the newest inside. A stable-topic query whose
//     top rows are already the newest spends nothing.
//   - The candidate is not RELEVANT enough (slotRelevanceBand). The place exists to
//     correct a ranking's blindness to recency, not to hand it to whatever is newest: over
//     12 real queries as the pool widened, an unconstrained place promoted an off-query
//     document 4, then 8, then 8, then 8 times (2026-08-06 bisection §2.5).
//   - The place that would be spent was won by the JUDGE. A seat a cross-encoder chose by
//     reading the query and the passage together is not a date's to take; on the measured
//     q005 the judge seated the answering document at 3 and the slot evicted exactly that
//     seat for a newer near-miss. It DECLINES rather than picking a different victim,
//     because the oldest non-first place is the principled choice and evicting anyone else
//     reintroduces the failure 1c4c56b fixed under a new name.
//
// # What is NOT here, and it went deliberately
//
// The "must carry a date" condition. pkg/librarian's version asked whether a row had a date
// LABEL and skipped it when it did not, because it had no order for an undated hit. Here
// every document has one: the corpus's own rule (Corpus.Compare) places a document the
// record cannot date at the unlanded position, which is the newest there is and is the
// honest answer for a document written moments ago. So the filter has no counterpart
// inside, exactly as it has none in C.keptAdditions, and the guarantee widens from "the
// newest DATED row" to "the newest row".
//
// # An unmeasured answer
//
// A corpus with no meaning half measures no cosine at all, and treating that as "nothing
// was close enough" would silently switch the place off for every embedder-less
// deployment. So when NOTHING in the answer carries a similarity, every row is eligible and
// the behaviour is what it was before the band existed. A row with no similarity inside an
// answer that HAS them is a different case — a document with no stored vector yet — and it
// is ineligible: it cannot be shown to be competitive, and admitting it would reopen the
// hole for precisely the newest, least-vetted documents.
// SlotSimilarityTop is the best cosine among an answer's rows, and whether any cosine was
// measured in it at all.
//
// It returns the TOP rather than a precomputed floor so eligibility can be decided on the
// GAP (top - row <= band), which is what the rule actually says. Subtracting first and
// comparing against the difference is not the same thing in binary floating point: 0.80 -
// 0.10 is 0.7000000000000001, so a row at exactly 0.70 — a document precisely one band
// below the best — would be rejected by a floor comparison and admitted by a gap
// comparison.
//
// Exported alongside SlotEligible and SlotEvictee so that a diagnostic which wants to
// evaluate this rule evaluates the SHIPPED one rather than a copy of it. They are pure
// functions of rows and numbers: they are not a way into a field, they hold no state and
// they decide nothing on their own — C.reading is the decision, and it is what calls them.
func SlotSimilarityTop(rows []Match) (top float64, measured bool) {
	for _, r := range rows {
		if r.Similarity != nil && (!measured || *r.Similarity > top) {
			top, measured = *r.Similarity, true
		}
	}
	return top, measured
}

// SlotEligible reports whether a row may WIN the recency place: when the answer has
// cosines at all, it must be within slotRelevanceBand of the best one.
//
// UNMEASURED (measured false) is the case that must NOT be read as "irrelevant": a corpus
// with no meaning half measures nothing, which is byte-identical to "nothing was close
// enough", and treating it that way would silently switch the place off for every
// embedder-less deployment. So every row stays eligible and the behaviour is exactly what
// it was before the band existed. A row with no similarity inside an answer that HAS them
// is a different thing — a document with no stored vector yet — and it is ineligible: it
// cannot be shown to be competitive, and admitting it would reopen the hole for precisely
// the newest, least-vetted documents.
//
// What is NOT asked is whether the row carries a DATE. pkg/librarian's version asked, and
// skipped a row that did not, because it had no order for an undated hit. Here the corpus
// orders every document (Corpus.Compare): one the record cannot date sits at the unlanded
// position, which is the newest there is and is the honest answer for a document written
// moments ago. The filter has no counterpart inside, exactly as it has none in
// C.keptAdditions, and the guarantee widens from "the newest DATED row" to "the newest row".
func SlotEligible(row Match, top float64, measured bool) bool {
	if !measured {
		return true
	}
	if row.Similarity == nil {
		return false
	}
	return top-*row.Similarity <= slotRelevanceBand+slotBandEpsilon
}

// SlotEvictee is WHICH of the read places a promotion spends: the temporally OLDEST of
// them, never the first. `later` is a strict "is a later than b" over the rows.
//
// # The measured failure
//
// The place spent used to be places-1 — the lowest-ranked one, whoever happened to be
// standing there. Relevance rank says nothing about recency, and on the query the Order-ID
// question actually issues, `rohrpost Order ID`, the document standing there was the
// answer: a report about event plumbing that mentions minting once displaced the document
// that settles the question, and ten of ten cold runs then answered from the superseded
// investigation (2026-08-07 §3.2). The document thrown out was the NEWEST row inside the
// places — the very row the promotion's own comparison had just used as its bar.
//
// Evicting the oldest makes "never evict the newest inside" a theorem rather than a
// special case: the oldest and the newest are the same row only when the places are
// temporally uniform, and then no ordering information is being destroyed because there is
// none. Index 0 is excluded — something has to be inviolable or a recency award could
// delete the single best row, which is what the whole ranking exists to find.
//
// A tie ADVANCES the choice, so on a set carrying no ordering information at all the
// answer is places-1: with no recency to compare, the rule degrades to what it was before
// recency chose rather than to an arbitrary row.
func SlotEvictee(places int, later func(a, b int) bool) int {
	evict := -1
	for i := 1; i < places; i++ {
		if evict < 0 || !later(i, evict) {
			evict = i
		}
	}
	if evict < 0 {
		return places - 1
	}
	return evict
}

// reading is the decision, over the answer's candidates and the rows made from them —
// index for index, because the rows were made from these candidates in this order.
func (c C) reading(held []Candidate, rows []Match) []int {
	places := c.q.in.readPlaces
	if places <= 0 || len(held) == 0 {
		return nil
	}
	if places > len(held) {
		places = len(held)
	}
	reads := make([]int, 0, places)
	for i := 0; i < places; i++ {
		reads = append(reads, i)
	}
	if places >= len(held) {
		return reads
	}

	// The bar for relevance is taken over the WHOLE answer, so it is the same number
	// whichever row is being judged.
	top, measured := SlotSimilarityTop(rows)
	// later is the corpus's own order over two documents, read strictly: a pair the rule
	// cannot separate is not "later", so a tie never fires the promotion.
	later := func(a, b int) bool {
		return c.q.in.corpus.Compare(held[a].chunk.File(), held[b].chunk.File()) < 0
	}

	// The newest row already inside the places. It is the bar, and it is deliberately
	// unconstrained by relevance: it is not a candidate, it is the statement "everything
	// being read already is at least this recent".
	inside := 0
	for i := 1; i < places; i++ {
		if later(i, inside) {
			inside = i
		}
	}
	// The newest eligible row strictly outside them. One the caller has already put in
	// front of its reader is not eligible: promoting it would spend a place to display
	// that it was already shown, which is strictly worse than either document's content.
	best := -1
	for i := places; i < len(held); i++ {
		if !SlotEligible(rows[i], top, measured) || c.q.servedAlready(rows[i].Path) {
			continue
		}
		if best < 0 || later(i, best) {
			best = i
		}
	}
	if best < 0 || !later(best, inside) {
		return reads
	}

	evict := SlotEvictee(places, later)
	// A seat the judge won is not the slot's to spend. It DECLINES rather than picking a
	// different victim, because the oldest non-first place is the principled choice and
	// evicting anyone else reintroduces the failure 1c4c56b fixed under a new name.
	if c.promoted[held[evict].Key()] {
		return reads
	}
	reads[evict] = best
	return reads
}
