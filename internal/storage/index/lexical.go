package index

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"strconv"

	bolt "go.etcd.io/bbolt"
)

// BM25's statistics, maintained here rather than recomputed by a walk of every file on
// every search.
//
// # What is stored, and why in this shape
//
// Two buckets beside the forward map, written in the SAME transaction as the file
// record, plus two counters in _meta:
//
//	lex_postings   term \x00 path  ->  uvarint(count) uvarint(at) uvarint(dl)
//	lex_docs       path            ->  uvarint(dl) + terms joined by \x00
//	_meta          lex_n, lex_total_dl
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
	// Terms is the document's distinct terms with their counts and first lines, in
	// any order.
	Terms []LexTerm
}

// LexPosting is one document's statistics for one term, as a search reads them back.
type LexPosting struct {
	Path  string
	Count int
	Line  int
	DL    int
}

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

// LexPostings returns, for each of the given terms, every document containing it with
// that document's count, first line and length.
//
// One read transaction, one cursor, one prefix seek per DISTINCT term: the cost is the
// number of postings actually returned — Σ df(t) — and nothing else. A term present in
// every document costs n; a selective one costs a handful. Neither costs a scan of the
// bucket, and none of it reads a file.
//
// A term with no postings is absent from the result, which is df = 0 and is what
// TermCoverage reports as "occurs nowhere in the corpus".
func (idx *Index) LexPostings(terms []string) (map[string][]LexPosting, error) {
	out := make(map[string][]LexPosting, len(terms))
	seen := make(map[string]struct{}, len(terms))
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
			if _, dup := seen[t]; dup {
				continue
			}
			seen[t] = struct{}{}
			prefix := append([]byte(t), lexSep)
			var ps []LexPosting
			for k, v := cur.Seek(prefix); k != nil && bytes.HasPrefix(k, prefix); k, v = cur.Next() {
				count, line, dl, ok := decodePosting(v)
				if !ok {
					continue // an undecodable posting is skipped, not fatal
				}
				ps = append(ps, LexPosting{
					Path:  string(k[len(prefix):]),
					Count: count,
					Line:  line,
					DL:    dl,
				})
			}
			if len(ps) > 0 {
				out[t] = ps
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// putLex writes one document's statistics, inside the caller's transaction.
//
// The order matters: the postings of terms that LEFT are deleted before the survivors are
// rewritten, so a term whose count merely changed is never briefly absent, and a term
// that is gone is gone.
func putLex(tx *bolt.Tx, np string, lex LexDoc) error {
	post, err := tx.CreateBucketIfNotExists([]byte(lexPostingsBucket))
	if err != nil {
		return err
	}
	docs, err := tx.CreateBucketIfNotExists([]byte(lexDocsBucket))
	if err != nil {
		return err
	}
	key := []byte(np)
	oldDL, oldTerms, had := decodeLexDoc(docs.Get(key))

	fresh := make(map[string]struct{}, len(lex.Terms))
	for _, t := range lex.Terms {
		fresh[t.Term] = struct{}{}
	}
	for _, t := range oldTerms {
		if _, still := fresh[t]; still {
			continue
		}
		if derr := post.Delete(postingKey(t, np)); derr != nil {
			return derr
		}
	}
	for _, t := range lex.Terms {
		if perr := post.Put(postingKey(t.Term, np), encodePosting(t.Count, t.Line, lex.DL)); perr != nil {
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
	return bumpLexCorpus(tx, dn, lex.DL-oldDL)
}

// deleteLex removes one document's statistics, inside the caller's transaction. Absent is
// not an error: the delete path is idempotent, and so is this.
func deleteLex(tx *bolt.Tx, np string) error {
	docs := tx.Bucket([]byte(lexDocsBucket))
	if docs == nil {
		return nil
	}
	key := []byte(np)
	dl, terms, had := decodeLexDoc(docs.Get(key))
	if !had {
		return nil
	}
	if post := tx.Bucket([]byte(lexPostingsBucket)); post != nil {
		for _, t := range terms {
			if perr := post.Delete(postingKey(t, np)); perr != nil {
				return perr
			}
		}
	}
	if derr := docs.Delete(key); derr != nil {
		return derr
	}
	return bumpLexCorpus(tx, -1, -dl)
}

// replaceAllLex rebuilds both lexical buckets and the counters from scratch, inside the
// caller's transaction — the wholesale repair, on the same all-or-nothing terms as the
// forward map it accompanies. Dropping the buckets is what makes a stale posting
// impossible to survive a rebuild.
func replaceAllLex(tx *bolt.Tx, lex map[string]LexDoc) error {
	for _, name := range []string{lexPostingsBucket, lexDocsBucket} {
		if b := tx.Bucket([]byte(name)); b != nil {
			if err := tx.DeleteBucket([]byte(name)); err != nil {
				return err
			}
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
		np := normalizePath(p)
		if np == "" {
			continue
		}
		for _, t := range ld.Terms {
			if perr := post.Put(postingKey(t.Term, np), encodePosting(t.Count, t.Line, ld.DL)); perr != nil {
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

func postingKey(term, path string) []byte {
	k := make([]byte, 0, len(term)+1+len(path))
	k = append(k, term...)
	k = append(k, lexSep)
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
	size := 10
	for _, t := range lex.Terms {
		size += len(t.Term) + 1
	}
	b := make([]byte, 0, size)
	b = binary.AppendUvarint(b, uint64(lex.DL))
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
func decodeLexDoc(v []byte) (dl int, terms []string, had bool) {
	if v == nil {
		return 0, nil, false
	}
	d, n := binary.Uvarint(v)
	if n <= 0 {
		return 0, nil, true // present but unreadable: no terms to remove, still a rewrite
	}
	rest := v[n:]
	if len(rest) == 0 {
		return int(d), nil, true
	}
	for _, t := range bytes.Split(rest, []byte{lexSep}) {
		terms = append(terms, string(t))
	}
	return int(d), terms, true
}

// LexDocLength returns one document's stored length and whether it has statistics at all.
// Tests use it to assert what a write, a delete and a move left behind; nothing in the
// search path calls it (a search reads lengths from the postings).
func (idx *Index) LexDocLength(p string) (int, bool, error) {
	np := normalizePath(p)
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
		dl, _, had = decodeLexDoc(b.Get([]byte(np)))
		return nil
	})
	if err != nil {
		return 0, false, fmt.Errorf("index: read lexical length %q: %w", p, err)
	}
	return dl, had, nil
}
