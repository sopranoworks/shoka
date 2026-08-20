package libbench

// Supplying a generated corpus's times to the librarian (2026-08-09).
//
// A document's time reaches the librarian through exactly ONE method. The corpus adapter's
// populateModified calls Store.LastCommitTimes and copies the result into Hit.Modified;
// Corpus.List discards the mod times it is handed and librarian.Entry has no time field at
// all. Downstream, only two places read it: DateLabel, where the commit time is the
// FALLBACK for a filename that carries no date, and HitLater, where it is the SAME-DAY
// TIE-BREAK that the recency slot and TruncatePreservingRecency both order through.
//
// So the whole of "make the generator's chosen times what the librarian sees" is: answer
// that one method from the table, and pass everything else through untouched.
//
// WHY NOT REPLACE THE STORE. librariansrc.Corpus reaches the search machinery through
// HybridSearcher — SearchFilesHybrid, and behind it the whole path: the substring walk,
// BM25, the chunk index, the fusion and the answer. A store without git would have to reimplement all of it, and a
// reimplementation is by definition a change in what the librarian sees. The git write loop
// is also 2.7s of a 675s build, so removing it is not a performance argument. The defect
// was never that git is slow; it is that a thousand commits in 2.7 seconds land inside the
// same few seconds, so nearly every pair is simultaneous and HitLater's tie-break — the one
// thing the commit time is for — has nothing left to break.

import (
	"time"

	"github.com/sopranoworks/shoka/internal/librariansrc"
	"github.com/sopranoworks/shoka/internal/storage"
)

// TimedStore is a librariansrc.Store that answers LastCommitTimes from a table and delegates
// everything else. Embedding the interface is deliberate: any method this file does not
// name is the real store's, so a future addition to Store cannot be silently faked here.
type TimedStore struct {
	librariansrc.Store
	times map[string]time.Time
}

// NewTimedStore wraps a store so that the given paths report the given times.
func NewTimedStore(inner librariansrc.Store, times map[string]time.Time) *TimedStore {
	return &TimedStore{Store: inner, times: times}
}

// LastCommitTimes answers from the table. A path the table does not know falls through to
// the real store rather than being reported as the zero time — an unknown path is not a
// document dated the beginning of the epoch, and DateLabel would read the zero value as
// "unknown" while HitLater would read it as "older than everything".
func (t *TimedStore) LastCommitTimes(namespace, projectName string, paths []string) (map[string]time.Time, error) {
	out := make(map[string]time.Time, len(paths))
	var unknown []string
	for _, p := range paths {
		if when, ok := t.times[p]; ok {
			out[p] = when
			continue
		}
		unknown = append(unknown, p)
	}
	if len(unknown) == 0 {
		return out, nil
	}
	rest, err := t.Store.LastCommitTimes(namespace, projectName, unknown)
	if err != nil {
		return out, err
	}
	for p, when := range rest {
		out[p] = when
	}
	return out, nil
}

// Compile-time proof that a *TimedStore still satisfies everything the adapter needs, and
// that *FSGitStorage is what it wraps in practice.
var (
	_ librariansrc.Store = (*TimedStore)(nil)
	_ librariansrc.Store = (*storage.FSGitStorage)(nil)
)
