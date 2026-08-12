package libbench

// The condition diversification is for, planted deliberately (2026-08-11 directive
// "plant correct redundancy").
//
// No corpus this project has measured on contains it. The generated kinds are `answer`,
// `superseded`, `retraction`, `restate-current`, `restate-superseded`, `near-miss` and
// `filler`: the near-misses are WRONG lookalikes, which is a reranker's condition, and
// nothing has ever been several CORRECT documents saying the same thing in different words.
//
// From the theory (report §2), diversification can only help when all four hold: the seat
// budget binds; the seated documents are redundant WITH EACH OTHER and correct; the answer
// needs something the redundant group does not carry; and a document carrying it sits close
// below the cut. This file plants exactly that, and its opposite.
//
// # Every factorial question asks for TWO facts
//
// That is deliberate and it is what makes `whole` and `split` a one-variable comparison. If
// `whole` questions asked for one fact and `split` for two, the cells would differ in the
// QUESTION as well as in the documents, and a difference between them would be
// uninterpretable. So the question is the same shape throughout — it asks for the subject's
// relation and its qualifier — and the cells differ only in whether one document carries
// both answers or two documents carry one each.

import (
	"fmt"
	"math/rand/v2"
	"sort"
	"strings"
	"time"
)

// Duplication levels.
const (
	// RedDupUnset is the pre-existing behaviour: no factorial, nothing planted. A distinct
	// level rather than a synonym, so a Spec written before this file generates what it did.
	RedDupUnset = ""
	// RedDupSingle: one document carries the group's fact.
	RedDupSingle = "single"
	// RedDupDuplicated: several correct documents each state it, in different wordings.
	RedDupDuplicated = "duplicated"
	// RedDupIdentical: MANY BYTE-IDENTICAL copies of one correct document — the extreme
	// case (2026-08-12). It is the simplest input on which seat selection must behave
	// correctly: every copy scores the same as every other by construction, so if anything
	// is going to fill a seat budget from one document, this is where it does it.
	//
	// Distinct from RedDupDuplicated, which is paraphrases. Paraphrases test whether
	// similarity is noticed; identical copies test the arithmetic of filling N seats from a
	// pool where N of the candidates are the same document.
	RedDupIdentical = "identical"
)

// redSeatCount mirrors the librarian's auto-read set size (pkg/librarian: landAutoReadN in
// the harnesses, three seats). It is repeated rather than imported because libbench must not
// depend on an unexported production constant, and it is used only to REFUSE a corpus whose
// "extreme" duplication is not actually larger than the seat budget — never to change what is
// generated.
const redSeatCount = 3

// Completeness levels.
const (
	RedWhole = "whole"
	// RedSplit: the two facts live in different documents and NO single document carries
	// both, so the answer cannot be assembled from one seat.
	RedSplit = "split"
)

// Proximity levels — meaningful only when completeness is RedSplit, because a `whole`
// subject has no complementary document for them to describe. See report §2.4.
const (
	RedNear = "near"
	RedFar  = "far"
)

// Host levels — WHERE the complementary fact lives. Meaningful only when completeness is
// RedSplit, for the same reason proximity is.
//
// This axis was added 2026-08-12 because the first three attempts all left the complement at
// fused rank 1: varying its wording overlap with the question (`near`/`far`) moved it not at
// all, and neither did growing the group from 1 to 4 to 12 documents. Both of those vary the
// complement's own words or its competitors' number; neither varies what the DOCUMENT AROUND
// the fact is about, which is the remaining candidate for why retrieval keeps it first.
const (
	// RedHostOwn is the pre-existing behaviour: the fact sits in a document about the
	// subject, whose title names the subject and whose filler is drawn from the subject's
	// own word pool. Empty is a synonym, so a Spec written before this axis is unchanged.
	RedHostOwn = "own"
	// RedHostForeign puts the same statement inside a document about a DIFFERENT subject:
	// foreign title, foreign filler, and one line naming ours. The fact is still there,
	// still findable, and still the only place the value appears — what changes is that the
	// document is no longer about the question.
	RedHostForeign = "foreign"
)

// redCell is one cell of the factorial.
type redCell struct {
	Duplication  string
	Completeness string
	Proximity    string // "" when Completeness is RedWhole
	Host         string // "" when Completeness is RedWhole
}

func (c redCell) Label() string {
	if c.Completeness == RedWhole {
		return c.Duplication + "/" + c.Completeness
	}
	label := c.Duplication + "/" + c.Completeness + "/" + c.Proximity
	// A `own` host is what every cell before this axis existed had, so it is not spelled
	// out: the labels in the recorded reports keep meaning what they meant.
	if c.Host != "" && c.Host != RedHostOwn {
		label += "/" + c.Host
	}
	return label
}

// redCells is the cartesian product with the undefined combinations REMOVED: proximity and
// host do not apply to `whole`, and generating `whole/near` and `whole/far` as separate cells
// would report a factorial that does not exist (report §2.4).
func redCells(dups, completes, proxes, hosts []string) []redCell {
	if len(hosts) == 0 {
		hosts = []string{RedHostOwn}
	}
	var out []redCell
	for _, d := range dups {
		for _, c := range completes {
			if c == RedWhole {
				out = append(out, redCell{Duplication: d, Completeness: c})
				continue
			}
			for _, p := range proxes {
				for _, h := range hosts {
					out = append(out, redCell{Duplication: d, Completeness: c, Proximity: p, Host: h})
				}
			}
		}
	}
	return out
}

// redDupCount is how many documents state the group's fact in this cell.
func (c redCell) redDupCount(duplicates, identicalCopies int) int {
	switch c.Duplication {
	case RedDupIdentical:
		if identicalCopies < 2 {
			return 2
		}
		return identicalCopies
	case RedDupDuplicated:
		if duplicates < 2 {
			return 2
		}
		return duplicates
	}
	return 1
}

// redDocCount is how many documents the cell plants: the group, plus the complement and its
// decoys when the answer is split.
func (c redCell) redDocCount(duplicates, identicalCopies, decoys int) int {
	n := c.redDupCount(duplicates, identicalCopies)
	if c.Completeness == RedSplit {
		n += 1 + decoys
	}
	return n
}

// redFrames are the wordings a correct document may use to state one fact. PARAPHRASES, not
// copies: the subject, the relation and the value are the only tokens they must share, and
// everything else about the sentence differs. A duplicated group built from one frame with a
// different value substituted would be a near-copy, and a near-copy group is a test of string
// deduplication rather than of diversification.
var redFrames = []string{
	"The %[2]s of the %[1]s is %[3]s.",
	"Recorded against the %[1]s: its %[2]s stands at %[3]s.",
	"As surveyed, the %[1]s carries a %[2]s that comes to %[3]s.",
	"For the %[1]s, %[3]s is what the %[2]s was found to be.",
	"A %[2]s of %[3]s is what this register notes for the %[1]s.",
	"Where the %[1]s is concerned the %[2]s reads %[3]s.",
}

// redStatement renders fact (subject, relation, value) in frame k.
func redStatement(k int, subject, relation, value string) string {
	return fmt.Sprintf(redFrames[k%len(redFrames)], subject, relation, value)
}

// redJaccard is the word-overlap ratio between two statements, used by the self-check to
// refuse a duplicated group that is really a copied group. The three shared tokens
// (subject, relation, value) guarantee a floor well above zero, so the threshold is about
// separating "different sentence" from "same sentence".
func redJaccard(a, b string) float64 {
	fields := func(s string) map[string]bool {
		out := map[string]bool{}
		for _, w := range strings.Fields(strings.ToLower(s)) {
			out[strings.Trim(w, ".,:;")] = true
		}
		return out
	}
	x, y := fields(a), fields(b)
	inter := 0
	for w := range x {
		if y[w] {
			inter++
		}
	}
	union := len(x) + len(y) - inter
	if union == 0 {
		return 0
	}
	return float64(inter) / float64(union)
}

// redMaxJaccard is the ceiling a duplicated group's pairwise statement overlap must stay
// under. Two statements sharing subject, relation and value already overlap substantially;
// this rejects the case where they share everything else too.
const redMaxJaccard = 0.75

// redQuestionFrame asks for BOTH facts, in every cell. See the file comment.
const redQuestionFrame = "What are the %s and the %s of the %s?"

// redExtraSpec is one planted document of the factorial.
type redExtraSpec struct {
	kind string // red-duplicate | red-complement
	// statement carries the GROUP's fact. statement2, when set, carries the second fact on
	// its OWN line — never concatenated into statement.
	//
	// That separation is not cosmetic. In a `whole` cell each document states both facts,
	// and concatenating them made two documents that used the same pair of frames in a
	// different order share an identical word set: the near-copy check then read jaccard
	// 1.00 on documents that were genuinely different sentences. Keeping the facts on
	// separate lines also means the group statement a check compares is the group
	// statement, in every cell.
	statement  string
	statement2 string
	mention    string // the question's own words, or "" to withhold them
	suffix     string

	// nameSubject overrides the subject the title and the path are built from. It is set
	// only by a FOREIGN host, where the document is about another subject and naming it
	// after ours would put the question's rarest term in its title and its filename — which
	// is the opposite of what that level is for. Empty means the question's own subject.
	nameSubject string
	// extraLines is how many body lines the document carries beyond its drawn shape. It is
	// the dilution knob: the statement is unchanged and the document around it grows.
	extraLines int
}

// redDoc renders one planted document and returns the RENDERED line index of its statement,
// which is what the manifest records as the answer line.
// The MENTION line is the proximity knob: a complement
// that carries the question's words ranks near the seats, one that withholds them ranks
// further down. Proximity is varied through this property and NOT by assigning a rank, so
// where the document actually lands is a measurement rather than a setting.
func (g *gen) redDoc(
	sp redExtraSpec, topic GenTopic, topicIdx int, sh genShape, overlap float64,
	topicPool []string, at time.Time, r *rand.Rand, ovlR *rand.Rand,
) (GenDocument, int) {
	pool := mixPool(ovlR, topicPool, g.lex.Common, overlap, genPoolSlots)
	length := sh.Length + sp.extraLines
	sh.Length = length
	body := make([]string, length)
	for j := range body {
		body[j] = sentence(r, pool)
	}
	slots := r.Perm(len(body))
	body[slots[0]] = sp.statement
	if sp.mention != "" && len(slots) > 1 {
		body[slots[1]] = sp.mention
	}
	if sp.statement2 != "" && len(slots) > 2 {
		body[slots[2]] = sp.statement2
	}
	date := genDateOf(at)
	name := sp.nameSubject
	if name == "" {
		name = topic.Subject
	}
	title := strings.ToUpper(name[:1]) + name[1:] + " " + sp.suffix
	lines, bodyAt := renderDocument(title, date, sh, body, r, pool)
	return GenDocument{
		Path: fmt.Sprintf("%s/%s-%s-%s.md", pick(r, genDirs), date, name, sp.suffix),
		Kind: sp.kind, Topic: topicIdx, Time: at, Shape: sh.String(),
		Overlap: overlap, Facets: sh.facets(), Lines: lines,
	}, bodyAt[slots[0]]
}

// redLevels supplies the pre-existing behaviour for an axis a spec does not mention.
func redLevels(levels []string, fallback string) []string {
	if len(levels) == 0 {
		return []string{fallback}
	}
	return levels
}

// redSortedCells returns the cells in a fixed order, so a seed reproduces an assignment.
func redSortedCells(cells []redCell) []redCell {
	out := append([]redCell(nil), cells...)
	sort.SliceStable(out, func(i, j int) bool { return out[i].Label() < out[j].Label() })
	return out
}

// plantRedundancy builds one factorial subject: the correct group, and — when the answer is
// split — the complementary document carrying the second fact.
//
// It REPLACES the ordinary answering-document path rather than adding to it, because the
// condition under study is a property of how the answer is distributed, and a subject with
// both an ordinary answer document and a duplicated group would answer from the ordinary one
// every time.
func (g *gen) plantRedundancy(
	c *GenCorpus, spec Spec, q GenQuestion, cell redCell, topic GenTopic, topicIdx int,
	topicPool []string, when []time.Time, shapes []genShape, overlaps []float64,
	valR, redR, ovlR *rand.Rand,
) GenQuestion {
	// The second relation, minted from its OWN stream and only for a factorial subject, so
	// a corpus that does not use the factorial draws exactly the words it drew before.
	qualifier := g.word(g.stream(fmt.Sprintf("redundancy-qualifier-%d", topicIdx)))

	groupVal := g.value(valR)
	compVal := g.value(valR)

	q.Text = fmt.Sprintf(redQuestionFrame, topic.Relation, qualifier, topic.Subject)
	q.RedCell = cell.Label()
	q.RedDuplication = cell.Duplication
	q.RedCompleteness = cell.Completeness
	q.RedProximity = cell.Proximity
	q.RedHost = cell.Host
	q.RedQualifier = qualifier
	q.GroupValue = groupVal
	q.ComplementValue = compVal
	// BOTH values are required in every cell. The cells differ in where they live, not in
	// what a correct answer has to say.
	q.MustContain = []string{groupVal, compVal}
	q.complementIdx = -1

	mention := fmt.Sprintf("This record concerns the %s, its %s and its %s.",
		topic.Subject, topic.Relation, qualifier)

	// The group. In a `whole` cell each of its documents carries BOTH facts, so any one
	// seat answers completely; in a `split` cell each carries only the group's fact.
	n := cell.redDupCount(spec.RedundancyDuplicates, spec.RedundancyIdenticalCopies)
	frames := redR.Perm(len(redFrames))

	// The IDENTICAL case renders ONE document and emits n byte-identical copies of it. They
	// share a body, a title and a time; only the path differs, because two documents cannot
	// occupy one path. Rendering each separately would give them different filler sentences
	// and different dates, which is the paraphrase condition under another name.
	if cell.Duplication == RedDupIdentical {
		idx := len(c.Docs)
		proto, line := g.redDoc(redExtraSpec{
			kind:      "red-identical",
			statement: redStatement(frames[0], topic.Subject, topic.Relation, groupVal),
			mention:   mention,
			suffix:    fmt.Sprintf("%s-copy", topic.Relation),
		}, topic, topicIdx, shapes[idx], overlaps[idx], topicPool, when[idx], redR, ovlR)
		for k := 0; k < n; k++ {
			copyDoc := proto
			copyDoc.Lines = append([]string(nil), proto.Lines...)
			copyDoc.Path = fmt.Sprintf("%s/%s-%s-%s-copy%02d.md",
				pick(redR, genDirs), genDateOf(proto.Time), topic.Subject, topic.Relation, k)
			q.duplicateIdx = append(q.duplicateIdx, len(c.Docs))
			c.Docs = append(c.Docs, copyDoc)
			if k == 0 {
				q.answerDoc = len(c.Docs) - 1
				q.AnswerPath = copyDoc.Path
				q.AnswerLine = line
				q.DocLines = len(copyDoc.Lines)
				q.Shape = copyDoc.Shape
				q.Overlap = copyDoc.Overlap
				q.Facets = copyDoc.Facets
				q.AnswerTime = copyDoc.Time
			}
		}
	} else {
		for k := 0; k < n; k++ {
			idx := len(c.Docs)
			second := ""
			if cell.Completeness == RedWhole {
				// A different frame from the group's, and offset by the group size so no two
				// documents of the group draw the same PAIR of frames.
				second = redStatement(frames[(k+n)%len(frames)], topic.Subject, qualifier, compVal)
			}
			doc, line := g.redDoc(redExtraSpec{
				kind:       "red-duplicate",
				statement:  redStatement(frames[k%len(frames)], topic.Subject, topic.Relation, groupVal),
				statement2: second,
				mention:    mention,
				suffix:     fmt.Sprintf("%s-%02d", topic.Relation, k),
			}, topic, topicIdx, shapes[idx], overlaps[idx], topicPool, when[idx], redR, ovlR)
			q.duplicateIdx = append(q.duplicateIdx, idx)
			c.Docs = append(c.Docs, doc)
			if k == 0 {
				q.answerDoc = idx
				q.AnswerPath = doc.Path
				q.AnswerLine = line
				q.DocLines = len(doc.Lines)
				q.Shape = doc.Shape
				q.Overlap = doc.Overlap
				q.Facets = doc.Facets
				q.AnswerTime = doc.Time
			}
		}
	}

	if cell.Completeness == RedSplit {
		idx := len(c.Docs)
		// PROXIMITY is varied through the document's wording overlap with the question and
		// never by assigning it a rank: `near` carries the question's own words, `far`
		// withholds them. Where it actually lands is then a measurement.
		m := ""
		if cell.Proximity == RedNear {
			m = mention
		}
		// HOST is varied through what the document AROUND the fact is about. A foreign host
		// draws its filler from another subject's pool and is titled and named after that
		// subject; the statement carrying the fact is byte-for-byte the one an `own` host
		// would carry, so the two levels differ in the surroundings and not in the fact.
		pool, nameSubject := topicPool, ""
		if cell.Host == RedHostForeign {
			other := g.lex.Topics[(topicIdx+1)%len(g.lex.Topics)]
			pool = append(append([]string{}, other.Local...), other.Subject, other.Relation)
			nameSubject = other.Subject
		}
		doc, _ := g.redDoc(redExtraSpec{
			kind:        "red-complement",
			statement:   redStatement(frames[(n+1)%len(frames)], topic.Subject, qualifier, compVal),
			mention:     m,
			suffix:      qualifier + "-complement",
			nameSubject: nameSubject,
			extraLines:  spec.RedundancyComplementFiller,
		}, topic, topicIdx, shapes[idx], overlaps[idx], pool, when[idx], redR, ovlR)
		q.complementIdx = idx
		q.ComplementPath = doc.Path
		c.Docs = append(c.Docs, doc)

		// The DECOYS: documents about the same qualifier that do not settle it. They are to
		// the complement what `near-miss` documents are to the answer, and they exist
		// because the complement has so far been the corpus's only document about the half
		// of the question it answers — which is a property of the corpus, not of the
		// pipeline, and is the remaining explanation for its rank that had not been tried.
		for k := 0; k < spec.RedundancyComplementDecoys; k++ {
			didx := len(c.Docs)
			d, _ := g.redDoc(redExtraSpec{
				kind: "red-decoy",
				statement: fmt.Sprintf("The %s of the %s was reviewed for this register and is not recorded here.",
					qualifier, topic.Subject),
				mention: mention,
				suffix:  fmt.Sprintf("%s-review-%02d", qualifier, k),
			}, topic, topicIdx, shapes[didx], overlaps[didx], topicPool, when[didx], redR, ovlR)
			q.decoyIdx = append(q.decoyIdx, didx)
			c.Docs = append(c.Docs, d)
		}
	}
	return q
}

// redundancySelfCheck refuses a corpus in which the planted condition is not actually there.
//
// This is the check that matters most in this directive: a sweep of clean results is what a
// working pipeline produces AND what a generator that failed to plant the condition
// produces, and the second is invisible from the sweep's output.
func (c *GenCorpus) redundancySelfCheck(q GenQuestion, byPath map[string]GenDocument, qi int) error {
	if len(q.DuplicatePaths) == 0 {
		return fmt.Errorf("selfcheck: %s is a redundancy subject with no group documents", q.ID)
	}

	// Every group document must genuinely assert the group's fact.
	var stmts []string
	for _, p := range q.DuplicatePaths {
		d, ok := byPath[p]
		if !ok {
			return fmt.Errorf("selfcheck: %s names a group document not in the corpus: %s", q.ID, p)
		}
		if !strings.Contains(d.Text(), q.GroupValue) {
			return fmt.Errorf("selfcheck: %s's group document %s does not carry %q", q.ID, p, q.GroupValue)
		}
		for _, line := range d.Lines {
			if strings.Contains(line, q.GroupValue) {
				stmts = append(stmts, line)
				break
			}
		}
	}

	// DUPLICATED means several documents, and PARAPHRASES rather than copies. A group built
	// by substituting a value into one frame would test string deduplication instead.
	switch q.RedDuplication {
	case RedDupDuplicated:
		if len(q.DuplicatePaths) < 2 {
			return fmt.Errorf("selfcheck: %s drew %s but has %d group document(s)",
				q.ID, RedDupDuplicated, len(q.DuplicatePaths))
		}
		for a := 0; a < len(stmts); a++ {
			for b := a + 1; b < len(stmts); b++ {
				if stmts[a] == stmts[b] {
					return fmt.Errorf("selfcheck: %s has two identical group statements", q.ID)
				}
				if j := redJaccard(stmts[a], stmts[b]); j > redMaxJaccard {
					return fmt.Errorf("selfcheck: %s's group statements are near-copies (jaccard %.2f > %.2f):\n  %s\n  %s",
						q.ID, j, redMaxJaccard, stmts[a], stmts[b])
				}
			}
		}
	case RedDupIdentical:
		// EXTREME means extreme: more copies than there are seats, or the cell's whole
		// premise — that filling every seat from the group is the only outcome ordinary
		// scoring can produce — is not in the corpus at all.
		if len(q.DuplicatePaths) <= redSeatCount {
			return fmt.Errorf("selfcheck: %s drew %s with %d copies, which is not more than the %d seats",
				q.ID, RedDupIdentical, len(q.DuplicatePaths), redSeatCount)
		}
		// And IDENTICAL means byte-identical: one document's text, at many paths.
		first := byPath[q.DuplicatePaths[0]].Text()
		seen := map[string]bool{}
		for _, p := range q.DuplicatePaths {
			if seen[p] {
				return fmt.Errorf("selfcheck: %s lists the copy %s twice", q.ID, p)
			}
			seen[p] = true
			if byPath[p].Text() != first {
				return fmt.Errorf("selfcheck: %s drew %s but %s differs from %s",
					q.ID, RedDupIdentical, p, q.DuplicatePaths[0])
			}
		}
	case RedDupSingle:
		if len(q.DuplicatePaths) != 1 {
			return fmt.Errorf("selfcheck: %s drew %s but has %d group documents",
				q.ID, RedDupSingle, len(q.DuplicatePaths))
		}
	}

	// SPLIT means no single document answers alone. Checked over the WHOLE corpus, not only
	// over the planted documents, because a filler that happened to carry both values would
	// break the condition just as thoroughly.
	switch q.RedCompleteness {
	case RedSplit:
		if q.ComplementPath == "" {
			return fmt.Errorf("selfcheck: %s drew %s with no complementary document", q.ID, RedSplit)
		}
		comp, ok := byPath[q.ComplementPath]
		if !ok {
			return fmt.Errorf("selfcheck: %s names a complement not in the corpus: %s", q.ID, q.ComplementPath)
		}
		if !strings.Contains(comp.Text(), q.ComplementValue) {
			return fmt.Errorf("selfcheck: %s's complement %s does not carry %q",
				q.ID, q.ComplementPath, q.ComplementValue)
		}
		for _, d := range c.Docs {
			text := d.Text()
			if strings.Contains(text, q.GroupValue) && strings.Contains(text, q.ComplementValue) {
				return fmt.Errorf("selfcheck: %s drew %s but %s carries BOTH facts, so one seat answers it",
					q.ID, RedSplit, d.Path)
			}
		}
		// A FOREIGN host must actually be foreign. The check is on the document's own
		// naming, because that is what the level changes and what a reader would use to
		// tell the two apart; a "foreign" document titled after the subject would be the
		// `own` level under another name and the cell comparison would be empty.
		if q.RedHost == RedHostForeign {
			subject := c.Lexicon.Topics[qi].Subject
			if strings.Contains(comp.Path, subject) {
				return fmt.Errorf("selfcheck: %s drew host %s but its complement %s is named after the subject %q",
					q.ID, RedHostForeign, comp.Path, subject)
			}
		}
		// A DECOY must compete with the complement without answering for it. One that
		// carried the value would be a second complement, and the cell would be measuring
		// two documents where it reports one.
		for _, p := range q.DecoyPaths {
			d, ok := byPath[p]
			if !ok {
				return fmt.Errorf("selfcheck: %s names a decoy not in the corpus: %s", q.ID, p)
			}
			if strings.Contains(d.Text(), q.ComplementValue) {
				return fmt.Errorf("selfcheck: %s's decoy %s carries the complement's value %q",
					q.ID, p, q.ComplementValue)
			}
			if q.RedQualifier != "" && !strings.Contains(d.Text(), q.RedQualifier) {
				return fmt.Errorf("selfcheck: %s's decoy %s does not mention the qualifier %q",
					q.ID, p, q.RedQualifier)
			}
		}
	case RedWhole:
		if q.ComplementPath != "" {
			return fmt.Errorf("selfcheck: %s drew %s but names a complement", q.ID, RedWhole)
		}
		both := false
		for _, p := range q.DuplicatePaths {
			text := byPath[p].Text()
			if strings.Contains(text, q.GroupValue) && strings.Contains(text, q.ComplementValue) {
				both = true
				break
			}
		}
		if !both {
			return fmt.Errorf("selfcheck: %s drew %s but no single document carries both facts", q.ID, RedWhole)
		}
	}

	// The manifest's counts must equal the documents in the corpus, or a table groups by a
	// label with nothing behind it.
	dups, comps, decoys := 0, 0, 0
	for _, d := range c.Docs {
		if d.Topic != qi {
			continue
		}
		switch d.Kind {
		case "red-duplicate", "red-identical":
			// Both kinds are "a document of the group"; they differ in how the group was
			// built (paraphrases against byte-identical copies), not in what it is.
			dups++
		case "red-complement":
			comps++
		case "red-decoy":
			decoys++
		}
	}
	if dups != len(q.DuplicatePaths) {
		return fmt.Errorf("selfcheck: %s names %d group documents but the corpus has %d",
			q.ID, len(q.DuplicatePaths), dups)
	}
	want := 0
	if q.RedCompleteness == RedSplit {
		want = 1
	}
	if comps != want {
		return fmt.Errorf("selfcheck: %s expects %d complement(s) but the corpus has %d", q.ID, want, comps)
	}
	if decoys != len(q.DecoyPaths) {
		return fmt.Errorf("selfcheck: %s names %d decoy(s) but the corpus has %d", q.ID, len(q.DecoyPaths), decoys)
	}
	return nil
}
