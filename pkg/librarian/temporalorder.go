package librarian

import (
	"fmt"
	"sort"
)

// Temporal position within one result set.
//
// # The measured failure
//
// When several documents carry the same date in their annotation, the date is visible on
// every one of them and cannot tell them apart. A model says so in as many words:
// "No later document supersedes this; the report of that date is the most recent evidence."
//
// The information the reader needs is not the date. It is the RELATION: which of these
// five came after the others. Shoka holds it — the git commit time is the same-day
// tie-break HitLater uses to decide the recency slot and the truncation guarantee — and
// ORDERING documents by it is not enough: it has to be stated to the reader.
//
// # What is stated, and what is not
//
// The annotation states a POSITION IN TIME among the documents in the same result set:
// "3rd newest of 10". That is a fact about dates and commit times, both of which the
// corpus holds. It is NOT a claim that one document supersedes another — nothing here
// knows that, and a document that is merely later is not thereby a correction. The
// difference matters: a prompt clause telling the model only to prefer the newest gets
// back a confident INVERTED supersession claim, which is why such a clause has to
// require citing the document that establishes a change. This surfaces evidence for the
// reader to weigh; it instructs nothing.
//
// Ties share a rank. Two documents on the same day with equal (or unknown) commit times
// are not ordered by the corpus, and giving them adjacent ranks would assert an ordering
// no fact supports.

// TemporalRanks returns, for each hit, its 1-based position in the result set's
// newest-first temporal order, and the number of dated hits the ranking covers.
//
// A hit with no date (DateLabel "") gets rank 0 and is not counted: it has no position
// to state. Tied hits — neither later than the other under HitLater — share a rank, so
// the annotation never asserts an order the corpus cannot support.
//
// Exported for the same reason SlotEligible and SlotEvictee are: a test or diagnostic
// that wants to evaluate this rule must evaluate the SHIPPED one, not a copy that drifts.
func TemporalRanks(hits []Hit) (ranks []int, dated int) {
	ranks = make([]int, len(hits))
	idx := make([]int, 0, len(hits))
	for i, h := range hits {
		if DateLabel(h) == "" {
			continue
		}
		idx = append(idx, i)
	}
	if len(idx) == 0 {
		return ranks, 0
	}
	// Stable, so equal elements keep their retrieval order and the walk below can
	// recognise a tie by comparing neighbours.
	sort.SliceStable(idx, func(a, b int) bool { return HitLater(hits[idx[a]], hits[idx[b]]) })
	rank := 0
	for pos, i := range idx {
		if pos == 0 || HitLater(hits[idx[pos-1]], hits[i]) {
			rank = pos + 1
		}
		ranks[i] = rank
	}
	return ranks, len(idx)
}

// temporalOrderLabel renders one hit's position as the annotation fragment, or "" when
// there is no position worth stating.
//
// A set with fewer than two dated documents yields "": a position is a statement about
// documents RELATIVE to each other, and "newest of 1" says nothing while reading as
// though it does.
func temporalOrderLabel(rank, dated int) string {
	if rank <= 0 || dated < 2 {
		return ""
	}
	if rank == 1 {
		return fmt.Sprintf("newest of %d", dated)
	}
	return fmt.Sprintf("%s newest of %d", ordinal(rank), dated)
}

// ordinal renders n as an English ordinal ("1st", "2nd", "3rd", "4th", "11th").
func ordinal(n int) string {
	suffix := "th"
	if n%100 < 11 || n%100 > 13 {
		switch n % 10 {
		case 1:
			suffix = "st"
		case 2:
			suffix = "nd"
		case 3:
			suffix = "rd"
		}
	}
	return fmt.Sprintf("%d%s", n, suffix)
}
