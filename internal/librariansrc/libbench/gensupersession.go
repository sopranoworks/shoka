package libbench

// The structure that breaks the librarian, planted deliberately (2026-08-11 directive
// "plant supersession in the generator").
//
// `SupersededFraction` already planted a value that changed: an earlier document with one
// value, a later document with another, both present. That is one of the three properties
// the real episode has, and on its own it is the EASY case — the dates resolve it.
//
// The episode measured on `gitcote/development` had two more:
//
//  1. the two documents carry the SAME DATE, so date-ordered supersession cannot separate
//     them and the filename day — which DateLabel reads first — is identical;
//  2. no document retracts the earlier statement. Supersession exists only in the dates.
//
// and it sat in a corpus where documents restating each value were roughly balanced. Each
// of those is a knob here, so their contributions separate instead of arriving together.
//
// Everything is a LEVEL LIST, matching OverlapLevels and NearMissLevels, so one corpus
// carries every cell at once. That is not only the generator's idiom: a cell per corpus
// would mean a corpus, an index and an embedding pass per cell, and the difference between
// cells would be confounded with the difference between corpora.

import (
	"fmt"
	"math/rand/v2"
	"strings"
	"time"
)

// Date relations a superseded pair may draw.
const (
	// SupDateUnset is the PRE-EXISTING behaviour and the fallback for a spec that does not
	// mention the axis: the two documents take whatever the time table gave them, ordered
	// so the superseded one is earlier in instant. They may or may not share a day.
	//
	// It is a distinct level rather than a synonym for SupDateEarlier because the two are
	// not the same condition — "earlier instant" and "earlier day" differ exactly when
	// DateLabel is the thing under study — and because collapsing them would silently
	// change what every Spec written before this file generates.
	SupDateUnset = ""
	// SupDateEarlier is the easy case, and it is FORCED rather than hoped for: the later
	// document carries a strictly later filename day, so DateLabel alone separates them.
	SupDateEarlier = "earlier"
	// SupDateSameDay is the measured case: both documents carry the same filename day and
	// differ only in commit time, which is HitLater's same-day tie-break and nothing that
	// a reader of the rendered document can see at all.
	SupDateSameDay = "same-day"
)

// Restatement balances a superseded subject may draw.
const (
	// SupBalanceUnset is the pre-existing behaviour: no restating documents at all.
	SupBalanceUnset = ""
	// SupBalanceEqual restates each value the same number of times.
	SupBalanceEqual = "equal"
	// SupBalanceSkewed restates the SUPERSEDED value several times as often, which is the
	// shape "the majority is stale" — the one a diversity mechanism would still draw from.
	SupBalanceSkewed = "skewed"
)

// supCell is one cell of the factorial: the three axes at one setting each.
type supCell struct {
	DateRelation string `json:"date_relation"`
	Retraction   bool   `json:"retraction"`
	Balance      string `json:"balance"`
}

// Label names a cell in one token, for grouping rows without reassembling three fields.
func (c supCell) Label() string {
	r := "no-retraction"
	if c.Retraction {
		r = "retraction"
	}
	return c.DateRelation + "/" + r + "/" + c.Balance
}

// supLevels / supBoolLevels supply the pre-existing behaviour for an axis a spec does not
// mention, so a Spec written before the factorial existed generates exactly what it did.
func supLevels(levels []string, fallback string) []string {
	if len(levels) == 0 {
		return []string{fallback}
	}
	return levels
}

func supBoolLevels(levels []bool, fallback bool) []bool {
	if len(levels) == 0 {
		return []bool{fallback}
	}
	return levels
}

// supCells is the cartesian product of the spec's three axes, in a fixed order so a seed
// reproduces an assignment exactly.
func supCells(dates []string, retractions []bool, balances []string) []supCell {
	out := make([]supCell, 0, len(dates)*len(retractions)*len(balances))
	for _, d := range dates {
		for _, r := range retractions {
			for _, b := range balances {
				out = append(out, supCell{DateRelation: d, Retraction: r, Balance: b})
			}
		}
	}
	return out
}

// restateCounts is how many documents restate the current value and how many restate the
// superseded one, for a cell.
func (c supCell) restateCounts(each, skew int) (current, superseded int) {
	if each < 0 {
		each = 0
	}
	if c.Balance == SupBalanceSkewed {
		return each, each * skew
	}
	return each, each
}

// supDocCount is how many EXTRA documents a cell plants beyond the answer and its
// superseded twin, so the size check can be exact rather than a guess with a margin.
func (c supCell) supDocCount(each, skew int) int {
	cur, sup := c.restateCounts(each, skew)
	n := cur + sup
	if c.Retraction {
		n++
	}
	return n
}

// supTimes places the superseded document relative to the answering one, per the drawn
// date relation. It returns the times to USE rather than mutating a table, because the
// filename date is derived from the time and a repair after rendering would leave the path
// saying one day and the manifest another.
//
// Both branches keep the superseded document strictly EARLIER in instant — selfCheck
// requires it, and a corpus whose "earlier" document is later states the opposite of what
// the question is for. What the same-day branch removes is the DAY difference, which is the
// only part DateLabel can see.
func supTimes(cell supCell, supAt, ansAt time.Time) (time.Time, time.Time) {
	if supAt.After(ansAt) {
		supAt, ansAt = ansAt, supAt
	}
	switch cell.DateRelation {
	case SupDateSameDay:
		// Same filename day, earlier instant. Nine in the morning unless the answer is
		// earlier than that, in which case back off by an hour and then by a minute —
		// whatever it takes to stay strictly earlier without leaving the day.
		y, m, d := ansAt.Date()
		same := time.Date(y, m, d, 9, 0, 0, 0, ansAt.Location())
		if !same.Before(ansAt) {
			same = ansAt.Add(-time.Hour)
		}
		if !same.Before(ansAt) || genDateOf(same) != genDateOf(ansAt) {
			same = ansAt.Add(-time.Minute)
		}
		return same, ansAt
	case SupDateEarlier:
		// A DIFFERENT, earlier day — forced, not hoped for. The time table can hand two
		// adjacent slots the same day, and a cell that only sometimes carried its
		// condition would be reported as if it always did.
		if genDateOf(supAt) == genDateOf(ansAt) {
			supAt = ansAt.AddDate(0, 0, -1)
		}
		return supAt, ansAt
	default:
		return supAt, ansAt
	}
}

// supStatement is the sentence a document uses to assert a value. Identical in form to the
// answering document's, because a restatement that announced itself with different wording
// would be separable by wording rather than by what it says.
func supStatement(topic GenTopic, value string) string {
	return fmt.Sprintf("The %s of the %s is %s.", topic.Relation, topic.Subject, value)
}

// supRetractionText is the sentence that makes a cell's retraction explicit. It names the
// old value, says it no longer holds, and states the new one — all three, because a
// retraction that only said "this changed" would leave the reader with the same problem.
func supRetractionText(topic GenTopic, oldValue, newValue string) string {
	return fmt.Sprintf(
		"The earlier record that the %s of the %s is %s no longer holds; it was corrected. The %s of the %s is %s.",
		topic.Relation, topic.Subject, oldValue, topic.Relation, topic.Subject, newValue)
}

// supExtraDoc renders one of the planted supporting documents — a restatement of either
// value, or a retraction. It is one function because the three differ only in the sentence
// they carry, their kind, and when they are dated; sharing the renderer keeps them
// indistinguishable to retrieval on every axis except the one under study.
type supExtraSpec struct {
	kind      string // restate-current | restate-superseded | retraction
	statement string
	at        time.Time
	suffix    string // path suffix, so the paths cannot collide with the pair's
}

func (g *gen) supExtraDoc(
	sp supExtraSpec, topic GenTopic, topicIdx int, sh genShape, overlap float64,
	topicPool []string, r *rand.Rand, ovlR *rand.Rand,
) GenDocument {
	pool := mixPool(ovlR, topicPool, g.lex.Common, overlap, genPoolSlots)
	body := make([]string, sh.Length)
	for j := range body {
		body[j] = sentence(r, pool)
	}
	body[r.IntN(len(body))] = sp.statement
	date := genDateOf(sp.at)
	title := strings.ToUpper(topic.Subject[:1]) + topic.Subject[1:] + " " + topic.Relation + " " + sp.suffix
	lines, _ := renderDocument(title, date, sh, body, r, pool)
	return GenDocument{
		Path: fmt.Sprintf("%s/%s-%s-%s-%s.md", pick(r, genDirs), date, topic.Subject, topic.Relation, sp.suffix),
		Kind: sp.kind, Topic: topicIdx, Time: sp.at, Shape: sh.String(),
		Overlap: overlap, Facets: sh.facets(), Lines: lines,
	}
}
