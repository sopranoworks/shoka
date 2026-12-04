package index

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"

	bolt "go.etcd.io/bbolt"
)

// What a document has in the index, in the three places it is kept, read without decoding
// the parts that are large (the bigram set, the term set).
type Stored struct {
	Etag   string
	Order  string // the ordering key its postings sit under
	HasLex bool   // it has a lex_docs entry
}

// Inventory reads, in one read transaction, what every document in the index is recorded
// as: its content etag, and the ordering key and presence of its statistics. It is the
// repair sweep's question "which documents differ from the working tree", asked once and
// answered without a write lock and without decoding a single bigram set or term list.
func (idx *Index) Inventory() (map[string]Stored, error) {
	out := map[string]Stored{}
	err := idx.db.View(func(tx *bolt.Tx) error {
		if b := tx.Bucket([]byte(filesBucket)); b != nil {
			if err := b.ForEach(func(k, v []byte) error {
				var head struct {
					Etag string `json:"etag"`
				}
				if err := json.Unmarshal(v, &head); err != nil {
					// An unreadable record is a record that differs: the sweep rewrites it.
					out[string(k)] = Stored{}
					return nil
				}
				out[string(k)] = Stored{Etag: head.Etag}
				return nil
			}); err != nil {
				return err
			}
		}
		docs := tx.Bucket([]byte(lexDocsBucket))
		if docs == nil {
			return nil
		}
		return docs.ForEach(func(k, v []byte) error {
			st := out[string(k)]
			st.HasLex = true
			if _, n := binary.Uvarint(v); n > 0 && len(v) >= n+idx.orderLen {
				st.Order = string(v[n : n+idx.orderLen])
			}
			out[string(k)] = st
			return nil
		})
	})
	return out, err
}

// recountPerTurn is how many documents a recount reads in one turn at the index: what a write
// can wait behind.
const recountPerTurn = 256

// recount is a count of the corpus in progress: what the documents up to cursor hold. A write
// to one of those moves it by what it moved; a write beyond it is read when the count gets
// there.
type recount struct {
	cursor   []byte // the last path counted; nil before the first
	n, total int
}

// countChange is what one write did to the corpus counters, and at which path.
type countChange struct {
	path     []byte
	n, total int
}

// changed tells the recounts under way what a committed write did. The caller has the turn.
func (idx *Index) changed(c countChange) {
	if c.path == nil {
		return
	}
	for r := range idx.recounts {
		if r.cursor != nil && bytes.Compare(c.path, r.cursor) <= 0 {
			r.n += c.n
			r.total += c.total
		}
	}
}

// next reads the lengths of up to recountPerTurn documents after the cursor into the count,
// and says how many it read and whether any are left.
func (r *recount) next(tx *bolt.Tx) (read int, more bool) {
	docs := tx.Bucket([]byte(lexDocsBucket))
	if docs == nil {
		return 0, false
	}
	cur := docs.Cursor()
	k, v := cur.First()
	if r.cursor != nil {
		if k, v = cur.Seek(r.cursor); k != nil && bytes.Equal(k, r.cursor) {
			k, v = cur.Next()
		}
	}
	for ; k != nil && read < recountPerTurn; k, v = cur.Next() {
		dl, w := binary.Uvarint(v)
		if w <= 0 {
			dl = 0
		}
		r.n++
		r.total += int(dl)
		r.cursor = append(r.cursor[:0], k...)
		read++
	}
	return read, k != nil
}

// errMoreToCount abandons the closing transaction of a recount that found more than one
// turn's worth still to read.
var errMoreToCount = errors.New("index: documents left to count")

// Settle ends a reconcile: it brings the corpus counters to what the documents hold, drops
// the dead file_lines bucket a schema-3 store may carry, and records commit as the HEAD the
// index reflects.
//
// The counters are RECOUNTED from lex_docs and not adjusted, which is what ReplaceAll does
// for the same reason: an adjusted counter can carry a divergence forward, a recounted one
// cannot. The recount reads each document's length and nothing else, recountPerTurn of them
// to a turn at the index, and writes run between the turns; the count is told what they did
// to the part it has read. Until the closing transaction, which reads what is left and writes
// the result, a reader sees the counters as the writes keep them: what it saw before the
// recount began, moved by every write since. step is called once for each document counted,
// between turns.
//
// waits: own, the one project's index writer.
func (idx *Index) Settle(commit string, step ...func()) error {
	r := &recount{}
	release, err := idx.take("index.settle")
	if err != nil {
		return err
	}
	if idx.recounts == nil {
		idx.recounts = map[*recount]bool{}
	}
	idx.recounts[r] = true
	release()
	defer func() {
		// Taken without the owner's bound: the count must not stay registered.
		g := &idx.gate
		g.turn <- struct{}{}
		delete(idx.recounts, r)
		<-g.turn
	}()
	for more := true; more; {
		var read int
		release, err := idx.take("index.settle.count")
		if err != nil {
			return err
		}
		err = idx.db.View(func(tx *bolt.Tx) error {
			read, more = r.next(tx)
			return nil
		})
		release()
		if err != nil {
			return err
		}
		for range read {
			for _, f := range step {
				f()
			}
		}
	}
	for {
		err := idx.update("index.settle", func(tx *bolt.Tx) error {
			// Counted into a copy: this transaction may be abandoned.
			last := recount{cursor: append([]byte(nil), r.cursor...), n: r.n, total: r.total}
			if _, more := last.next(tx); more {
				return errMoreToCount
			}
			if err := setLexCorpus(tx, last.n, last.total); err != nil {
				return err
			}
			if tx.Bucket([]byte(deadLinesBucket)) != nil {
				if err := tx.DeleteBucket([]byte(deadLinesBucket)); err != nil {
					return err
				}
			}
			meta, err := tx.CreateBucketIfNotExists([]byte(metaBucket))
			if err != nil {
				return fmt.Errorf("index: settle: %w", err)
			}
			return meta.Put([]byte(MetaLastIndexedCommit), []byte(commit))
		})
		if !errors.Is(err, errMoreToCount) {
			return err
		}
		release, err := idx.take("index.settle.count")
		if err != nil {
			return err
		}
		err = idx.db.View(func(tx *bolt.Tx) error {
			r.next(tx)
			return nil
		})
		release()
		if err != nil {
			return err
		}
	}
}

// Fingerprint is a digest of everything the index holds, bucket by bucket and key by key,
// in key order, leaving out only the store's creation time. Two indexes with the same
// fingerprint answer every question the same way and hold the same bytes under every key;
// what it does not see is the layout of bbolt's pages, which is a function of the order
// the keys were inserted in and which no reader can observe. It is how the repair is
// pinned to ReplaceAll's output.
func (idx *Index) Fingerprint() (string, error) {
	h := sha256.New()
	err := idx.db.View(func(tx *bolt.Tx) error {
		return tx.ForEach(func(name []byte, b *bolt.Bucket) error {
			fmt.Fprintf(h, "bucket %d %s\n", len(name), name)
			return b.ForEach(func(k, v []byte) error {
				if string(name) == metaBucket && string(k) == MetaCreatedAt {
					return nil
				}
				fmt.Fprintf(h, "%d %d ", len(k), len(v))
				h.Write(k)
				h.Write(v)
				return nil
			})
		})
	})
	if err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
