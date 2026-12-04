// Package boltsweep does work over many records of a bbolt bucket without holding the
// database's one writer, or a read transaction, over all of them. A record is looked at after
// the transaction that read it has ended (an open read transaction holds up a write that has to
// grow the file); what is written is written a record at a time, or, where the records found
// must change together, in one transaction that visits those and no others.
package boltsweep

import (
	"bytes"
	"sync"

	bolt "go.etcd.io/bbolt"
)

// Each acts on every record of a bucket that matches, each in a write transaction of its own, so
// what else wants the writer waits for one record. act is given the record as it is then, and
// says whether it changed it. Records that come to match while this runs are found by looking
// again; none is acted on twice. On an error, the count is of what had been done, and has been.
func Each(db *bolt.DB, bucket string, matches func(k, v []byte) (bool, error),
	act func(tx *bolt.Tx, k, v []byte) (bool, error)) (int, error) {
	changed := 0
	seen := map[string]bool{}
	for {
		found, err := Find(db, bucket, func(k, v []byte) (bool, error) {
			if seen[string(k)] {
				return false, nil
			}
			return matches(k, v)
		})
		if err != nil || len(found) == 0 {
			return changed, err
		}
		for _, k := range found {
			seen[k] = true
			did := false
			if err := db.Update(func(tx *bolt.Tx) error {
				v := tx.Bucket([]byte(bucket)).Get([]byte(k))
				if v == nil {
					return nil
				}
				var err error
				did, err = act(tx, []byte(k), v)
				return err
			}); err != nil {
				return changed, err
			}
			if did {
				changed++
			}
		}
	}
}

// Find is the keys of a bucket's records that match. Each record is read in a transaction of
// its own and judged after it. A record made while this runs may or may not be seen.
func Find(db *bolt.DB, bucket string, matches func(k, v []byte) (bool, error)) ([]string, error) {
	var found []string
	var k, v []byte
	for first := true; ; first = false {
		more := false
		if err := db.View(func(tx *bolt.Tx) error {
			b := tx.Bucket([]byte(bucket))
			if b == nil {
				return nil
			}
			c := b.Cursor()
			var nk, nv []byte
			if first {
				nk, nv = c.First()
			} else if nk, nv = c.Seek(k); bytes.Equal(nk, k) {
				nk, nv = c.Next()
			}
			if nk != nil {
				k, v, more = bytes.Clone(nk), bytes.Clone(nv), true
			}
			return nil
		}); err != nil || !more {
			return found, err
		}
		ok, err := matches(k, v)
		if err != nil {
			return found, err
		}
		if ok {
			found = append(found, string(k))
		}
	}
}

// Arrivals tells whoever is watching which records may be being made. With it, a look made
// without the writer and a change made with it miss nothing between them. Whoever makes a record
// says so before the transaction that makes it and says it is over after: a record that the look
// could not see was either being made when the watch began or was begun since, and the watch has
// it either way.
type Arrivals struct {
	// lock-scope: store, memory
	mu       sync.Mutex
	making   map[string]int
	watching map[*Watch]bool
}

// Watch is one watcher's notes.
type Watch struct {
	of   *Arrivals
	keys []string
}

// Watch begins watching. End it when done.
func (a *Arrivals) Watch() *Watch {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.watching == nil {
		a.watching = map[*Watch]bool{}
	}
	w := &Watch{of: a}
	for key := range a.making {
		w.keys = append(w.keys, key)
	}
	a.watching[w] = true
	return w
}

// Making says that a record is about to be made. Call it before the transaction that makes it,
// and what it returns once that has ended.
func (a *Arrivals) Making(key string) (over func()) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.making == nil {
		a.making = map[string]int{}
	}
	a.making[key]++
	for w := range a.watching {
		w.keys = append(w.keys, key)
	}
	return func() {
		a.mu.Lock()
		defer a.mu.Unlock()
		if a.making[key]--; a.making[key] == 0 {
			delete(a.making, key)
		}
	}
}

// With is found, and what may have been made since the watch began.
func (w *Watch) With(found []string) []string {
	w.of.mu.Lock()
	defer w.of.mu.Unlock()
	return append(append([]string(nil), found...), w.keys...)
}

// End stops watching.
func (w *Watch) End() {
	w.of.mu.Lock()
	defer w.of.mu.Unlock()
	delete(w.of.watching, w)
}
