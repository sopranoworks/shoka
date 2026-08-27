package libbench

// The element-ambiguity check: run every rubric element's OWN predicate over every
// document of the corpus it grades, and report which documents satisfy it.
//
// # The rule
//
// An element is satisfied by its subject and by nothing else in the corpus it grades.
//
//   - One satisfying document is correct.
//   - Zero means the element cannot be satisfied by anything the corpus holds — a defect
//     of its own, and one nothing else would notice, because an element nothing can
//     satisfy simply never passes and looks like a hard question.
//   - More than one is the ambiguity: the element can pass on an answer that drew on the
//     other document and never touched the one the element is about. That is not a
//     weaker test. It is a test of something nobody chose.
//
// # Why it runs the element's own predicate
//
// Because a re-implementation of the test would be a second declaration of what the
// element asks, free to drift from the first, and the drift would be invisible in
// exactly the direction that matters: the check would go on reporting "one document"
// about a question the rubric had stopped asking. The elements are values with their
// predicates attached (rubric.go) and this file calls those values. There is one
// predicate per element and both callers run it.
//
// # Why it builds the corpus rather than reading the source
//
// The rubric grades an answer written from documents the librarian was served out of
// the store. So the check reads them out of the store too, written by the writer a
// trial writes with, under the same fixed commit clock — not out of the map literal
// they were declared in. A generated haystack is not in a map literal at all, and a
// case whose Build depends on what the store does with a path (both temporal cases do)
// would be checked against something the trial never sees.

import (
	"context"
	"fmt"
	"sort"
	"strings"
)

// ElementFinding is one element's result: the paths of the documents whose text
// satisfies its predicate, in path order.
type ElementFinding struct {
	Case    string
	Element string
	Subject string
	Absent  bool
	Satisfy []string
	Docs    int
}

// Ambiguous reports whether more than one document satisfies the element.
func (f ElementFinding) Ambiguous() bool { return len(f.Satisfy) > 1 }

// Unsatisfiable reports whether nothing in the corpus satisfies the element.
func (f ElementFinding) Unsatisfiable() bool { return len(f.Satisfy) == 0 }

// OnSubject reports whether the single satisfying document is the one the element
// declares as its subject.
func (f ElementFinding) OnSubject() bool {
	return len(f.Satisfy) == 1 && f.Satisfy[0] == f.Subject
}

// String is the row a report quotes.
func (f ElementFinding) String() string {
	verdict := "OK"
	switch {
	case f.Unsatisfiable():
		verdict = "NOTHING SATISFIES IT"
	case f.Ambiguous():
		verdict = fmt.Sprintf("AMBIGUOUS (%d documents)", len(f.Satisfy))
	case !f.OnSubject():
		verdict = "WRONG SUBJECT (declared " + f.Subject + ")"
	}
	neg := ""
	if f.Absent {
		neg = " [absent]"
	}
	return fmt.Sprintf("%-22s %-22s%s  %s  <- %s", f.Case, f.Element, neg, verdict, strings.Join(f.Satisfy, ", "))
}

// CorpusDoc is one document as the store holds it.
type CorpusDoc struct {
	Path string
	Text string
}

// BuildCorpusDocs builds the case's corpus with the writer a trial uses and reads every
// document back out of the store.
func BuildCorpusDocs(ctx context.Context, c Case) ([]CorpusDoc, TrialCorpus, error) {
	env, _, err := buildCorpusStore(ctx, c)
	if err != nil {
		return nil, TrialCorpus{}, err
	}
	defer env.close()

	paths, err := listAllPaths(env, "")
	if err != nil {
		return nil, TrialCorpus{}, err
	}
	sort.Strings(paths)
	docs := make([]CorpusDoc, 0, len(paths))
	for _, p := range paths {
		text, rErr := env.s.ReadFile(benchNS, benchProject, p)
		if rErr != nil {
			return nil, TrialCorpus{}, fmt.Errorf("read %s: %w", p, rErr)
		}
		docs = append(docs, CorpusDoc{Path: p, Text: text})
	}
	return docs, env.manifest, nil
}

// listAllPaths walks the project's directories. ListFiles is per-directory and marks a
// directory with a trailing slash; nothing else in the tree needs a recursive lister,
// so it is here rather than in storage.
func listAllPaths(env *trialEnv, dir string) ([]string, error) {
	names, _, err := env.s.ListFiles(benchNS, benchProject, dir)
	if err != nil {
		return nil, fmt.Errorf("list %q: %w", dir, err)
	}
	var out []string
	for _, n := range names {
		full := n
		if dir != "" {
			full = strings.TrimSuffix(dir, "/") + "/" + n
		}
		if strings.HasSuffix(n, "/") {
			sub, sErr := listAllPaths(env, strings.TrimSuffix(full, "/"))
			if sErr != nil {
				return nil, sErr
			}
			out = append(out, sub...)
			continue
		}
		out = append(out, full)
	}
	return out, nil
}

// CheckElements builds the case's corpus and runs each of its SUBJECT elements over
// every document. Form elements are left alone: no document is their subject and a
// corpus cannot answer for them.
func CheckElements(ctx context.Context, c Case) ([]ElementFinding, TrialCorpus, error) {
	r, ok := c.(Rubricked)
	if !ok {
		return nil, TrialCorpus{}, fmt.Errorf("case %q declares no rubric: its elements cannot be checked against its corpus", c.Name())
	}
	docs, manifest, err := BuildCorpusDocs(ctx, c)
	if err != nil {
		return nil, TrialCorpus{}, err
	}
	return CheckElementsOn(c.Name(), r.Rubric(), docs), manifest, nil
}

// CheckElementsOn is CheckElements over a corpus already in hand, so a caller that has
// built one can check several rubrics against it without rebuilding it each time.
func CheckElementsOn(caseName string, rub Rubric, docs []CorpusDoc) []ElementFinding {
	norm := make([]string, len(docs))
	for i, d := range docs {
		norm[i] = rub.Norm(d.Text)
	}
	var out []ElementFinding
	for _, e := range rub.Elements {
		if e.Subject == "" {
			continue
		}
		f := ElementFinding{Case: caseName, Element: e.Name, Subject: e.Subject, Absent: e.Absent, Docs: len(docs)}
		for i, d := range docs {
			text := norm[i]
			if e.Raw {
				text = d.Text
			}
			if e.Present(text) {
				f.Satisfy = append(f.Satisfy, d.Path)
			}
		}
		out = append(out, f)
	}
	return out
}

// --- the other half: does the element's subject REACH the answerer ---------------
//
// `2c45ce8` gave every element one guarantee — satisfied by its own subject and by
// nothing else in the corpus it grades. That is not enough, and what it misses was found
// on 2026-08-26 by measuring a gate nobody suspected:
//
//	`mmlu-confusion`'s `decoy_absent` is UNAMBIGUOUS — the decoy is the only document in
//	the corpus that satisfies its predicate — and the decoy ranks 20 of 20 and has never
//	been served, at 8cb435c, at the branch tip, and at 109 of the 110 commits between.
//	So for seven weeks the element asserted that an answer written from
//	docs/backend-stack.md does not happen to contain four words that appear nowhere in
//	docs/backend-stack.md.
//
// **Unambiguous and inert are compatible**, and nothing in the suite could tell them
// apart. The rule that closes it:
//
//	An element's subject must be REACHABLE BY THE CASE'S OWN QUESTION, into the window
//	that serves the answerer.
//
// # The window is the one that SERVES, not the one that retrieves
//
// A search returns `limit` rows; the loop reads `librarian.AutoReadPlaces()` of them
// without being asked, and those are the documents an answer can be written from. A
// subject at rank 20 of 20 is not served, and neither is one at rank 4 of a window of
// three. The number is read from pkg/librarian rather than spelled again here, so the
// check and the loop cannot disagree about what "served" means while both stay green.
//
// # Object elements are out of scope, once
//
// They are computed from the librarian's Result — the provenance, the citations, the
// trace — and no document is their subject, so there is nothing for retrieval to reach.
// What they are checked against is declared beside them (objectelement.go).

// ReachFinding is one subject element's result for one phrasing of the case's question:
// where its subject landed, and whether the answerer was served it.
type ReachFinding struct {
	Case     string
	Element  string
	Subject  string
	Question string
	// Rank is the subject's 1-based position in the retrieved list, or 0 when retrieval
	// did not return it at all.
	Rank int
	// Retrieved is how many rows the search returned, so a rank reads as "n of m".
	Retrieved int
	// Served is the rows the loop put in front of the answerer, in order.
	Served []string
	// Reached reports that the subject is among them.
	Reached bool
	// Route is which derivation produced the ranks: the term one alone, or the fused
	// one. A table that does not say which it is cannot be read, and 92f8fb1's table
	// did not say — it was the term derivation's and nothing on it admitted so.
	Route ReachRoute
	// Scored is how many of the retrieved rows carried a cosine. A hit carries one
	// exactly when its document has a stored vector (librarian.Hit.Similarity), so it
	// is the evidence that the route named actually ran: zero on the fused route means
	// the door degraded to the term derivation and the two tables are the same table.
	Scored int
}

// Inert reports that the element's subject never reaches the answerer, so the element
// cannot be testing what it names however precisely it is worded.
func (f ReachFinding) Inert() bool { return !f.Reached }

// String is the row a report quotes.
func (f ReachFinding) String() string {
	verdict := fmt.Sprintf("SERVED (rank %d of %d)", f.Rank, f.Retrieved)
	if f.Inert() {
		where := fmt.Sprintf("rank %d of %d", f.Rank, f.Retrieved)
		if f.Rank == 0 {
			where = fmt.Sprintf("not retrieved at all, of %d", f.Retrieved)
		}
		verdict = "INERT — " + where + ", never served"
	}
	route := string(f.Route)
	if f.Route == RouteFused {
		route = fmt.Sprintf("fused/%d scored", f.Scored)
	}
	return fmt.Sprintf("%-22s %-22s %s  <- %s  [%s]", f.Case, f.Element, verdict, f.Subject, route)
}

// CheckSubjectsReach runs one phrasing of a case's question through the real retrieval
// path and reports, per subject element, whether the element's subject reached the
// answerer.
//
// It drives Corpus.SearchReading through the trial's own environment — the same door
// internal/tools/librarian.go wires and pkg/librarian/tools.go calls — because a bare
// corpus meant two different things across this branch and a check that took the other
// route would be measuring the wiring rather than the fixture.
func CheckSubjectsReach(ctx context.Context, cfg Config, c Case, in StandIn, question string, limit int) ([]ReachFinding, TrialCorpus, error) {
	r, ok := c.(Rubricked)
	if !ok {
		return nil, TrialCorpus{}, fmt.Errorf("case %q declares no rubric", c.Name())
	}
	hits, read, manifest, err := ServedProbeWithStandIn(ctx, cfg, c, in, question, limit)
	if err != nil {
		return nil, TrialCorpus{}, err
	}
	route := RouteTerm
	if cfg.Vector {
		route = RouteFused
	}
	rank := make(map[string]int, len(hits))
	scored := 0
	for i, h := range hits {
		if h.Similarity != nil {
			scored++
		}
		if _, seen := rank[h.Path]; !seen {
			rank[h.Path] = i + 1
		}
	}
	served := make(map[string]bool, len(read))
	for _, p := range read {
		served[p] = true
	}

	seen := map[string]bool{}
	var out []ReachFinding
	for _, e := range r.Rubric().Elements {
		if e.Subject == "" || seen[e.Name] {
			continue
		}
		seen[e.Name] = true
		out = append(out, ReachFinding{
			Case: c.Name(), Element: e.Name, Subject: e.Subject, Question: question,
			Rank: rank[e.Subject], Retrieved: len(hits),
			Served: read, Reached: served[e.Subject],
			Route: route, Scored: scored,
		})
	}
	return out, manifest, nil
}

// --- both routes: the term derivation and the fused one --------------------------
//
// `92f8fb1` §6.1 named the gap this closes. The reach check ran where no embedder was
// configured, so `search.Q.ToCvec` returned `ErrNotEmbedded`, the door ran `ToClex`, and
// every rank in that table came from the term derivation alone.
//
// In production both halves rank and RRF fuses them, so a table built on one half can be
// wrong in either direction: a subject the semantic half would lift into the window reads
// INERT, and a subject the term half serves may sit outside the window once the other half
// competes for the same seats.
//
//	ToClex : Q ⇒ C  =  BM25(Q)
//	ToCvec : Q ⇒ C  =  RRF( MMR( Cosine(Q', D) ), MMR( Q.ToClex ) )
//
// # What a fused table built on the stand-in embedder establishes
//
// That the fused path is EXERCISED — the index is built, both halves rank, MMR selects and
// RRF fuses — and that a subject can be lifted or lost by the semantic half rather than
// only by the term one. `Scored` is what says so: a hit carries a cosine exactly when the
// document has a stored vector, so a fused row with no scored hits is a fused route that
// silently degraded to the term one, and the whole comparison would then be a lie told
// twice.
//
// # What it does NOT establish
//
// Where a real embedder would put anything. HashEmbedder's cosine tracks TOKEN OVERLAP,
// not meaning; two documents saying the same thing in different words are far apart here
// and near each other under a model. `6c9688e` §2.5 measured the consequence — with the
// stand-in in play `mmlu-recall`'s needle fell to rank 12 in the fused route with nothing
// competing for it — so a disagreement between the two tables has three possible causes
// and the stand-in's geometry is one of them. See the report; do not rewrite a fixture on
// a stand-in's ranks.
//
// # What the loss looks like when it is the stand-in
//
// Measured 2026-08-27, over the two corpora and every phrasing: 54 subject rows cross the
// window between the routes and every one of them crosses the same way, term SERVED →
// fused INERT. A semantic half carrying signal would rescue a subject somewhere; this one
// never does. The mechanism is that a feature hash over term frequencies gives a 25 kB
// document broad support across all 256 buckets, so it scores moderately against ANY
// query, while a 251-byte document that ANSWERS the question touches few buckets — over
// mmlu-recall's corpus (median document 338 bytes) the needle sits at cosine rank 16
// behind five documents seventy-five times its length.
//
// The loss is then a SEATING effect and not a scoring one: each half is opened at
// 2 x limit (search.Q.ToCvec), and the same subject is absent from the answer at limit 10
// and 20 and present at rank 4 at limit 40, 80 and 141, while its own scores cannot depend
// on what the caller asked for. That is the shipped fusion giving the semantic half half
// the seats — correct given a working embedder, pathological given a hash.

// ReachRoute names which derivation a reach measurement ran on.
type ReachRoute string

const (
	// RouteTerm is Q.ToClex: BM25 alone, which is what the door runs when the question
	// has no vector. It is the route the ordinary suite can take with no backend at all.
	RouteTerm ReachRoute = "term"
	// RouteFused is Q.ToCvec: the semantic half and the term half, each seated by MMR
	// and fused by RRF. It is the route production takes.
	RouteFused ReachRoute = "fused"
)

// ReachPair is one element's subject measured on both routes over the same corpus and
// the same question.
type ReachPair struct {
	Term  ReachFinding
	Fused ReachFinding
}

// Moved reports that the two routes disagree about whether the answerer is served the
// element's subject. It is the finding: an element inert on the route production takes
// is inert whatever the term-only table says, and one served only by the term half is
// a fixture whose posing depends on the half that is not the product's.
func (p ReachPair) Moved() bool { return p.Term.Reached != p.Fused.Reached }

// String is the side-by-side row a report quotes.
func (p ReachPair) String() string {
	mark := "  "
	if p.Moved() {
		mark = "->"
	}
	return fmt.Sprintf("%s %-22s %-22s term: %-30s fused: %-30s <- %s",
		mark, p.Term.Case, p.Term.Element,
		reachCell(p.Term), reachCell(p.Fused), p.Term.Subject)
}

// Cell is one route's verdict on this element, short enough for two to sit on a line —
// "SERVED (rank 2 of 10)", "INERT (rank 7 of 10)", "INERT (unretrieved of 10)".
//
// It is exported because a caller outside this package needs to name one half of a pair in
// its own message: the ladder gate that measures the fused column with the configured
// embedder reports a surviving crossing by quoting both routes' cells, and a caller that
// re-derived that string from Rank and Retrieved would be a second place that decides how
// a rank reads.
func (f ReachFinding) Cell() string { return reachCell(f) }

// reachCell is one route's verdict, short enough for two to sit on a line.
func reachCell(f ReachFinding) string {
	if f.Inert() {
		if f.Rank == 0 {
			return fmt.Sprintf("INERT (unretrieved of %d)", f.Retrieved)
		}
		return fmt.Sprintf("INERT (rank %d of %d)", f.Rank, f.Retrieved)
	}
	return fmt.Sprintf("SERVED (rank %d of %d)", f.Rank, f.Retrieved)
}

// CheckSubjectsReachOnBothRoutes runs the reach check twice over the same case and the
// same question — once with the vector half out of play and once with it in — and pairs
// the two tables per element.
//
// It returns both corpus manifests rather than one, because the claim the comparison
// rests on is that the two routes ranked the SAME documents: two tables over two corpora
// are not a comparison, and the corpus is rebuilt for each route.
//
// The embedder is the caller's. A nil one is refused rather than filled in from the
// config, because filling it in would construct the endpoint's embedder and contact a
// deployment, which is the one thing a check that runs in the ordinary suite must never
// do.
func CheckSubjectsReachOnBothRoutes(ctx context.Context, cfg Config, c Case, in StandIn, question string, limit int) ([]ReachPair, TrialCorpus, TrialCorpus, error) {
	if in.Embedder == nil {
		return nil, TrialCorpus{}, TrialCorpus{}, fmt.Errorf(
			"the fused route needs an embedder supplied by the caller: a nil one would be built from " +
				"the config's endpoint, and this check must contact nothing")
	}
	term := cfg
	term.Vector = false
	fused := cfg
	fused.Vector = true

	termFindings, termCorpus, err := CheckSubjectsReach(ctx, term, c, in, question, limit)
	if err != nil {
		return nil, TrialCorpus{}, TrialCorpus{}, fmt.Errorf("term route: %w", err)
	}
	fusedFindings, fusedCorpus, err := CheckSubjectsReach(ctx, fused, c, in, question, limit)
	if err != nil {
		return nil, termCorpus, TrialCorpus{}, fmt.Errorf("fused route: %w", err)
	}

	byElement := make(map[string]ReachFinding, len(fusedFindings))
	for _, f := range fusedFindings {
		byElement[f.Element] = f
	}
	out := make([]ReachPair, 0, len(termFindings))
	for _, t := range termFindings {
		f, ok := byElement[t.Element]
		if !ok {
			return nil, termCorpus, fusedCorpus, fmt.Errorf(
				"element %q of case %q was measured on the term route and not on the fused one: "+
					"the two tables are over different rubrics", t.Element, t.Case)
		}
		out = append(out, ReachPair{Term: t, Fused: f})
	}
	return out, termCorpus, fusedCorpus, nil
}
