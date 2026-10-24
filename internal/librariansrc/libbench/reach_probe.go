package libbench

import (
	"context"
	"fmt"
)

// --- does a document a case names REACH the rows ---------------------------------
//
// A document that answers a question has to come back for it. Where it lands is the whole of
// what this tool is measured by, and two things the search does are separate questions:
//
//   - the RETRIEVED window: the `limit` rows the search returns, in rank order;
//   - the window that is READ: of those rows, the top librarian.AutoReadPlaces() are returned
//     with the text found in the document and the rest with only the snippet they matched.
//
// A needed document at rank 20 of 20 is returned, but as a snippet; one outside the rows is not
// returned at all. The number of read places is read from pkg/librarian rather than spelled
// again here, so the check and the tool cannot disagree about what "read" means.
//
// Unambiguous and inert were compatible once (2026-08-26): a decoy that ranked 20 of 20 and was
// never read made a check over it assert nothing for seven weeks. The rule that closes it is
// that the document a case NAMES must be reachable by the case's own question, into the rows
// that are read - and a fixture whose document is not is a fixture to repair, not a document
// to narrow the wording around.

// ReachFinding is one needed document's result for one phrasing of the case's question: where
// it landed, and whether it is among the rows that are read.
type ReachFinding struct {
	Case     string
	Subject  string
	Question string
	// Rank is the subject's 1-based position in the retrieved list, or 0 when retrieval
	// did not return it at all.
	Rank int
	// Retrieved is how many rows the search returned, so a rank reads as "n of m".
	Retrieved int
	// Served is the rows that are read - returned with the text found in the document - in order.
	Served []string
	// Reached reports that the document is among them.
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
	// DegradeCause is the derivation's own error text behind a degrade (item CK),
	// carried from the corpus's own record (librariansrc.Corpus.DegradedLastSearch)
	// rather than re-derived from Scored == 0 — empty whenever the search did not
	// degrade. It is what lets a "carried no scored hit" failure say WHY rather than
	// only THAT.
	DegradeCause string
}

// Inert reports that the document is not among the rows that are read, so a question that is
// meant to be answered from it is not posed.
func (f ReachFinding) Inert() bool { return !f.Reached }

// String is the row a report quotes.
func (f ReachFinding) String() string {
	verdict := fmt.Sprintf("READ (rank %d of %d)", f.Rank, f.Retrieved)
	if f.Inert() {
		where := fmt.Sprintf("rank %d of %d", f.Rank, f.Retrieved)
		if f.Rank == 0 {
			where = fmt.Sprintf("not retrieved at all, of %d", f.Retrieved)
		}
		verdict = "INERT — " + where + ", not read"
	}
	route := string(f.Route)
	if f.Route == RouteFused {
		route = fmt.Sprintf("fused/%d scored", f.Scored)
		if f.Scored == 0 && f.DegradeCause != "" {
			// The door degraded to the term derivation, and this is WHY (item CK) —
			// not just that Scored is zero.
			route += ": " + f.DegradeCause
		}
	}
	return fmt.Sprintf("%-22s %s  <- %s  [%s]", f.Case, verdict, f.Subject, route)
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
	p, err := OpenReachProbe(ctx, cfg, c, in)
	if err != nil {
		return nil, TrialCorpus{}, err
	}
	defer p.Close()
	out, err := p.Subjects(ctx, question, limit)
	if err != nil {
		return nil, TrialCorpus{}, err
	}
	return out, p.Corpus(), nil
}

// ReachProbe is one case's built corpus, kept open so that a FAMILY of phrasings can be
// asked of it.
//
// # Why it exists — item AV, 2026-09-03
//
// [CheckSubjectsReach] builds the store, writes the corpus, waits for the WAL and — on the
// fused route — builds the whole vector index, for ONE question, and tears it all down. The
// two checks that sweep a question family therefore paid that per phrasing: 35 (case,
// phrasing) pairs became 35 builds on the term route and another 70 across the two routes,
// which was 49 of the package's 78 seconds. The corpus does not depend on the question.
//
// # Why reusing it is safe
//
// The probe is READ-ONLY: `SearchReading` derives a ranking and a set of read places from the
// query and writes nothing back, so an answer is a function of its own query and of the
// corpus, and asking a second phrasing cannot change what a third one sees. Nothing here is
// shared between tests — a probe is opened and closed inside one subtest — so there is no
// ordering dependence and no state a `-race` run could catch between them.
//
// It does NOT weaken anything: same corpus, same seed, same document set, same door, same
// window. What changes is how many times the identical corpus is built.
type ReachProbe struct {
	env    *trialEnv
	route  ReachRoute
	needed []string
	name   string
}

// OpenReachProbe builds the case's corpus once, on the same construction every check here
// runs, and returns a probe that answers any number of questions about it. The caller closes it.
func OpenReachProbe(ctx context.Context, cfg Config, c Case, in StandIn) (*ReachProbe, error) {
	env, err := buildTrialEnv(ctx, cfg, c, in)
	if err != nil {
		return nil, err
	}
	route := RouteTerm
	if cfg.Vector {
		route = RouteFused
	}
	return &ReachProbe{env: env, route: route, needed: c.Needed(), name: c.Name()}, nil
}

// Close releases the built corpus. It is safe on a nil probe, so a caller may defer it
// beside a failed open.
func (p *ReachProbe) Close() {
	if p == nil {
		return
	}
	p.env.close()
}

// Corpus is the manifest of what was built — the document count and the hash a comparison
// of two tables has to agree on.
func (p *ReachProbe) Corpus() TrialCorpus { return p.env.manifest }

// Subjects asks one phrasing and reports, per needed document, whether it reached the rows
// that are read.
func (p *ReachProbe) Subjects(ctx context.Context, question string, limit int) ([]ReachFinding, error) {
	hits, read, err := p.env.servedProbe(ctx, question, limit)
	if err != nil {
		return nil, err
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
	for _, path := range read {
		served[path] = true
	}
	// The cause behind THIS search's own degrade, if any — read once, off the corpus's
	// own record, rather than re-derived per element below (item CK).
	var degradeCause string
	if degraded, _, cause := p.env.corpus.DegradedLastSearch(); degraded && cause != nil {
		degradeCause = cause.Error()
	}

	var out []ReachFinding
	for _, path := range p.needed {
		out = append(out, ReachFinding{
			Case: p.name, Subject: path, Question: question,
			Rank: rank[path], Retrieved: len(hits),
			Served: read, Reached: served[path],
			Route: p.route, Scored: scored, DegradeCause: degradeCause,
		})
	}
	return out, nil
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

// ReachPair is one needed document measured on both routes over the same corpus and the same
// question.
type ReachPair struct {
	Term  ReachFinding
	Fused ReachFinding
}

// Moved reports that the two routes disagree about whether the document is among the rows that
// are read. It is the finding: a document inert on the route production takes is inert whatever
// the term-only table says, and one read only by the term half is a fixture whose posing
// depends on the half that is not the product's.
func (p ReachPair) Moved() bool { return p.Term.Reached != p.Fused.Reached }

// String is the side-by-side row a report quotes.
func (p ReachPair) String() string {
	mark := "  "
	if p.Moved() {
		mark = "->"
	}
	return fmt.Sprintf("%s %-22s term: %-30s fused: %-30s <- %s",
		mark, p.Term.Case,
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
	return fmt.Sprintf("READ (rank %d of %d)", f.Rank, f.Retrieved)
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
	p, err := OpenBothRoutesProbe(ctx, cfg, c, in)
	if err != nil {
		return nil, TrialCorpus{}, TrialCorpus{}, err
	}
	defer p.Close()
	pairs, err := p.Pairs(ctx, question, limit)
	termCorpus, fusedCorpus := p.Corpora()
	if err != nil {
		return nil, termCorpus, fusedCorpus, err
	}
	return pairs, termCorpus, fusedCorpus, nil
}

// BothRoutesProbe is the pair of built corpora — one per route — kept open so that a family
// of phrasings can be asked of both.
//
// It is [ReachProbe]'s reason twice over (item AV, 2026-09-03): the side-by-side check built
// two corpora per phrasing, and the fused one carries the whole vector index. The two
// corpora are separate builds, as they were before, because the assertion the comparison
// rests on is that the two routes ranked the SAME documents and a shared store would make
// that agreement true by construction rather than by measurement.
type BothRoutesProbe struct {
	term  *ReachProbe
	fused *ReachProbe
}

// OpenBothRoutesProbe builds the case's corpus on each route. The caller closes it.
func OpenBothRoutesProbe(ctx context.Context, cfg Config, c Case, in StandIn) (*BothRoutesProbe, error) {
	if in.Embedder == nil {
		return nil, fmt.Errorf(
			"the fused route needs an embedder supplied by the caller: a nil one would be built from " +
				"the config's endpoint, and this check must contact nothing")
	}
	termCfg := cfg
	termCfg.Vector = false
	fusedCfg := cfg
	fusedCfg.Vector = true

	term, err := OpenReachProbe(ctx, termCfg, c, in)
	if err != nil {
		return nil, fmt.Errorf("term route: %w", err)
	}
	fused, err := OpenReachProbe(ctx, fusedCfg, c, in)
	if err != nil {
		term.Close()
		return nil, fmt.Errorf("fused route: %w", err)
	}
	return &BothRoutesProbe{term: term, fused: fused}, nil
}

// Close releases both built corpora.
func (p *BothRoutesProbe) Close() {
	if p == nil {
		return
	}
	p.term.Close()
	p.fused.Close()
}

// Corpora is the two manifests, term first. A caller compares their hashes: two tables over
// two different corpora are not a comparison.
func (p *BothRoutesProbe) Corpora() (term, fused TrialCorpus) {
	if p == nil {
		return TrialCorpus{}, TrialCorpus{}
	}
	return p.term.Corpus(), p.fused.Corpus()
}

// Pairs asks one phrasing of both routes and pairs the findings by document.
func (p *BothRoutesProbe) Pairs(ctx context.Context, question string, limit int) ([]ReachPair, error) {
	termFindings, err := p.term.Subjects(ctx, question, limit)
	if err != nil {
		return nil, fmt.Errorf("term route: %w", err)
	}
	fusedFindings, err := p.fused.Subjects(ctx, question, limit)
	if err != nil {
		return nil, fmt.Errorf("fused route: %w", err)
	}

	bySubject := make(map[string]ReachFinding, len(fusedFindings))
	for _, f := range fusedFindings {
		bySubject[f.Subject] = f
	}
	out := make([]ReachPair, 0, len(termFindings))
	for _, t := range termFindings {
		f, ok := bySubject[t.Subject]
		if !ok {
			return nil, fmt.Errorf(
				"document %q of case %q was measured on the term route and not on the fused one: "+
					"the two tables are over different cases", t.Subject, t.Case)
		}
		out = append(out, ReachPair{Term: t, Fused: f})
	}
	return out, nil
}
