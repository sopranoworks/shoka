package libbench

// Reading one run by condition (2026-08-09).
//
// This is what folding the axes onto the documents was FOR. Every condition the generator
// varies is present in one corpus at once and recorded on the row, so comparing "answers
// found when the answering document shares most of its vocabulary with the corpus" against
// "…when it shares almost none" is a group-by over rows that already exist. Before, it was
// two corpora, two 685-second index passes, and two sets of documents sharing nothing — so
// any difference between them was a difference between corpora as much as between
// conditions.
//
// Nothing here measures a mechanism. It groups rows and counts them; what the counts mean is
// a question for a directive that is allowed to ask it.

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
)

// GenSlice is one condition's rows and their grades. The two sides are kept apart because
// they are graded by different rubrics — a correct answerable row states the planted value,
// a correct not-found row declines — and a single "correct" column would average them into
// a number that describes neither.
type GenSlice struct {
	Axis  string `json:"axis"`
	Value string `json:"value"`

	Rows     int `json:"rows"`
	Excluded int `json:"excluded"`

	Answerable        int `json:"answerable"`
	AnswerableCorrect int `json:"answerable_correct"`
	NotFound          int `json:"not_found"`
	Declined          int `json:"declined"`
}

// GenAxis names a condition and reads its value off a row.
type GenAxis struct {
	Name string
	Of   func(GenRow) string
}

// GenAxes are the conditions a run can be sliced by, in a stable order. Each one is a
// property that varies WITHIN a corpus; there is deliberately no axis for corpus size or
// question count, because those are the two things that genuinely still need a second
// corpus, and offering them here would suggest otherwise.
func GenAxes() []GenAxis {
	// ofAnswer wraps an axis that is read off the ANSWERING document. An unanswerable
	// question has none, so its rows report "n/a" rather than the zero value — 0.0 overlap
	// and "no frontmatter" are real conditions, and letting a not-found row land in them
	// would put rows in a bucket whose condition they do not carry.
	ofAnswer := func(f func(GenRow) string) func(GenRow) string {
		return func(r GenRow) string {
			if !r.Answerable {
				return "n/a"
			}
			return f(r)
		}
	}
	return []GenAxis{
		{"answerable", func(r GenRow) string { return strconv.FormatBool(r.Answerable) }},
		{"near_misses", func(r GenRow) string { return strconv.Itoa(r.NearMisses) }},
		{"overlap", ofAnswer(func(r GenRow) string { return strconv.FormatFloat(r.Overlap, 'g', -1, 64) })},
		{"superseded", ofAnswer(func(r GenRow) string { return strconv.FormatBool(r.Superseded) })},
		{"frontmatter", ofAnswer(func(r GenRow) string { return strconv.FormatBool(r.Facets.Frontmatter) })},
		{"lead", ofAnswer(func(r GenRow) string { return r.Facets.Lead })},
		{"headings", ofAnswer(func(r GenRow) string { return strconv.FormatBool(r.Facets.Headings) })},
		{"restate", ofAnswer(func(r GenRow) string { return strconv.FormatBool(r.Facets.Restate) })},
		{"length", ofAnswer(func(r GenRow) string { return r.Facets.LengthClass })},
		{"answer_gap", ofAnswer(func(r GenRow) string { return gapBucket(r.AnswerGapLines) })},
	}
}

// gapBucket buckets the answer-to-mention distance. The bucket edges are the RERANK WINDOW's
// scale rather than round numbers: a 700-character window is a handful of lines, so the
// question a bucket answers is whether the answer fell inside the excerpt the mention won.
func gapBucket(n int) string {
	switch {
	case n <= 2:
		return "0-2"
	case n <= 10:
		return "3-10"
	case n <= 30:
		return "11-30"
	default:
		return "31+"
	}
}

// SliceBy groups the report's rows by one condition, sorted by value so two runs' tables
// line up. An unanswerable row has no answering document, so axes read off the answering
// document (overlap, the shape facets, the gap) put every not-found row in one bucket — the
// bucket is still reported rather than dropped, because a silently missing row is how a
// table comes to describe fewer trials than were run.
func (r *GenRunReport) SliceBy(axis GenAxis) []GenSlice {
	by := map[string]*GenSlice{}
	for _, row := range r.Rows {
		v := axis.Of(row)
		s := by[v]
		if s == nil {
			s = &GenSlice{Axis: axis.Name, Value: v}
			by[v] = s
		}
		s.Rows++
		if row.Excluded {
			s.Excluded++
			continue
		}
		if row.Answerable {
			s.Answerable++
			if row.Correct {
				s.AnswerableCorrect++
			}
			continue
		}
		s.NotFound++
		if row.Correct {
			s.Declined++
		}
	}
	out := make([]GenSlice, 0, len(by))
	for _, s := range by {
		out = append(out, *s)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Value < out[j].Value })
	return out
}

// SliceReport renders one axis as sorted lines, which is what a report quotes.
func (r *GenRunReport) SliceReport(axis GenAxis) []string {
	slices := r.SliceBy(axis)
	out := make([]string, 0, len(slices))
	for _, s := range slices {
		out = append(out, fmt.Sprintf("%-12s %-8s rows=%-4d answerable=%d/%-3d not-found=%d/%-3d excluded=%d",
			s.Axis, s.Value, s.Rows, s.AnswerableCorrect, s.Answerable,
			s.Declined, s.NotFound, s.Excluded))
	}
	return out
}

// SliceAll renders every axis. It is the whole point stated as one call: ten conditions read
// off one corpus, one index pass and one set of trials.
func (r *GenRunReport) SliceAll() []string {
	var out []string
	for _, a := range GenAxes() {
		out = append(out, r.SliceReport(a)...)
		out = append(out, strings.Repeat("-", 8))
	}
	return out
}
