package index

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"iter"
	"strconv"

	bolt "go.etcd.io/bbolt"

	"github.com/sopranoworks/shoka/pkg/document"
)

// BM25's statistics, maintained here rather than recomputed by a walk of every file on
// every search.
//
// # What is stored, and why in this shape
//
// Two buckets beside the forward map, written in the SAME transaction as the file
// record, plus two counters in _meta:
//
//	lex_postings   term \x00 order path  ->  uvarint(count) uvarint(at) uvarint(dl)
//	lex_docs       path                  ->  uvarint(dl) order + terms joined by \x00
//	_meta          lex_n, lex_total_dl
//
// # The order in the key
//
// `order` is a fixed-width ORDERING KEY, and it is what makes a term's documents arrive
// NEWEST FIRST. bbolt is a B+tree and a cursor walks a key range ascending, so the order a
// retrieval sees is the order the key imposes; before this it was the path, and a document
// was kept because of its name.
//
// The key is derived by whoever writes the record (storage/recency) and is opaque here:
// this package neither parses an instant nor knows what makes one document newer than
// another, and it does not even declare how WIDE such a key is — the width arrives with
// the handle (Index.orderLen). It is fixed-width so that the path begins at a known
// offset, and it is carried in lex_docs as well so a DELETE can reconstruct the keys of
// the terms that left a document without re-deriving anything.
//
// # Document frequency is not stored
//
// bbolt is a B+tree, so every document containing a term is one contiguous key range
// under the prefix "term\x00", and df is the number of keys in it — which the search
// counts while scanning that range for the term frequencies it needs anyway. A number
// derived from the postings cannot drift from the postings, which removes the whole
// corpus-wide-counter hazard: there is no single-file write that has to move a statistic
// every other document is scored by.
//
// What a write must still get right is deleting the posting of a term that LEFT the
// document. Left behind, it inflates that term's df and keeps the document scoring for a
// word it no longer contains. That is why lex_docs exists: it holds the document's
// previous term set, so a rewrite knows exactly which postings to remove. One point
// lookup and one split of a few kilobytes, inside the transaction the write was already
// opening — and specifically NOT a decode of IndexRecord, which would mean unmarshalling
// the whole Bigrams array to reach a field beside it.
//
// # Why dl rides in every posting
//
// So one range scan per query term answers everything BM25 asks about that (term,
// document) pair, with no second lookup per candidate. It costs nothing to maintain:
// every posting of a document is rewritten when the document is written, so the field
// comes along with the count that had to change anyway.
//
// # n and total length, not the average
//
// avgdl is total_dl/n computed at read time. Keeping the two integers and dividing once
// means the average cannot accumulate float error across a million writes, and it is the
// same division buildLexicalStats does over the same sums — which is what makes the
// stored and the walked score bit-identical rather than merely close.

// Bucket and meta key names for the lexical statistics.
const (
	lexPostingsBucket = "lex_postings"
	lexDocsBucket     = "lex_docs"

	// MetaLexN is the number of documents with lexical statistics.
	MetaLexN = "lex_n"
	// MetaLexTotalDL is the sum of every document's length, in the units
	// storage.lexicalLength counts. avgdl is this over MetaLexN.
	MetaLexTotalDL = "lex_total_dl"
)

// lexSep separates a term from a path in a posting key and one term from the next in a
// lex_docs value. A term is a run of letters and digits or a bigram of a non-delimiting
// script (see storage.lexicalScan) and a within-project path is a filesystem path;
// neither can contain a NUL.
const lexSep = 0x00

// LexTerm is one term's statistics within one document: how often it occurs, and the
// 0-based LINE on which it FIRST occurs. First and not best — see storage.termStat.
//
// A line and not a byte offset, and settled here rather than per search: a candidate's
// position is a line on every surface that reports one, and the write-side scan that
// counts the terms is already walking the document, so the line is one increment on a
// pass that happens once when the document lands. A byte offset recorded here would
// have to become a line somewhere, and the only somewhere is a search.
type LexTerm struct {
	Term  string
	Count int
	Line  int
}

// LexDoc is everything the statistics need to know about one document. It is derived by
// the caller (storage.lexicalDoc), because the tokenizer is storage's and there must go
// on being exactly one of it.
type LexDoc struct {
	// DL is the document's length for BM25's length normalisation.
	DL int
	// Order is the document's ordering key, the handle's width in bytes, which decides
	// where its postings sit in each of its terms' key ranges. It is the caller's to
	// derive; this package only places it.
	Order string
	// Terms is the document's distinct terms with their counts and first lines, in
	// any order.
	Terms []LexTerm
}

// LexPosting is one document's statistics for one term, as a search reads them back.
type LexPosting struct {
	Path string
	// Order is the ordering key the posting was found under, handed back as it was
	// read. A caller that wants the SAME document's postings for the query's other
	// terms needs it, and taking it from the key that was just walked is one fewer
	// derivation than asking the caller to reproduce it.
	Order string
	Count int
	Line  int
	DL    int
}

// ErrOrderKey is an ordering key that is not the handle's width on a document that has
// terms to place. A document with no terms writes no posting and needs no key.
//
// The width is not a constant of this package: a writer supplies exactly the number of
// bytes it opened the index with, and anything else is refused rather than silently
// padded, because a short key would put the path at the wrong offset for every reader.
var ErrOrderKey = errors.New("index: a posting's ordering key must be the width the index was opened with")

// OrderKeyLen is the width this handle was opened with — the number of bytes a caller
// must supply as a posting's ordering key. It is READ from the handle rather than
// declared here; see Index.orderLen.
func (idx *Index) OrderKeyLen() int { return idx.orderLen }

// LexCorpus is the corpus-wide half: the document count and the total length. A search
// needs both, and needs them exactly once.
type LexCorpus struct {
	N       int
	TotalDL int
}

// LexCorpus returns the corpus-wide statistics. A zero N means no document has been
// indexed — which the caller treats as "no statistics", not as "an empty corpus", and
// answers with the walk.
func (idx *Index) LexCorpus() (LexCorpus, error) {
	var c LexCorpus
	err := idx.db.View(func(tx *bolt.Tx) error {
		b := tx.Bucket([]byte(metaBucket))
		if b == nil {
			return nil
		}
		c.N = metaInt(b, MetaLexN)
		c.TotalDL = metaInt(b, MetaLexTotalDL)
		return nil
	})
	return c, err
}

// LexDF counts each term's documents: the number of keys in that term's range, and
// nothing else.
//
// It walks KEYS. No posting value is decoded, no LexPosting is built and no slice grows
// with the corpus — which is what lets `df` be a fact derived from the postings (so it
// cannot drift from them) without the retrieval materialising the population it is about
// to bound. A term present in every document costs a walk of n keys in one B+tree range;
// a selective one costs a handful.
func (idx *Index) LexDF(terms []string) (map[string]int, error) {
	out := make(map[string]int, len(terms))
	err := idx.db.View(func(tx *bolt.Tx) error {
		b := tx.Bucket([]byte(lexPostingsBucket))
		if b == nil {
			return nil
		}
		cur := b.Cursor()
		for _, t := range terms {
			if t == "" {
				continue
			}
			if _, done := out[t]; done {
				continue
			}
			n := 0
			prefix := append([]byte(t), lexSep)
			for k, _ := cur.Seek(prefix); k != nil && bytes.HasPrefix(k, prefix); k, _ = cur.Next() {
				n++
			}
			out[t] = n
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// LexStream yields the documents containing one term, NEWEST FIRST, decoding each
// document as it is yielded and not before.
//
// # Read, release, then yield
//
// The term's range is copied out in one read transaction, which has ended before the first
// document is yielded: no transaction is open while the consumer scores. An open one holds
// bbolt's mapping, so a write that has to grow the file would wait for the whole search. The
// copy is of the keys and values as they lie, one range at one moment, and nothing of it is
// decoded until it is pulled.
//
// # The rest of the query comes with it, and only when it is asked for
//
// Each posting is yielded with a function that returns that document's postings for
// `alsoFor` — the query's other terms — read when it is called, in a transaction of its own
// (LexPostingsAt, which finds a document that a commit has re-keyed since the walk).
//
// That it is a FUNCTION rather than a value is what keeps it from costing anything for a
// document the consumer does not want. A term walk offers documents another of the
// query's terms has already offered, and the consumer skips those before scoring them; a
// row that arrived with its postings already built would have built them for every one of
// those skips.
//
// # It knows nothing of how many are wanted
//
// There is no limit parameter and there is no truncation. It yields; a consumer that has
// what it needs stops ranging and the loop returns. What is decoded is therefore exactly
// what was pulled.
//
// # The order is the key's
//
// Ascending key order within the term's range, which is ascending ordering-key order,
// which is newest first — see the package doc. Nothing sorts here and nothing compares a
// date; the order is a property of how the record was written.
//
// # lo and hi bound the WALK
//
// They are ordering keys, the handle's width each, or empty for an open end, and they
// bound the cursor: the seek starts at lo and the loop ends at the first key past hi. A
// posting outside them is never reached, never decoded and never handed to anyone —
// which is what makes a narrowed search cheaper rather than merely smaller.
//
// They are OPAQUE here, exactly as a written key is. This package does not know that
// they came from a date, that a smaller key is a newer document, or that a range of them
// is a range of anything: the caller derives them from the same rule it derives a written
// key from (storage/recency), and there is one such rule.
//
// A term with no postings yields nothing, which is df = 0 and is what TermCoverage
// reports as "occurs nowhere in the corpus". A read error yields nothing too: a term
// retrieval degrades recall, it must never fail a search.
func (idx *Index) LexStream(term string, alsoFor []string, lo, hi string) iter.Seq2[LexPosting, func() map[string]LexPosting] {
	return func(yield func(LexPosting, func() map[string]LexPosting) bool) {
		if term == "" {
			return
		}
		width := idx.orderLen
		prefix := append([]byte(term), lexSep)
		seek := prefix
		if len(lo) == width {
			seek = append(append([]byte{}, prefix...), lo...)
		}
		type raw struct{ rest, value []byte }
		var found []raw
		_ = idx.db.View(func(tx *bolt.Tx) error {
			b := tx.Bucket([]byte(lexPostingsBucket))
			if b == nil {
				return nil
			}
			cur := b.Cursor()
			for k, v := cur.Seek(seek); k != nil && bytes.HasPrefix(k, prefix); k, v = cur.Next() {
				rest := k[len(prefix):]
				if len(rest) < width {
					continue // not a key this build wrote
				}
				if len(hi) == width && string(rest[:width]) > hi {
					// Past the end of the range. The keys ascend, so there is nothing
					// after this one that is inside it.
					return nil
				}
				found = append(found, raw{bytes.Clone(rest), bytes.Clone(v)})
			}
			return nil
		})
		for _, f := range found {
			count, line, dl, ok := decodePosting(f.value)
			if !ok {
				continue // an undecodable posting is skipped, not fatal
			}
			order, path := string(f.rest[:width]), string(f.rest[width:])
			p := LexPosting{Path: path, Order: order, Count: count, Line: line, DL: dl}
			if !yield(p, func() map[string]LexPosting {
				out := map[string]LexPosting{term: p}
				var others []string
				for _, t := range alsoFor {
					if t != term {
						others = append(others, t)
					}
				}
				for t, found := range idx.LexPostingsAt(others, order, path) {
					out[t] = found
				}
				return out
			}) {
				return
			}
		}
	}
}

// readPostings fills in one document's postings for `terms`, by point lookup inside the
// caller's already-open transaction. It is the shared body of the walk's per-document read
// and the standalone one (LexPostingsAt).
func readPostings(b *bolt.Bucket, terms []string, order, path string, out map[string]LexPosting) {
	for _, term := range terms {
		if term == "" {
			continue
		}
		if _, done := out[term]; done {
			continue
		}
		v := b.Get(postingKey(term, order, path))
		if v == nil {
			continue
		}
		count, line, dl, ok := decodePosting(v)
		if !ok {
			continue
		}
		out[term] = LexPosting{Path: path, Order: order, Count: count, Line: line, DL: dl}
	}
}

// LexPostingsAt is ONE DOCUMENT's postings for a set of terms, by point lookup.
//
// It is what scoring a document the stream yielded needs: BM25 asks for every query
// term's frequency in that document, and the stream is a walk of one term's range. The
// terms are asked for TOGETHER, in one read transaction, because the alternative — a
// lookup call per term — opens a transaction per term per document, and the number of
// documents scored follows a term's document frequency rather than the seats.
//
// # The ordering key is a HINT, not an address
//
// It is the caller's, for the same reason it is the caller's at write time: this package
// places it and does not derive it. But it can be STALE, and that is new. The key used to
// be a function of the path, so a key read while walking a term's range could not stop
// being that document's key; it is now written twice — at the write API and again when
// the document's commit lands — so a commit landing between the walk and this lookup
// moves it.
//
// A lookup that answered "no postings" there would make a search DROP a document it had
// just retrieved, and drop it silently: the caller gets a shorter answer, not an error.
// So when the hint finds nothing, the document's current key is read from lex_docs — in
// the SAME read transaction, so what is retried against is the same snapshot — and the
// lookup is made again. An empty hint means "find it", which is what a caller with a
// document in hand and no walk behind it passes.
//
// A document with no statistics at all answers nothing, at any key.
func (idx *Index) LexPostingsAt(terms []string, order, path string) map[string]LexPosting {
	if len(terms) == 0 || path == "" {
		return nil
	}
	out := make(map[string]LexPosting, len(terms))
	_ = idx.db.View(func(tx *bolt.Tx) error {
		b := tx.Bucket([]byte(lexPostingsBucket))
		if b == nil {
			return nil
		}
		if len(order) == idx.orderLen {
			readPostings(b, terms, order, path, out)
			if len(out) > 0 {
				return nil
			}
		}
		docs := tx.Bucket([]byte(lexDocsBucket))
		if docs == nil {
			return nil
		}
		_, current, _, had := decodeLexDoc(idx.orderLen, docs.Get([]byte(document.NormalizePath(path))))
		if !had || current == order || len(current) != idx.orderLen {
			return nil
		}
		readPostings(b, terms, current, path, out)
		return nil
	})
	if len(out) == 0 {
		return nil
	}
	return out
}

// putLex writes one document's statistics, inside the caller's transaction.
//
// The order matters: the postings of terms that LEFT are deleted before the survivors are
// rewritten, so a term whose count merely changed is never briefly absent, and a term
// that is gone is gone.
func putLex(tx *bolt.Tx, orderLen int, np string, lex LexDoc, change *countChange) error {
	post, err := tx.CreateBucketIfNotExists([]byte(lexPostingsBucket))
	if err != nil {
		return err
	}
	docs, err := tx.CreateBucketIfNotExists([]byte(lexDocsBucket))
	if err != nil {
		return err
	}
	// A document with no terms writes no posting, so it needs no place in any term's
	// range and is not required to name one. Anything else is refused rather than
	// silently padded: a short key would put the path at the wrong offset in every key
	// it was written into.
	if len(lex.Terms) > 0 && len(lex.Order) != orderLen {
		return fmt.Errorf("%w: %q has %d, want %d", ErrOrderKey, np, len(lex.Order), orderLen)
	}
	key := []byte(np)
	oldDL, oldOrder, oldTerms, had := decodeLexDoc(orderLen, docs.Get(key))

	fresh := make(map[string]struct{}, len(lex.Terms))
	for _, t := range lex.Terms {
		fresh[t.Term] = struct{}{}
	}
	// The OLD ordering key, not the new one: a document whose date changed moved every
	// one of its postings, and the keys to delete are the ones that were written.
	for _, t := range oldTerms {
		if _, still := fresh[t]; still && lex.Order == oldOrder {
			continue
		}
		if derr := post.Delete(postingKey(t, oldOrder, np)); derr != nil {
			return derr
		}
	}
	for _, t := range lex.Terms {
		if perr := post.Put(postingKey(t.Term, lex.Order, np), encodePosting(t.Count, t.Line, lex.DL)); perr != nil {
			return perr
		}
	}
	if derr := docs.Put(key, encodeLexDoc(lex)); derr != nil {
		return derr
	}
	dn := 1
	if had {
		dn = 0
	}
	*change = countChange{path: key, n: dn, total: lex.DL - oldDL}
	return bumpLexCorpus(tx, dn, lex.DL-oldDL)
}

// LexSetOrder moves one document's postings to a new ordering key, keeping every stored
// value exactly as it was.
//
// # Why a document's postings move at all
//
// The ordering key rides in the posting KEY, so it is fixed when the postings are
// written — and the postings are written at the write API, before the commit that gives
// the document its instant has landed. This is what the commit-land funnel calls once the
// record exists (storage.indexOrderApply), and it is the second of the two writes that
// §3 of the directive asks to be stated: the first wrote the record's value as it stood,
// this writes the record's new value.
//
// # It moves keys and nothing else
//
// The counts, the lines and the length are read from the old keys and put back under the
// new ones unchanged. Nothing is recomputed, no document is read, and the corpus counters
// do not move — the document is the same document in the same place in the corpus; only
// its position in each of its terms' ranges changed.
//
// An order equal to the stored one is a no-op, which is what an identical rewrite gets:
// no commit landed, so the record did not move, so no posting does either. A document
// with no statistics is not an error — the write hook is best-effort and may have left
// nothing to move.
func (idx *Index) LexSetOrder(p, order string) error {
	np := document.NormalizePath(p)
	if np == "" {
		return nil
	}
	if len(order) != idx.orderLen {
		return fmt.Errorf("%w: %q has %d, want %d", ErrOrderKey, np, len(order), idx.orderLen)
	}
	return idx.update("index.lex_set_order", func(tx *bolt.Tx) error {
		docs := tx.Bucket([]byte(lexDocsBucket))
		if docs == nil {
			return nil
		}
		key := []byte(np)
		dl, oldOrder, terms, had := decodeLexDoc(idx.orderLen, docs.Get(key))
		if !had || oldOrder == order {
			return nil
		}
		post := tx.Bucket([]byte(lexPostingsBucket))
		if post != nil {
			for _, t := range terms {
				from := postingKey(t, oldOrder, np)
				v := post.Get(from)
				if v == nil {
					continue
				}
				// Copied out of the page before the delete: bbolt hands back a view
				// into the transaction's memory, and it must not be read after the
				// key it belongs to is gone.
				val := append([]byte(nil), v...)
				if derr := post.Delete(from); derr != nil {
					return derr
				}
				if perr := post.Put(postingKey(t, order, np), val); perr != nil {
					return perr
				}
			}
		}
		lex := LexDoc{DL: dl, Order: order, Terms: make([]LexTerm, 0, len(terms))}
		for _, t := range terms {
			lex.Terms = append(lex.Terms, LexTerm{Term: t})
		}
		return docs.Put(key, encodeLexDoc(lex))
	})
}

// LexOrderOf is the ordering key a document's postings are stored under, and whether it
// has statistics at all.
//
// It exists for the one caller that has a document in hand and no posting to read the key
// off: the ANSWER asking a source for a row's `lexical` score, which needs the key to
// point-look-up that document's postings. The retrieval never calls it — a streamed
// posting hands its own key back (LexPosting.Order).
func (idx *Index) LexOrderOf(p string) (string, bool) {
	np := document.NormalizePath(p)
	if np == "" {
		return "", false
	}
	var (
		order string
		had   bool
	)
	_ = idx.db.View(func(tx *bolt.Tx) error {
		b := tx.Bucket([]byte(lexDocsBucket))
		if b == nil {
			return nil
		}
		_, order, _, had = decodeLexDoc(idx.orderLen, b.Get([]byte(np)))
		return nil
	})
	return order, had
}

// deleteLex removes one document's statistics, inside the caller's transaction. Absent is
// not an error: the delete path is idempotent, and so is this.
func deleteLex(tx *bolt.Tx, orderLen int, np string, change *countChange) error {
	docs := tx.Bucket([]byte(lexDocsBucket))
	if docs == nil {
		return nil
	}
	key := []byte(np)
	dl, order, terms, had := decodeLexDoc(orderLen, docs.Get(key))
	if !had {
		return nil
	}
	if post := tx.Bucket([]byte(lexPostingsBucket)); post != nil {
		for _, t := range terms {
			if perr := post.Delete(postingKey(t, order, np)); perr != nil {
				return perr
			}
		}
	}
	if derr := docs.Delete(key); derr != nil {
		return derr
	}
	*change = countChange{path: key, n: -1, total: -dl}
	return bumpLexCorpus(tx, -1, -dl)
}

// replaceAllLex rebuilds both lexical buckets and the counters from scratch, inside the
// caller's transaction — the wholesale repair, on the same all-or-nothing terms as the
// forward map it accompanies. Dropping the buckets is what makes a stale posting
// impossible to survive a rebuild.
func replaceAllLex(tx *bolt.Tx, orderLen int, lex map[string]LexDoc) error {
	for _, name := range []string{lexPostingsBucket, lexDocsBucket} {
		if b := tx.Bucket([]byte(name)); b != nil {
			if err := tx.DeleteBucket([]byte(name)); err != nil {
				return err
			}
		}
	}
	for _, ld := range lex {
		if len(ld.Terms) > 0 && len(ld.Order) != orderLen {
			return fmt.Errorf("%w: %d, want %d", ErrOrderKey, len(ld.Order), orderLen)
		}
	}
	post, err := tx.CreateBucket([]byte(lexPostingsBucket))
	if err != nil {
		return err
	}
	docs, err := tx.CreateBucket([]byte(lexDocsBucket))
	if err != nil {
		return err
	}
	n, total := 0, 0
	for p, ld := range lex {
		np := document.NormalizePath(p)
		if np == "" {
			continue
		}
		for _, t := range ld.Terms {
			if perr := post.Put(postingKey(t.Term, ld.Order, np), encodePosting(t.Count, t.Line, ld.DL)); perr != nil {
				return perr
			}
		}
		if derr := docs.Put([]byte(np), encodeLexDoc(ld)); derr != nil {
			return derr
		}
		n++
		total += ld.DL
	}
	return setLexCorpus(tx, n, total)
}

// bumpLexCorpus applies a delta to the two counters.
//
// Both are floored at zero. That is a floor and not a repair: an underflow would mean the
// counters had already diverged from the buckets, and the answer to divergence is the
// repair sweep's wholesale rebuild — but a negative n would make avgdl negative and turn
// every score in the project into nonsense, which is worse than a stale one.
func bumpLexCorpus(tx *bolt.Tx, dn, ddl int) error {
	meta, err := tx.CreateBucketIfNotExists([]byte(metaBucket))
	if err != nil {
		return err
	}
	n := metaInt(meta, MetaLexN) + dn
	total := metaInt(meta, MetaLexTotalDL) + ddl
	if n < 0 {
		n = 0
	}
	if total < 0 {
		total = 0
	}
	return setLexCorpus(tx, n, total)
}

func setLexCorpus(tx *bolt.Tx, n, total int) error {
	meta, err := tx.CreateBucketIfNotExists([]byte(metaBucket))
	if err != nil {
		return err
	}
	if perr := meta.Put([]byte(MetaLexN), []byte(strconv.Itoa(n))); perr != nil {
		return perr
	}
	return meta.Put([]byte(MetaLexTotalDL), []byte(strconv.Itoa(total)))
}

// metaInt reads a meta counter. An unset or unparseable value reads 0, which the caller
// treats as "no statistics" and answers with the walk.
func metaInt(b *bolt.Bucket, key string) int {
	v := b.Get([]byte(key))
	if v == nil {
		return 0
	}
	n, err := strconv.Atoi(string(v))
	if err != nil {
		return 0
	}
	return n
}

// postingKey is `term \x00 order path`. The ordering key sits between the separator and
// the path so that a cursor walking the term's range walks it in ordering-key order —
// newest first — and the path is at a fixed offset for every reader.
//
// A key is a function of (term, order, path) and the order is a function of the path, so
// (term, path) is still unique: nothing here can put one document in a term's range
// twice.
func postingKey(term, order, path string) []byte {
	k := make([]byte, 0, len(term)+1+len(order)+len(path))
	k = append(k, term...)
	k = append(k, lexSep)
	k = append(k, order...)
	return append(k, path...)
}

func encodePosting(count, line, dl int) []byte {
	b := make([]byte, 0, 12)
	b = binary.AppendUvarint(b, uint64(count))
	b = binary.AppendUvarint(b, uint64(line))
	return binary.AppendUvarint(b, uint64(dl))
}

func decodePosting(v []byte) (count, line, dl int, ok bool) {
	c, n1 := binary.Uvarint(v)
	if n1 <= 0 {
		return 0, 0, 0, false
	}
	a, n2 := binary.Uvarint(v[n1:])
	if n2 <= 0 {
		return 0, 0, 0, false
	}
	d, n3 := binary.Uvarint(v[n1+n2:])
	if n3 <= 0 {
		return 0, 0, 0, false
	}
	return int(c), int(a), int(d), true
}

// encodeLexDoc writes the length followed by the term set. The counts are deliberately
// NOT repeated here: this value's one job is to tell a rewrite which postings to remove,
// and a second copy of a number is a second thing that can disagree.
func encodeLexDoc(lex LexDoc) []byte {
	size := 10 + len(lex.Order)
	for _, t := range lex.Terms {
		size += len(t.Term) + 1
	}
	b := make([]byte, 0, size)
	b = binary.AppendUvarint(b, uint64(lex.DL))
	// The ordering key rides here so a DELETE can rebuild the keys of the terms that
	// left the document without deriving anything: the value it was written with is the
	// value it must be removed with.
	b = append(b, lex.Order...)
	for i, t := range lex.Terms {
		if i > 0 {
			b = append(b, lexSep)
		}
		b = append(b, t.Term...)
	}
	return b
}

// decodeLexDoc reads back a lex_docs value. had is false when the document has no record
// at all, which is how a write knows it is a creation and must increment n.
//
// The terms are copied out of bbolt's page memory (string conversion), because they
// outlive the transaction's read in the caller's map.
func decodeLexDoc(orderLen int, v []byte) (dl int, order string, terms []string, had bool) {
	if v == nil {
		return 0, "", nil, false
	}
	d, n := binary.Uvarint(v)
	if n <= 0 {
		return 0, "", nil, true // present but unreadable: no terms to remove, still a rewrite
	}
	rest := v[n:]
	if len(rest) < orderLen {
		return int(d), "", nil, true
	}
	order = string(rest[:orderLen])
	rest = rest[orderLen:]
	if len(rest) == 0 {
		return int(d), order, nil, true
	}
	for _, t := range bytes.Split(rest, []byte{lexSep}) {
		terms = append(terms, string(t))
	}
	return int(d), order, terms, true
}

// LexDocLength returns one document's stored length and whether it has statistics at all.
// Tests use it to assert what a write, a delete and a move left behind; nothing in the
// search path calls it (a search reads lengths from the postings).
func (idx *Index) LexDocLength(p string) (int, bool, error) {
	np := document.NormalizePath(p)
	if np == "" {
		return 0, false, nil
	}
	var (
		dl  int
		had bool
	)
	err := idx.db.View(func(tx *bolt.Tx) error {
		b := tx.Bucket([]byte(lexDocsBucket))
		if b == nil {
			return nil
		}
		dl, _, _, had = decodeLexDoc(idx.orderLen, b.Get([]byte(np)))
		return nil
	})
	if err != nil {
		return 0, false, fmt.Errorf("index: read lexical length %q: %w", p, err)
	}
	return dl, had, nil
}
