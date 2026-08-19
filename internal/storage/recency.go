package storage

import (
	"time"

	"github.com/sopranoworks/shoka/internal/storage/document"
	"github.com/sopranoworks/shoka/internal/storage/recency"
	"github.com/sopranoworks/shoka/internal/storage/search"
)

// THE RULE for a document's time, and the one function that is it.
//
// A document's time is resolved in two steps, and the order of them is the whole point:
//
//  1. THE DATE IN ITS NAME, when the name carries one. This is free — no read, no
//     transaction, no walk, just a field on a reference that parsed it once at
//     construction — and that is why the rule starts here rather than at the record.
//  2. THE LANDED COMMIT'S INSTANT, from the catalog's _commit_times, when and only when
//     the name cannot answer: either the name carries no date at all, or two documents
//     carry the SAME DAY and something still has to order them. A filename date has no
//     time of day, so it cannot say which of two same-day documents came first; the
//     record can, to the second.
//
// And once resolved, it is not resolved again: step 2 hands what it found to the
// reference (document.FileRef.Resolve, write-once), and every later reader takes it from
// there.
//
// # Why the rule lives HERE
//
// It needs both halves and neither package has both. The name is document's — it is
// parsed by document's own unexported parser, once, when a FileRef is built — and the
// record is this package's, in the catalog beside the file entries. document cannot read
// the record without acquiring a store, which the type's whole shape refuses; recency
// cannot read either, and must not: it is handed an instant and turns it into an order,
// and giving it a lookup would be giving the ordering a dependency on where the ordering's
// input is kept. So the rule sits in the one package that already holds the record and
// can ask document what a name says.
//
// # What it does NOT do
//
// It does not parse a name (document does, once, at construction) and it does not store
// an instant (the catalog does, once, at commit-land). It reads two facts that exist and
// says which of them answers.

// depth is how far a caller needs the rule to go, and there are exactly two answers.
//
// It is not an optimisation switch. It is the second half of §1's condition — "when the
// name cannot answer" — made explicit at the call site, because only the caller knows
// whether a day is enough for what it is about to do. A key that will be compared with
// other keys is fine with a day; a comparison that has just found two days equal is not.
type depth int

const (
	// fromTheName is step 1: the name's day when the name carries one, and step 2 only
	// when it does not. This is what a WRITE and a WALK ask for, and it is why most
	// documents in a dated corpus cost no record read at all.
	fromTheName depth = iota
	// toTheInstant is step 2 asked for outright: the name's day has already failed to
	// decide something, so the record is read. Only the tie-break asks for this, and
	// only after two days have compared equal.
	toTheInstant
)

// resolve is THE rule. Every caller calls this; no caller implements a step of it.
//
// The answer is a recency.Order — the ordering module's own value, which is what makes
// "the key" and "the tie-break" comparable by construction rather than by two functions
// agreeing. Nothing here complements a digit or knows how wide a key is.
//
// `landed` is how the record reaches the rule. It is a parameter and not a call, because
// the two dispositions toward an INCOMPLETE record are the callers' — a search may pay
// the once-per-project repair, a write under a user's lock may not — and that is the only
// thing they are allowed to differ about. The rule itself is this one body.
func (s *FSGitStorage) resolve(f *document.FileRef, d depth, landed func(rel string) (time.Time, bool)) recency.Order {
	day, named := f.Date()
	if named && d == fromTheName {
		// Step 1 answers, and it answers for free.
		return recency.AtDay(day)
	}
	// Step 2. Either the name is silent, or the caller has already found a day is not
	// enough.
	t, found, ran := f.Resolved()
	if !ran {
		// The one read, for this reference, ever. A miss is recorded as well as a
		// hit, so a document the record cannot place is not looked up again by every
		// comparison it takes part in.
		t, found = landed(f.Path())
		f.Resolve(t, found)
	}
	if found {
		return recency.At(t)
	}
	if named {
		// The record cannot answer either — the commit has not landed, or the record
		// was lost. The name is what is left, and it is a real answer: this document
		// says which day it is about.
		return recency.AtDay(day)
	}
	// Nothing names a time for this document. That is recency's unlanded case, and it
	// is a position (first, and inside no range), not a missing value.
	return recency.Unlanded()
}

// resolveIn is the rule for a search, a walk or a rebuild: the record read through
// landedAt, which repairs an incomplete record once per project.
func (s *FSGitStorage) resolveIn(namespace, projectName string, f *document.FileRef, d depth) recency.Order {
	return s.resolve(f, d, func(rel string) (time.Time, bool) {
		return s.landedAt(namespace, projectName, rel)
	})
}

// resolveAsRecorded is the rule for the two WRITERS: the same body, the same steps, the
// same answers, with the record read through landedAsRecorded — a point read and no
// repair. A document whose name carries a date never reaches the record here either,
// which is why a write to a dated document pays nothing for its key.
func (s *FSGitStorage) resolveAsRecorded(namespace, projectName, rel string) recency.Order {
	return s.resolve(document.NewFileRef(rel), fromTheName, func(p string) (time.Time, bool) {
		return s.landedAsRecorded(namespace, projectName, p)
	})
}

// compare orders two references by the rule, newest first: -1 when a is newer than b, +1
// when it is older, 0 when the rule cannot separate them.
//
// It is where §1's two steps meet: the days first, because that is free, and the instants
// only for a pair the days could not separate. It is the ONLY thing that asks for
// toTheInstant, which is what bounds how often step 2 runs (see the report's §4).
//
// 0 is the honest answer for two documents the rule cannot tell apart. It does NOT fall
// through to a path comparison here: what breaks a genuine tie is the caller's business —
// the gate wants a reproducible total order and uses the key — and a comparator that
// smuggled a name into its answer would be a third step nobody wrote down.
func (s *FSGitStorage) compare(namespace, projectName string, a, b *document.FileRef) int {
	ao, bo := s.resolveIn(namespace, projectName, a, fromTheName),
		s.resolveIn(namespace, projectName, b, fromTheName)
	if ao != bo {
		return orderCmp(ao, bo)
	}
	ai, bi := s.resolveIn(namespace, projectName, a, toTheInstant),
		s.resolveIn(namespace, projectName, b, toTheInstant)
	if ai != bi {
		return orderCmp(ai, bi)
	}
	return 0
}

// orderCmp is "newest first" over two orders. The keys descend as the instants ascend
// (recency's whole design), so the smaller key is the newer document.
func orderCmp(a, b recency.Order) int {
	if a.Key() < b.Key() {
		return -1
	}
	return 1
}

// ctRecordReads counts step 2: every time the rule reaches the record because a name
// could not answer. It is what makes "the second step runs only where the name cannot
// answer" a number rather than a claim — a dated corpus searches with this unmoved — and
// it is an ordinary counter on the store, read by tests and available to anyone who wants
// to know what a corpus's naming habits cost it.

// landedAt is the ONE read of the commit-time record for an ordering purpose: the
// hand-off from the store that keeps it to the rule that uses it.
//
// The instant comes from LastCommitTimes — a point read under the completeness marker, a
// backfill once per project when the marker is absent, and a history walk if both routes
// fail. A path the record does not cover answers ok=false, which the rule turns into the
// name's day or into unlanded.
func (s *FSGitStorage) landedAt(namespace, projectName, rel string) (time.Time, bool) {
	s.ctRecordReads.Add(1)
	// The fast path, and it is the ordinary one: a complete record answers a single
	// path in a single read transaction, with no map and no project-path resolution.
	// It is the same record and the same marker LastCommitTimes reads — one hand-off,
	// with the batched form for the callers that hold a list — and the slow route
	// below is what a record that is not known to be complete still needs.
	if cat := s.catalogForRead(namespace, projectName); cat != nil {
		if t, found, complete, err := cat.CommitTimeIfComplete(rel); err == nil && complete {
			return t, found
		}
	}
	times, err := s.LastCommitTimes(namespace, projectName, []string{rel})
	if err != nil {
		s.log().Debug("recency: no landed instant for path",
			"namespace", namespace, "project", projectName, "path", rel, "err", err)
		return time.Time{}, false
	}
	t, ok := times[rel]
	return t, ok
}

// landedAsRecorded is landedAt without the repair: a point read of the record, and
// nothing else — no completeness check, no backfill, no git.
//
// It is for the two WRITERS, and only for them. Neither can afford the repair and neither
// needs it: indexPut runs under the per-file write lock and the key it writes is
// provisional anyway, while indexOrderApply reads back what commitTimesApply put for that
// path a moment earlier, so a miss there means that put failed — which is the unlanded
// case exactly. It is the same record and the same bucket: one hand-off with two
// dispositions toward repairing it, not two routes to the fact.
func (s *FSGitStorage) landedAsRecorded(namespace, projectName, rel string) (time.Time, bool) {
	s.ctRecordReads.Add(1)
	cat := s.catalogForRead(namespace, projectName)
	if cat == nil {
		return time.Time{}, false
	}
	times, err := cat.CommitTimes([]string{rel})
	if err != nil {
		s.log().Debug("recency: record unreadable for path",
			"namespace", namespace, "project", projectName, "path", rel, "err", err)
		return time.Time{}, false
	}
	t, ok := times[rel]
	return t, ok
}

// orderOf is the rule applied to a path, for the callers that hold one rather than a
// reference: the ordering key a document's postings are written under, and the key a walk
// compares against a range's bounds.
//
// It asks at fromTheName, so a document whose name carries a date costs no record read
// here at all — which is the rule's first step being the point rather than a shortcut.
func (s *FSGitStorage) orderOf(namespace, projectName, rel string) recency.Order {
	return s.resolveIn(namespace, projectName, document.NewFileRef(rel), fromTheName)
}

// rangeOf is the field's date range as ordering keys. It is the one conversion from what
// a caller typed (search.Within, validated at the door) to what the walks compare.
func rangeOf(w search.Within) recency.Range { return recency.RangeOf(w.From(), w.To()) }
