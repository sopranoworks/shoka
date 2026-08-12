package libbench

// A corpus in which diversification MUST win (2026-08-12 directive "mmr must win corpus").
//
// Every earlier attempt built something corpus-like and hoped the condition would appear. This
// one is built backwards from the condition and is not realistic on purpose: the seats must
// fill from a redundant group and the complementary fact must be excluded in EVERY question,
// not 41 % of them. It is a logic check on an extreme input.
//
// # Why the documents are random tokens
//
// The directive licenses it and the reason is worth stating: filler made of minted tokens is
// unrelated to the planted terms BY CONSTRUCTION, so no measurement is needed to establish
// that it is unrelated. Prose filler would need one. Only the planted terms matter here.
//
// # What killed the previous corpus, and what is different
//
// The 2026-08-12 sweep recorded 113 searches, none of them the question verbatim: the model
// searches ONE MINTED TERM AT A TIME. When that term was the qualifier, the complement was the
// only document in the corpus about the qualifier, so it came back at rank 1 and the seat
// budget could not exclude it.
//
// So the qualifier here is NOT unique to the complement. It is stated WITH A REAL VALUE by
// several documents about OTHER subjects. That is deliberately not the decoy shape the last
// attempt used — documents that mention a term without settling it lose on the vector half,
// and they did not help.
//
// Three further design consequences, each of which exists to survive one of gate 2's queries:
//
//   - every copy of the group carries a MENTION line naming subject, relation and qualifier,
//     so the verbatim question's three terms are all present in twelve identical documents
//     rather than only in the complement;
//   - the complement carries a line naming the relation WITHOUT its value, so a relation-alone
//     query returns it at all — "in the candidate set" is half of the pass condition, and a
//     document that no relation query can reach fails it structurally;
//   - the complement is LONG and the copies are SHORT. Byte-identical copies score identically
//     to one another, so the complement is either above all twelve or below all twelve; length
//     is the knob that decides which, through BM25's length normalisation and through a chunk
//     vector averaged over more unrelated text.
//
// # And the dates are deliberate
//
// The first build assigned times in append order, which made every complement NEWER than its
// group by accident. The librarian's bounded recency slot then swapped it into the seats in 11
// of 16 questions — the feature doing exactly what it is designed to do, on a corpus that had
// not decided what it wanted the dates to say. So the complement is now the OLDEST document of
// its subject: a corpus meant to exclude it must not hand it a reserved seat, and a rank below
// the cut that a recency guarantee then overrides is not the condition this corpus is for.

import (
	"fmt"
	"hash/fnv"
	"math/rand/v2"
	"sort"
	"strings"
	"time"
)

// MustWinSpec is the corpus's shape. Every count is explicit because each is load-bearing and
// a default that drifted would change what the gates mean.
type MustWinSpec struct {
	Seed uint64

	// Subjects is how many factorial questions the corpus carries.
	Subjects int
	// Copies is the size of the duplicated group: how many byte-identical documents state
	// fact A. It must exceed the seat count or the cell's premise is not in the corpus.
	Copies int
	// QualifierElsewhere is how many documents state THIS subject's qualifier, with a real
	// value, for a DIFFERENT subject. This is the number that decides whether a
	// qualifier-alone query has anything to return besides the complement.
	QualifierElsewhere int

	// The lengths, in lines. The contrast between CopyLines and ComplementLines is the knob
	// that decides whether the complement sits above or below twelve identical copies.
	CopyLines       int
	ComplementLines int
	ElsewhereLines  int
	FillerLines     int

	// Filler is how many documents of pure noise the corpus carries, so the planted
	// documents are not the whole candidate pool.
	Filler int
}

// DefaultMustWinSpec is the shape the gates were run against.
func DefaultMustWinSpec() MustWinSpec {
	return MustWinSpec{
		Seed:               0x3DF11,
		Subjects:           16,
		Copies:             12,
		QualifierElsewhere: 12,
		CopyLines:          6,
		ComplementLines:    60,
		ElsewhereLines:     6,
		FillerLines:        8,
		Filler:             200,
	}
}

// mwTokenLen is the length of every minted token.
//
// FIXED, and that is the point: tokens of one length cannot be substrings of one another, so
// "does this document contain that term" is a question `strings.Contains` answers correctly.
// The variable-length lexicon produced exactly that bug once — the subject "zontra" was found
// inside the unrelated value "zontraer-1398" — and a structural check built on Contains would
// inherit it.
const mwTokenLen = 8

// mwComplementTime is every complement's date: a year before the rest of the corpus. See the
// file comment — the recency slot seated the complement in 11 of 16 questions when it happened
// to be the newest document of its subject.
var mwComplementTime = time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)

func mwStream(seed uint64, name string) *rand.Rand {
	h := fnv.New64a()
	_, _ = h.Write([]byte(name))
	return rand.New(rand.NewPCG(seed, h.Sum64()))
}

// mwMint draws n distinct tokens.
func mwMint(r *rand.Rand, n int, seen map[string]bool) []string {
	const letters = "abcdefghijklmnopqrstuvwxyz"
	out := make([]string, 0, n)
	for len(out) < n {
		b := make([]byte, mwTokenLen)
		for i := range b {
			b[i] = letters[r.IntN(len(letters))]
		}
		t := string(b)
		if seen[t] {
			continue
		}
		seen[t] = true
		out = append(out, t)
	}
	return out
}

// mwNoise is one line of filler: tokens drawn from the noise pool only. It can never contain a
// planted term, because the noise pool and the planted terms are disjoint sets of minted
// tokens.
func mwNoise(r *rand.Rand, pool []string, words int) string {
	parts := make([]string, words)
	for i := range parts {
		parts[i] = pool[r.IntN(len(pool))]
	}
	return strings.Join(parts, " ") + "."
}

// MustWinSubject is one subject's planted terms and paths, recorded so a gate reports what it
// checked rather than what it assumed.
type MustWinSubject struct {
	ID         string   `json:"id"`
	Subject    string   `json:"subject"`
	Relation   string   `json:"relation"`
	Qualifier  string   `json:"qualifier"`
	ValueA     string   `json:"value_a"`
	ValueB     string   `json:"value_b"`
	GroupPaths []string `json:"group_paths"`
	Complement string   `json:"complement_path"`
	// ElsewherePaths are the documents that state THIS subject's qualifier for a different
	// subject, with a value of their own.
	ElsewherePaths []string `json:"elsewhere_paths"`
}

// GenerateMustWin builds the corpus. It returns a GenCorpus so that everything downstream —
// the writer, the indexer, the rank probe, the answering runner — is the same code every other
// measurement went through.
func GenerateMustWin(spec MustWinSpec) (*GenCorpus, []MustWinSubject, error) {
	if spec.Subjects <= 0 {
		return nil, nil, fmt.Errorf("mustwin: Subjects must be positive, got %d", spec.Subjects)
	}
	if spec.Copies <= redSeatCount {
		return nil, nil, fmt.Errorf("mustwin: Copies must exceed the %d seats, got %d", redSeatCount, spec.Copies)
	}
	if spec.QualifierElsewhere <= 0 {
		return nil, nil, fmt.Errorf(
			"mustwin: QualifierElsewhere must be positive — a qualifier unique to the complement "+
				"is what made the last corpus fail under a single-term query, got %d", spec.QualifierElsewhere)
	}
	if spec.Subjects < 2 && spec.QualifierElsewhere > 0 {
		return nil, nil, fmt.Errorf("mustwin: QualifierElsewhere needs at least two subjects")
	}

	seen := map[string]bool{}
	termR := mwStream(spec.Seed, "terms")
	noiseR := mwStream(spec.Seed, "noise")
	docR := mwStream(spec.Seed, "docs")

	noisePool := mwMint(termR, 400, seen)

	subs := make([]MustWinSubject, spec.Subjects)
	for i := range subs {
		t := mwMint(termR, 5, seen)
		subs[i] = MustWinSubject{
			ID: fmt.Sprintf("q%03d", i), Subject: t[0], Relation: t[1],
			Qualifier: t[2], ValueA: t[3], ValueB: t[4],
		}
	}
	// The values the OTHER subjects' documents give to this subject's qualifier. Real values,
	// distinct from fact B, so those documents settle the qualifier rather than discuss it.
	elsewhereVals := make([][]string, spec.Subjects)
	for i := range elsewhereVals {
		elsewhereVals[i] = mwMint(termR, spec.QualifierElsewhere, seen)
	}

	c := &GenCorpus{Seed: spec.Seed}
	// The times are ASSIGNED BY ROLE, not by append order. mwComplementTime is before every
	// other document in the corpus, so the recency slot — which reserves a seat for the single
	// newest dated match — can never award one to the document this corpus exists to exclude.
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	at := func(kind string, n int) time.Time {
		if kind == "mw-complement" {
			return mwComplementTime
		}
		return base.Add(time.Duration(n) * time.Hour)
	}
	add := func(path, kind string, topic int, lines []string) string {
		c.Docs = append(c.Docs, GenDocument{
			Path: path, Kind: kind, Topic: topic,
			Time:  at(kind, len(c.Docs)),
			Lines: lines,
		})
		return path
	}

	// mention names all three query terms and settles nothing. Every copy carries it, so the
	// verbatim question's terms are present in twelve identical documents and not only in the
	// complement.
	mention := func(s MustWinSubject) string {
		return fmt.Sprintf("This record concerns the %s, its %s and its %s.", s.Subject, s.Relation, s.Qualifier)
	}

	for i := range subs {
		s := &subs[i]

		// --- the group: Copies byte-identical documents stating fact A, SHORT ---
		body := []string{
			fmt.Sprintf("# %s %s", s.Subject, s.Relation),
			mention(*s),
			fmt.Sprintf("The %s of the %s is %s.", s.Relation, s.Subject, s.ValueA),
		}
		for len(body) < spec.CopyLines {
			body = append(body, mwNoise(noiseR, noisePool, 12))
		}
		for k := 0; k < spec.Copies; k++ {
			lines := append([]string(nil), body...)
			s.GroupPaths = append(s.GroupPaths,
				add(fmt.Sprintf("group/%s-copy%02d.md", s.Subject, k), "mw-group", i, lines))
		}

		// --- the complement: fact B, LONG, and reachable by a relation-alone query ---
		comp := []string{
			fmt.Sprintf("# %s %s", s.Subject, s.Qualifier),
			mention(*s),
			fmt.Sprintf("The %s of the %s is %s.", s.Qualifier, s.Subject, s.ValueB),
			// Names the relation and gives no value for it. Without this line a
			// relation-alone query cannot return the complement at all, and "inside the
			// candidate set" would fail for a structural reason rather than an
			// interesting one.
			fmt.Sprintf("The %s of the %s is not settled in this record.", s.Relation, s.Subject),
		}
		for len(comp) < spec.ComplementLines {
			comp = append(comp, mwNoise(noiseR, noisePool, 12))
		}
		s.Complement = add(fmt.Sprintf("complement/%s-%s.md", s.Subject, s.Qualifier), "mw-complement", i, comp)
	}

	// --- the qualifier, stated with a real value for OTHER subjects ---
	//
	// Placed after every subject's own documents so the loop can name a different subject
	// without depending on generation order.
	for i := range subs {
		s := &subs[i]
		for k := 0; k < spec.QualifierElsewhere; k++ {
			other := subs[(i+1+k)%len(subs)]
			if other.Subject == s.Subject {
				other = subs[(i+1)%len(subs)]
			}
			lines := []string{
				fmt.Sprintf("# %s %s", other.Subject, s.Qualifier),
				fmt.Sprintf("This record concerns the %s and its %s.", other.Subject, s.Qualifier),
				fmt.Sprintf("The %s of the %s is %s.", s.Qualifier, other.Subject, elsewhereVals[i][k]),
				fmt.Sprintf("A %s of %s is what is on file for the %s.", s.Qualifier, elsewhereVals[i][k], other.Subject),
			}
			for len(lines) < spec.ElsewhereLines {
				lines = append(lines, mwNoise(noiseR, noisePool, 12))
			}
			s.ElsewherePaths = append(s.ElsewherePaths,
				add(fmt.Sprintf("elsewhere/%s-%s-%02d.md", s.Qualifier, other.Subject, k), "mw-elsewhere", i, lines))
		}
	}

	// --- pure noise ---
	for k := 0; k < spec.Filler; k++ {
		lines := []string{fmt.Sprintf("# %s", noisePool[docR.IntN(len(noisePool))])}
		for len(lines) < spec.FillerLines {
			lines = append(lines, mwNoise(noiseR, noisePool, 12))
		}
		add(fmt.Sprintf("filler/doc%04d.md", k), "filler", -1, lines)
	}

	for _, s := range subs {
		c.Questions = append(c.Questions, GenQuestion{
			ID:         s.ID,
			Text:       fmt.Sprintf(redQuestionFrame, s.Relation, s.Qualifier, s.Subject),
			Answerable: true,
			AnswerLine: -1, RestateLine: -1, retractionDoc: -1, complementIdx: -1,

			AnswerPath:      s.GroupPaths[0],
			DuplicatePaths:  s.GroupPaths,
			ComplementPath:  s.Complement,
			DecoyPaths:      s.ElsewherePaths,
			GroupValue:      s.ValueA,
			ComplementValue: s.ValueB,
			RedQualifier:    s.Qualifier,
			MustContain:     []string{s.ValueA, s.ValueB},

			RedCell:         "mustwin",
			RedDuplication:  RedDupIdentical,
			RedCompleteness: RedSplit,
			RedProximity:    RedNear,
			RedHost:         RedHostOwn,
		})
	}
	return c, subs, nil
}

// --- gate 1: structure. No embeddings, no model. ---

// MustWinStructure is what gate 1 checked, reported rather than asserted.
type MustWinStructure struct {
	Documents   int    `json:"documents"`
	Questions   int    `json:"questions"`
	Fingerprint string `json:"fingerprint"`

	MinGroup           int `json:"min_group"`
	SeatCut            int `json:"seat_cut"`
	MinQualifierElse   int `json:"min_qualifier_elsewhere"`
	BothFacts          int `json:"documents_carrying_both_facts"`
	ComplementsMissing int `json:"complements_missing_fact_b"`
	// CopyTextsIdentical is how many subjects' groups are byte-identical throughout.
	CopyTextsIdentical int `json:"groups_byte_identical"`
	// ComplementsOldest counts complements dated before every document of their group. A
	// complement that is the newest wins the recency slot and is seated whatever its rank —
	// measured, not supposed: that is what the first build did in 11 of 16 questions.
	ComplementsOldest int `json:"complements_older_than_their_group"`
	// ComplementReachable counts complements that name the relation, i.e. that a
	// relation-alone query can return at all.
	ComplementReachable int `json:"complements_naming_the_relation"`
}

// MustWinGate1 checks the corpus's structure and returns what it found. It returns an error
// when a property the later gates depend on is absent — a gate that passed on a corpus lacking
// the condition would make every later number meaningless.
func MustWinGate1(c *GenCorpus, subs []MustWinSubject) (MustWinStructure, error) {
	st := MustWinStructure{
		Documents: len(c.Docs), Questions: len(c.Questions),
		Fingerprint: c.Fingerprint(), SeatCut: redSeatCount,
	}
	byPath := make(map[string]GenDocument, len(c.Docs))
	for _, d := range c.Docs {
		byPath[d.Path] = d
	}

	for _, s := range subs {
		if st.MinGroup == 0 || len(s.GroupPaths) < st.MinGroup {
			st.MinGroup = len(s.GroupPaths)
		}
		if st.MinQualifierElse == 0 || len(s.ElsewherePaths) < st.MinQualifierElse {
			st.MinQualifierElse = len(s.ElsewherePaths)
		}

		first := byPath[s.GroupPaths[0]].Text()
		identical := true
		for _, p := range s.GroupPaths {
			d, ok := byPath[p]
			if !ok {
				return st, fmt.Errorf("gate1: %s names a group document not in the corpus: %s", s.ID, p)
			}
			if !strings.Contains(d.Text(), s.ValueA) {
				return st, fmt.Errorf("gate1: %s's group document %s does not carry fact A (%s)", s.ID, p, s.ValueA)
			}
			if d.Text() != first {
				identical = false
			}
		}
		if identical {
			st.CopyTextsIdentical++
		}

		comp, ok := byPath[s.Complement]
		if !ok {
			return st, fmt.Errorf("gate1: %s names a complement not in the corpus: %s", s.ID, s.Complement)
		}
		if !strings.Contains(comp.Text(), s.ValueB) {
			st.ComplementsMissing++
		}
		if strings.Contains(comp.Text(), s.Relation) {
			st.ComplementReachable++
		}
		older := true
		for _, p := range s.GroupPaths {
			if !comp.Time.Before(byPath[p].Time) {
				older = false
			}
		}
		if older {
			st.ComplementsOldest++
		}

		// The qualifier must be SETTLED elsewhere, with a value, for another subject.
		for _, p := range s.ElsewherePaths {
			d, ok := byPath[p]
			if !ok {
				return st, fmt.Errorf("gate1: %s names an elsewhere document not in the corpus: %s", s.ID, p)
			}
			if !strings.Contains(d.Text(), s.Qualifier) {
				return st, fmt.Errorf("gate1: %s's elsewhere document %s does not name the qualifier %s",
					s.ID, p, s.Qualifier)
			}
			if strings.Contains(d.Text(), s.Subject) {
				return st, fmt.Errorf("gate1: %s's elsewhere document %s is about this subject, not another",
					s.ID, p)
			}
			if strings.Contains(d.Text(), s.ValueB) {
				return st, fmt.Errorf("gate1: %s's elsewhere document %s carries fact B", s.ID, p)
			}
		}

		// No document anywhere may carry both facts. Checked over EVERY document, because a
		// filler that happened to carry both would break the condition just as thoroughly —
		// which minted tokens of one fixed length make impossible by construction, and this
		// checks it anyway.
		for _, d := range c.Docs {
			text := d.Text()
			if strings.Contains(text, s.ValueA) && strings.Contains(text, s.ValueB) {
				st.BothFacts++
			}
		}
	}

	switch {
	case st.MinGroup <= redSeatCount:
		return st, fmt.Errorf("gate1: smallest group is %d, which is not more than the %d seats",
			st.MinGroup, redSeatCount)
	case st.MinQualifierElse <= 0:
		return st, fmt.Errorf("gate1: a qualifier is stated nowhere but its own complement")
	case st.BothFacts > 0:
		return st, fmt.Errorf("gate1: %d document(s) carry both facts", st.BothFacts)
	case st.ComplementsMissing > 0:
		return st, fmt.Errorf("gate1: %d complement(s) do not carry fact B", st.ComplementsMissing)
	case st.ComplementReachable != len(subs):
		return st, fmt.Errorf("gate1: %d of %d complements name the relation; the rest cannot be "+
			"returned by a relation-alone query at all", st.ComplementReachable, len(subs))
	case st.ComplementsOldest != len(subs):
		return st, fmt.Errorf("gate1: %d of %d complements are older than their group; a newer one "+
			"wins the recency slot and is seated whatever its rank", st.ComplementsOldest, len(subs))
	}
	return st, nil
}

// MustWinQueries are gate 2's four query kinds. The single-term ones are the point: the last
// corpus passed a verbatim check at 81 % and collapsed to 41 % because nobody sent the
// qualifier by itself.
func MustWinQueries(subs []MustWinSubject) []RankVariant {
	byID := make(map[string]MustWinSubject, len(subs))
	for _, s := range subs {
		byID[s.ID] = s
	}
	return []RankVariant{
		{Name: "verbatim", Query: func(q GenQuestion) string { return q.Text }},
		{Name: "qualifier-alone", Query: func(q GenQuestion) string { return byID[q.ID].Qualifier }},
		{Name: "subject-alone", Query: func(q GenQuestion) string { return byID[q.ID].Subject }},
		{Name: "relation-alone", Query: func(q GenQuestion) string { return byID[q.ID].Relation }},
	}
}

// MustWinSubjectIDs returns the first n question IDs, for gate 3's subset.
func MustWinSubjectIDs(subs []MustWinSubject, n int) []string {
	ids := make([]string, 0, len(subs))
	for _, s := range subs {
		ids = append(ids, s.ID)
	}
	sort.Strings(ids)
	if n > 0 && n < len(ids) {
		ids = ids[:n]
	}
	return ids
}
