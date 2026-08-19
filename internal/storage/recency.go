package storage

import (
	"github.com/sopranoworks/shoka/internal/storage/recency"
	"github.com/sopranoworks/shoka/internal/storage/search"
)

// The hand-off: from the record to the module that decides what an order is.
//
// internal/storage/recency holds the whole of the ordering — what a document's order is
// given the instant it landed, the key that order becomes, the bounds a date range maps
// to, and what a document with no landed commit does. It is handed an instant and it
// does not go looking for one, because the record lives in the catalog and the catalog
// is this package's.
//
// This file is that hand-off, and there is one of it. Everything in this package that
// needs a document's order asks here; nothing derives an order, complements a digit, or
// knows how wide a key is.

// orderOf is one document's position in the corpus's newest-first order.
//
// The instant comes from LastCommitTimes — the record written at commit-land, read as a
// point read under the completeness marker, backfilled once per project when the marker
// is absent, and derived by a history walk if both routes fail. A path the record does
// not cover is UNLANDED, which is a position and not an error: see recency.Unlanded.
//
// It is a lookup per document, and every caller takes it that way even though the record
// answers a slice in one transaction. The callers that could batch are the walks, and a
// walk DISCOVERS its paths — the substring walk and the sweep learn a path when they
// reach it, and the posting stream is bounded by a key range rather than by a list. The
// batched form would therefore have to read the whole record set before the walk began,
// which is a population built and then mostly discarded, and it would make a narrowed
// search pay for the documents it exists to avoid reading.
func (s *FSGitStorage) orderOf(namespace, projectName, rel string) recency.Order {
	times, err := s.LastCommitTimes(namespace, projectName, []string{rel})
	if err != nil {
		s.log().Debug("recency: no landed instant for path",
			"namespace", namespace, "project", projectName, "path", rel, "err", err)
		return recency.Unlanded()
	}
	t, ok := times[rel]
	if !ok {
		return recency.Unlanded()
	}
	return recency.At(t)
}

// orderAsRecorded is orderOf without the repair: a point read of the record, and nothing
// else — no completeness check, no backfill, no git.
//
// It is for the two writers, and only for them. Neither can afford the repair and neither
// needs it:
//
//   - indexPut runs under the per-file write lock, and the key it writes is provisional
//     anyway (the commit has not landed); a full history walk there would put a
//     once-per-project repair inside a lock held by a user's write.
//   - indexOrderApply runs immediately after commitTimesApply put THIS path's record, so
//     the read it makes is a read of what was just written; a miss means that put failed,
//     which is exactly the unlanded case.
//
// It is the same record and the same bucket, so this is one hand-off with two dispositions
// toward repairing it, not two routes to the fact.
func (s *FSGitStorage) orderAsRecorded(namespace, projectName, rel string) recency.Order {
	cat := s.catalogForRead(namespace, projectName)
	if cat == nil {
		return recency.Unlanded()
	}
	times, err := cat.CommitTimes([]string{rel})
	if err != nil {
		s.log().Debug("recency: record unreadable for path",
			"namespace", namespace, "project", projectName, "path", rel, "err", err)
		return recency.Unlanded()
	}
	t, ok := times[rel]
	if !ok {
		return recency.Unlanded()
	}
	return recency.At(t)
}

// rangeOf is the field's date range as ordering keys. It is the one conversion from what
// a caller typed (search.Within, validated at the door) to what the walks compare.
func rangeOf(w search.Within) recency.Range { return recency.RangeOf(w.From(), w.To()) }
