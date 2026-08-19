package storage

import (
	"time"

	"github.com/sopranoworks/shoka/internal/storage/document"
	"github.com/sopranoworks/shoka/internal/storage/recency"
	"github.com/sopranoworks/shoka/internal/storage/search"
	"github.com/sopranoworks/shoka/pkg/doctime"
)

// THE RULE for a document's time is doctime.Of, and this is what this package does
// with it.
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
// # None of that is written here any more
//
// The three sentences above are pkg/doctime's, and this package CALLS them. The same
// rule is derived by pkg/librarian, which shows a document's date beside a hit and
// orders its recency slot by it; it used to derive it with its own copy of the parse and
// its own fallback to the commit time, kept in step with this one by a parity test that
// could only say the two agreed on the cases it listed. One rule with two callers
// replaces that, and the parity test with it.
//
// # What is left here, and why it is here and not there
//
// What differs between the two callers is not the rule — it is what they DO with the
// answer, and where the answer's second step comes from:
//
//   - the record. doctime is handed a FUNCTION, because WHERE the instant is kept and
//     what may be paid to read it are this package's business: _commit_times lives in
//     the catalog beside the file entries, and the two dispositions toward an INCOMPLETE
//     record differ by caller (a search may pay the once-per-project repair, a write
//     under a user's lock may not). That is the only thing the callers are allowed to
//     differ about, and it is why the lookup is a parameter rather than a call;
//   - the memo. The lookup this package supplies reads the reference's own write-once
//     resolved time first, so "resolved once per document" is a property of the type
//     (document.FileRef.Resolve) rather than a discipline. doctime guarantees it asks
//     at most once per derivation; the memo carries that across derivations;
//   - the answer. A day or an instant becomes a recency.Order — an ordering key — here.
//     The librarian turns the same answer into a label. Neither conversion belongs in
//     the rule, because neither is the rule.
//
// It does not parse a name (document does, once, at construction, through doctime) and
// it does not store an instant (the catalog does, once, at commit-land).

// resolve asks the rule for one reference and answers in this package's own terms.
//
// The answer is a recency.Order — the ordering module's own value, which is what makes
// "the key" and "the tie-break" comparable by construction rather than by two functions
// agreeing. Nothing here complements a digit or knows how wide a key is.
//
// The three-way answer below is not a third step: doctime has already decided WHICH
// fact places this document, and each arm is only the rendering of that fact as an
// order. An unplaced document is recency's unlanded case, which is a position — first,
// and inside no range — and not a missing value.
func (s *FSGitStorage) resolve(f *document.FileRef, d doctime.Depth, landed func(rel string) (time.Time, bool)) recency.Order {
	named, dated := f.Date()
	when := doctime.Of(named, dated, d, func() (time.Time, bool) {
		// The one read, for this reference, ever. A miss is recorded as well as a
		// hit, so a document the record cannot place is not looked up again by
		// every comparison it takes part in.
		t, found, ran := f.Resolved()
		if !ran {
			t, found = landed(f.Path())
			f.Resolve(t, found)
		}
		return t, found
	})
	if day, ok := when.Named(); ok {
		return recency.AtDay(day)
	}
	if t, ok := when.Landed(); ok {
		return recency.At(t)
	}
	return recency.Unlanded()
}

// resolveIn is the rule for a search, a walk or a rebuild: the record read through
// landedAt, which repairs an incomplete record once per project.
func (s *FSGitStorage) resolveIn(namespace, projectName string, f *document.FileRef, d doctime.Depth) recency.Order {
	return s.resolve(f, d, func(rel string) (time.Time, bool) {
		return s.landedAt(namespace, projectName, rel)
	})
}

// resolveAsRecorded is the rule for the two WRITERS: the same body, the same steps, the
// same answers, with the record read through landedAsRecorded — a point read and no
// repair. A document whose name carries a date never reaches the record here either,
// which is why a write to a dated document pays nothing for its key.
func (s *FSGitStorage) resolveAsRecorded(namespace, projectName, rel string) recency.Order {
	return s.resolve(document.NewFileRef(rel), doctime.FromTheName, func(p string) (time.Time, bool) {
		return s.landedAsRecorded(namespace, projectName, p)
	})
}

// compare orders two references by the rule, newest first: -1 when a is newer than b, +1
// when it is older, 0 when the rule cannot separate them.
//
// It is where §1's two steps meet: the days first, because that is free, and the instants
// only for a pair the days could not separate. It is the ONLY thing that asks for
// doctime.ToTheInstant, which is what bounds how often step 2 runs (see the report's §4).
//
// 0 is the honest answer for two documents the rule cannot tell apart. It does NOT fall
// through to a path comparison here: what breaks a genuine tie is the caller's business —
// the gate wants a reproducible total order and uses the key — and a comparator that
// smuggled a name into its answer would be a third step nobody wrote down.
func (s *FSGitStorage) compare(namespace, projectName string, a, b *document.FileRef) int {
	ao, bo := s.resolveIn(namespace, projectName, a, doctime.FromTheName),
		s.resolveIn(namespace, projectName, b, doctime.FromTheName)
	if ao != bo {
		return orderCmp(ao, bo)
	}
	ai, bi := s.resolveIn(namespace, projectName, a, doctime.ToTheInstant),
		s.resolveIn(namespace, projectName, b, doctime.ToTheInstant)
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
// It asks at doctime.FromTheName, so a document whose name carries a date costs no read
// here at all — which is the rule's first step being the point rather than a shortcut.
func (s *FSGitStorage) orderOf(namespace, projectName, rel string) recency.Order {
	return s.resolveIn(namespace, projectName, document.NewFileRef(rel), doctime.FromTheName)
}

// rangeOf is the field's date range as ordering keys. It is the one conversion from what
// a caller typed (search.Within, validated at the door) to what the walks compare.
func rangeOf(w search.Within) recency.Range { return recency.RangeOf(w.From(), w.To()) }
