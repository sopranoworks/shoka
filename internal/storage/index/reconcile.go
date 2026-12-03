package index

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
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

// Settle ends a reconcile: in one short transaction it brings the corpus counters to what
// the documents hold, drops the dead file_lines bucket a schema-3 store may carry, and
// records commit as the HEAD the index reflects.
//
// The counters are RECOUNTED from lex_docs and not adjusted, which is what ReplaceAll does
// for the same reason: an adjusted counter can carry a divergence forward, a recounted one
// cannot. The recount reads each document's length and nothing else, so the transaction is
// as long as the number of documents is, with no tokenising in it.
func (idx *Index) Settle(commit string, step ...func()) error {
	return idx.update("index.settle", func(tx *bolt.Tx) error {
		n, total := 0, 0
		if docs := tx.Bucket([]byte(lexDocsBucket)); docs != nil {
			if err := docs.ForEach(func(_, v []byte) error {
				dl, w := binary.Uvarint(v)
				if w <= 0 {
					dl = 0
				}
				for _, f := range step {
					f()
				}
				n++
				total += int(dl)
				return nil
			}); err != nil {
				return err
			}
		}
		if err := setLexCorpus(tx, n, total); err != nil {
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
