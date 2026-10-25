package search

import (
	"errors"
	"fmt"
)

// Band is how far from the question a document may sit and still be a candidate for
// the MEANING half: the caller's choice, from three coarse values, of where the cosine
// scan stops offering documents to the ranking.
//
// # What it replaces, and why it is coarse
//
// It stands in place of a threshold the product would act on, such as
// `defaultMinSimilarity = 0.45` in internal/storage: a floor below which a file's
// best-chunk cosine is discarded before the ranking sees it, overridable per deployment
// by a configuration key. That shape is wrong, in four steps:
//
//  1. A cosine is comparable across embedders — similarity normalises in its own
//     computation — so the scale was never the problem.
//  2. Vector search GATHERS candidates; it does not choose the answer. Demanding
//     correctness at that stage is what produced the constant and what tied it to a
//     corpus and an embedder.
//  3. The seats already cut: each ranked half is opened at 2n and selects n (Q.ToCvec),
//     and the judge sees the seats either way. A cosine threshold in front of that costs
//     the reranker nothing and removes material it could have ordered.
//  4. A precise threshold is unobtainable in principle: whichever value is chosen the
//     borderline falls one way or the other according to the dataset, and knowing the
//     right value is knowing the answer. So a coarse band is not a compromise — it is
//     the whole of what the quantity can honestly carry.
//
// Hence three values and no number in the request: the caller says strong, normal or
// loose and the product maps it. A fourth band, a numeric override or a per-embedder
// table would each be a precision the quantity cannot carry.
//
// # Which door the caller speaks it through
//
// Where a
// floor matters is where the reader cannot see what it removed. `search_files` RETURNS
// ROWS: its caller sees every row, its two numbers and its provenance, and decides for
// itself what to open — so a floor there takes away material that caller is already
// equipped to ignore. `ask_the_librarian`'s caller never sees a row's numbers; candidates go to
// the judge, and the passages come back in the judge's order with no score or provenance,
// so nothing downstream can tell that a weak candidate was in the set or that a good one was not.
//
// So the parameter is `ask_the_librarian`'s (internal/tools.AskTheLibrarianInput), it
// reaches the retrieval through storage.SearchFilesForAnswer, and `search_files` takes
// none — a request naming one there is refused by the tool's input schema.
// `search_files` asks at
// BandNormal, which is what a request naming no band asks at.
//
// # Where the three values come from
//
// They are a GUIDE and not a measurement — approximately
// where noise falls away, not exact, and never to be measured to make a case pass.
//
//   - normal is 0.45. It can sit astride an embedder's own noise band, and which
//     figure is right depends on the corpus. It is the default band's
//     value, not a measured one, and it is not a constant the product acts
//     on by itself — a request that names no band gets it.
//   - loose is as loose as it can be: no floor. Every document the index holds and the
//     scan could measure is a candidate, and the seats are what stop it flooding.
//   - strong narrows; fewer results is acceptable, that is the point of asking for it.
//     Its value is a RULE and not a
//     finding: halfway from normal to the top of the scale. It moves with normal and
//     was chosen for no case.
type Band string

const (
	// BandStrong narrows: only documents well above the ordinary floor.
	BandStrong Band = "strong"
	// BandNormal is what an unspecified request gets.
	BandNormal Band = "normal"
	// BandLoose admits every document the index holds; the seats bound it.
	BandLoose Band = "loose"
)

// ErrBand is a band that is none of the three.
var ErrBand = errors.New("search: band must be one of strong, normal or loose")

// ParseBand reads a caller's band. The empty string is BandNormal — a request that says
// nothing about it gets the default — and anything else that is not one of the three is
// ErrBand, refused rather than defaulted, because a misspelt "stronk" is not a request
// for normal.
func ParseBand(s string) (Band, error) {
	switch Band(s) {
	case "", BandNormal:
		return BandNormal, nil
	case BandStrong:
		return BandStrong, nil
	case BandLoose:
		return BandLoose, nil
	}
	return "", fmt.Errorf("%w: %q", ErrBand, s)
}

// normalFloor is the normal band's cosine floor: the value the retired
// defaultMinSimilarity carried, and the only number here that did not come from a rule.
const normalFloor = 0.45

// Floor is the cosine below which the meaning retrieval stops offering documents at this
// band, and whether there is one at all. The zero Band is normal, so a question nobody
// set a band on is floored as every request always was.
//
// It is exported because the RETRIEVAL reads it — Corpus.Meanings bounds its own scan
// by the question's band exactly as it bounds it by the question's range (Q.Within):
// before the part is rebuilt, before anything is recorded as retrieved, and never as a
// filter after the fact. The derivation admits what the retrieval offers.
func (b Band) Floor() (floor float64, has bool) {
	switch b {
	case BandLoose:
		return 0, false
	case BandStrong:
		return normalFloor + (1-normalFloor)/2, true
	}
	return normalFloor, true
}
