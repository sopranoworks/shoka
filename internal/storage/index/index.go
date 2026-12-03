// Package index is the per-project derivative index store (the 2026-06-04 I1
// directive), backed by a single bbolt database at the sibling path
// <base_dir>/<namespace>/<project>.index.db (one per project, kept open for the
// server's lifetime, alongside the catalog's @<project>.project.db).
//
// I1 lays the substrate only: a forward map keyed by within-project path holding
// the per-file derived record both later indexes build on, plus a per-project
// last_indexed_commit marker. It deliberately does NOT define the full-text
// bigram postings query schema (I2) or the reverse-link referrer inversion (I3);
// those extend this store by adding fields to IndexRecord and/or new buckets.
//
// The store is a DERIVATIVE of the truth (the working tree / git): it is
// disposable and rebuilt wholesale from working-tree bytes when missing, corrupt,
// or stale. Opening a missing or corrupt index.db is NOT an error to a caller —
// it degrades to "absent", which the repair sweep then rebuilds. Crash-safety is
// by fallback-and-repair, not WAL-level durability.
//
// This package reads no git: it imports no go-git and is fed working-tree bytes
// by its caller in internal/storage. (internal/storage/index sits under the
// archlint allowlist prefix, so go-git-freeness here is a by-construction
// boundary, like internal/storage/walworker — not linter-enforced.)
package index

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"time"
	"unicode"
	"unicode/utf8"

	bolt "go.etcd.io/bbolt"

	"github.com/sopranoworks/shoka/pkg/document"
)

// IndexRecord is the per-file derived record. I1 held only the content etag; I2
// adds the file's full-text bigram set (Bigrams). It is a struct so fields are
// added with NO migration: an I1-era record (only "etag") decodes with Bigrams
// nil, and a query simply finds no candidate bigrams there until the repair sweep
// re-derives it.
//
// Bigrams is the sorted, deduplicated set of overlapping rune-2-grams of the
// file's content under the verifier's normalisation (see Bigrams). It is the
// gated-walk fast path's narrowing signal (I2, decision A): a file whose Bigrams
// do NOT contain every bigram of the query cannot contain the query as a
// substring, so its content read is skipped; every file that survives the gate
// (or is unindexed) is still truth-verified by SearchFiles' exact substring
// check, so results are identical to the full scan — only faster.
type IndexRecord struct {
	Etag    string   `json:"etag"`
	Bigrams []string `json:"bigrams,omitempty"`
	// OutboundLinks is the sorted, deduplicated set of project-relative targets
	// of the file's internal markdown links (I3, the reverse-link index). It is
	// derived only for markdown files (see storage.scanOutboundLinks). The store
	// inverts these forward sets to answer "what links to P" (Referrers), the
	// signal the asynchronous fix_links reconciliation uses to repair referrers
	// after a move. Additive over I1/I2: an older record decodes with it nil.
	OutboundLinks []string `json:"outbound_links,omitempty"`
}

// Bigrams returns the sorted, deduplicated set of overlapping rune-2-grams of
// strings.ToLower(s). The lowering MUST match storage.SearchFiles' matching
// (strings.Contains(strings.ToLower(content), strings.ToLower(query))) so the
// index's notion of "contains" is identical to the verifier's. strings.ToLower is
// a 1:1 rune map in Go, so lower-then-bigram is consistent with lower-then-scan.
//
// The no-false-negative property the fast path relies on: if a (lowercased)
// string contains a (lowercased) query as a contiguous substring, it contains
// every consecutive rune-2-gram of that query — so query.Bigrams ⊆ content.Bigrams
// for every true match. A query shorter than 2 runes has no bigram (returns nil);
// the caller must fall back to the full scan for it.
func Bigrams(s string) []string {
	// The set is built over the runes of s as they go by. It does not hold strings.ToLower(s)
	// (a second copy of the file), []rune of it (four bytes a rune, so four times the file),
	// or a map sized for the number of positions: the set's size is the number of DISTINCT
	// pairs, which is a property of the alphabet in use and not of the file's length, and a
	// map presized for the length cost tens of times the file's size while holding a few
	// hundred entries (internal/storage's TestBigramsMemory pins what it holds).
	//
	// The rune sequence is exactly the one []rune(strings.ToLower(s)) gives. strings.ToLower
	// is Map(unicode.ToLower, s) for text that is not ASCII, and for ASCII it is the same
	// mapping byte by byte; Map reads an invalid byte as utf8.RuneError and writes it back as
	// U+FFFD, which is what DecodeRuneInString returns for it here. The bigrams, their set and
	// their order are therefore the same ones: TestBigramsMatchTheReference compares this
	// with the original implementation over invalid UTF-8, upper-case non-ASCII and
	// multi-byte text.
	var set map[uint64]struct{}
	var prev rune
	n := 0
	for i, w := 0, 0; i < len(s); i += w {
		var r rune
		r, w = utf8.DecodeRuneInString(s[i:])
		r = unicode.ToLower(r)
		if n > 0 {
			if set == nil {
				set = make(map[uint64]struct{})
			}
			set[uint64(prev)<<32|uint64(uint32(r))] = struct{}{}
		}
		prev = r
		n++
	}
	if n < 2 {
		return nil
	}
	keys := make([]uint64, 0, len(set))
	for k := range set {
		keys = append(keys, k)
	}
	// Ordered by code point pair, which is the byte order of the pair's UTF-8: the encoding
	// preserves code point order and no rune's encoding is a prefix of another's, so this is
	// the order sort.Strings gave the strings.
	slices.Sort(keys)
	// One allocation for every pair's text; each element is a substring of it.
	buf := make([]byte, 0, len(keys)*4)
	for _, k := range keys {
		buf = utf8.AppendRune(buf, rune(k>>32))
		buf = utf8.AppendRune(buf, rune(uint32(k)))
	}
	all := string(buf)
	out := make([]string, len(keys))
	start := 0
	for i, k := range keys {
		end := start + utf8.RuneLen(rune(k>>32)) + utf8.RuneLen(rune(uint32(k)))
		out[i] = all[start:end]
		start = end
	}
	return out
}

// ContainsAllBigrams reports whether the record's Bigrams set contains every
// bigram in query (the query's Bigrams, also from Bigrams, so sorted). It is the
// gated-walk narrowing test: false means the file definitively cannot contain the
// query and its content read is skipped. r.Bigrams is sorted, so each lookup is a
// binary search. An empty query is vacuously contained (the caller handles the
// short-query fallback before reaching here).
func (r IndexRecord) ContainsAllBigrams(query []string) bool {
	for _, b := range query {
		i := sort.SearchStrings(r.Bigrams, b)
		if i >= len(r.Bigrams) || r.Bigrams[i] != b {
			return false
		}
	}
	return true
}

// Meta keys held in the _meta bucket.
const (
	MetaSchemaVersion     = "schema_version"      // CurrentSchemaVersion
	MetaCreatedAt         = "created_at"          // RFC3339Nano UTC
	MetaNamespace         = "namespace"           //
	MetaProjectName       = "project_name"        //
	MetaLastIndexedCommit = "last_indexed_commit" // git HEAD the index reflects ("" = none yet)
)

// CurrentSchemaVersion is the schema version this build writes and requires. I2
// and I3 extend IndexRecord additively (zero-valued new fields), so they do not
// bump this; a bump is reserved for an incompatible on-disk layout change, which
// — because the store is disposable — simply triggers a rebuild.
//
// The BM25 statistics (lexical.go) did NOT bump it when they landed, though they are not
// an additive field that reads as its zero value: an index written before them holds no
// postings, and a search trusting that would find nothing where it used to find matches.
// A version bump would have fixed that by throwing away every project's bigram records
// too, to re-derive data that is perfectly good. The narrower trigger is to ask the index
// the question directly — records but no statistics — which storage.reconcileIndex does,
// and which the term retrieval covers in the meantime by answering from the corpus walk.
//
// 2 is a posting's position becoming a LINE (LexTerm.Line). That one IS an incompatible
// layout change and the narrow trigger cannot see it: a version-1 posting decodes
// perfectly and yields a byte offset where a line is expected, which resolves against no
// part and is silently wrong rather than absent. The bigram records are re-derived with
// it, which is a walk of the project and no embedding; while it runs, exact search reads
// every file and the lexical half answers from the corpus walk — both correct, both
// slower, both already the "no index yet" path.
//
// 4 is the ordering key inside every posting key (lexical.go): `term \x00 order path`
// instead of `term \x00 path`, so that a term's documents arrive newest first. A
// version-3 posting decodes perfectly and yields a PATH with eight bytes of ordering key
// glued to its front, which resolves to no document and is silently wrong rather than
// absent — exactly the shape version 2 was bumped for. The bump makes the sweep recreate
// and rebuild: a walk of the project and a retokenisation, with NO embedding of any kind
// (reconcileIndex touches the lexical and bigram buckets only; the vector store is a
// different database and is not opened). While it runs, exact search reads every file and
// the term retrieval answers from the corpus walk — both correct, both slower, both
// already the "no index yet" path.
//
// 3 was the file_lines bucket: where each document's lines begin, which the substring
// walk looked a byte position up in instead of counting. It is GONE — the walk reads the
// document to decide whether it matches at all, so it has the line where it has the
// match, and there was never a second party to ask. Nothing else read those boundaries,
// so nothing replaces them.
//
// 5 is what the ordering key MEANS, and how wide it is. Until now it was the nine's
// complement of the date in the document's BASENAME, eight bytes; it is now the nine's
// complement of the instant the document's commit LANDED, fourteen. A version-4 posting
// decodes perfectly and yields a path with six stray bytes glued to its front, which
// resolves to no document — silently wrong rather than absent, exactly the shape versions
// 2 and 4 were bumped for, and here the width alone guarantees it. The rebuild is the
// same one those bumps triggered: recreate, walk the project, retokenise, with NO
// embedding of any kind (reconcileIndex touches the lexical and bigram buckets only; the
// vector store is a different database and is not opened). While it runs, exact search
// reads every file and the term retrieval answers from the corpus walk.
//
// Its removal alone did not need a bump — a version-3 store's file_lines bucket is simply
// never opened — and it did not get one. What DOES need one is the posting key below, and
// the rebuild that triggers drops the dead bucket with everything else (ReplaceAll).
//
// 6 is THE TERM ITSELF, and the unit DL is counted in. The tokenizer moved behind
// internal/lexeme: a run of a script with no spaces used to become overlapping character
// bigrams and, where the run is written with kana, is now segmented into words; and DL,
// which used to be a count of letter-and-digit RUNS, is now a count of the terms it is
// summed against, so that tf and dl are in one unit. A version-5 posting decodes perfectly
// and yields the OLD terms and the OLD length: a Japanese query for a word finds nothing
// while that word's bigrams sit in the index under keys nothing will ask for, and avgdl
// mixes two units across the documents of one corpus. Silently wrong rather than absent,
// exactly the shape versions 2, 4 and 5 were bumped for — and there is no narrow trigger
// that could see it, because a store at version 5 is complete and self-consistent and its
// records are simply about a different question.
//
// A SECOND change to the term lands inside this same bump rather than asking for a seventh:
// a run now ends at a separator and not at a change of script (2026-09-09), so "案A" is one
// term instead of two and "項目ANを実装" holds "an" as a word instead of losing it. It is the
// same kind of incompatibility for the same reason — a version-5 posting is about the old
// terms — and a store that has to be rebuilt for one of them is rebuilt for both. Bumping
// twice would throw the same records away twice.
//
// A THIRD lands in it on the same day and for the same reason: a run is offered to the
// analyser when it holds any character from a script that does not delimit its words, and
// no longer only when it holds kana (2026-09-09), so "保持期間" is two words instead of
// three bigrams and "MCP設定" holds "mcp". A FOURTH, the same day again: what the analyser
// returns UNKNOWN takes its whole non-delimiting neighbourhood into one bigram stretch
// rather than only the unknown tokens beside it, so a Chinese compound is its bigrams again
// instead of single ideographs. A FIFTH narrows that neighbourhood to ONE SCRIPT, so a
// Japanese sentence holding one unseen loanword keeps its words and its dropped particles.
// These five are one change to what a term IS, they are uncommitted together, and no store
// has ever been written at any intermediate state of them — a seventh version would name a
// shape that never existed on disk.
//
// The rebuild is the one those bumps triggered and nothing more: recreate, walk the
// project, retokenise, with NO embedding of any kind — reconcileIndex touches the lexical
// and bigram buckets only, and the vector store is a different database that is not opened.
// The bigram records are re-derived unchanged with the rest (index.Bigrams is the verifier's
// contiguity feature and this change does not touch it). While the rebuild runs, exact
// search reads every file and the term retrieval answers from the corpus walk — both
// correct, both slower, both already the "no index yet" path. An existing store meets the
// new tokenizer by failing Open with ErrSchemaMismatch, which the caller treats as absent.
const CurrentSchemaVersion = "6"

const (
	metaBucket  = "_meta"
	filesBucket = "files"
	// deadLinesBucket is the file_lines bucket a store written at schema 3 may still
	// hold. Nothing reads it; ReplaceAll drops it. It is named here so the one place
	// that knows the name is the one place that deletes it.
	deadLinesBucket = "file_lines"
)

// Errors returned by the package, mirroring the catalog's disposition ladder so
// the caller treats a missing/corrupt/mismatched store identically: rebuild.
var (
	ErrNotFound       = errors.New("index: not found")
	ErrCorrupt        = errors.New("index: corrupt")
	ErrSchemaMismatch = errors.New("index: schema version mismatch")
)

// Index is the per-project index handle. One per project, kept open for the
// server's lifetime. Safe for concurrent use; bbolt serialises writes and allows
// concurrent reads.
type Index struct {
	db   *bolt.DB
	path string
	// orderLen is the width of a posting key's ordering component, RECEIVED from the
	// caller that derives those keys (storage/recency.KeyLen). This package places
	// them and is told how many bytes there are; it declares no width of its own,
	// because a second declaration of the width is a second thing the written key and
	// the read key can disagree about.
	orderLen int

	// gate is the single writer's turn at this index, in front of bbolt's own write lock.
	// See gate.go.
	gate gate

	// recounts are the recounts of the corpus counters under way (Settle). Read and
	// written only by whoever has the gate's turn.
	recounts map[*recount]bool
}

// Open opens the index at path. Returns ErrNotFound if the file does not exist,
// ErrCorrupt if it is not a valid bbolt database, and ErrSchemaMismatch if its
// schema_version is not CurrentSchemaVersion. The caller treats all three as
// "absent" and rebuilds.
func Open(path string, orderLen int) (*Index, error) {
	if _, err := os.Stat(path); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	db, err := bolt.Open(path, 0o600, &bolt.Options{Timeout: 1 * time.Second})
	if err != nil {
		// Garbage / truncated / version-mismatched file: a corruption to rebuild
		// from the truth, distinct from a lock timeout or permission error.
		if errors.Is(err, bolt.ErrInvalid) ||
			errors.Is(err, bolt.ErrVersionMismatch) ||
			errors.Is(err, bolt.ErrChecksum) {
			return nil, fmt.Errorf("%w: %v", ErrCorrupt, err)
		}
		return nil, fmt.Errorf("index: open %s: %w", path, err)
	}
	idx := newIndex(db, path, orderLen)
	sv, err := idx.Meta(MetaSchemaVersion)
	if err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("%w: reading schema version: %v", ErrCorrupt, err)
	}
	if sv != CurrentSchemaVersion {
		_ = db.Close()
		return nil, ErrSchemaMismatch
	}
	return idx, nil
}

// Create creates a new empty index at path. Fails if the file already exists; the
// caller removes (or renames) the existing file first. namespace and projectName
// populate the meta bucket; created_at is time.Now().UTC(); last_indexed_commit
// starts "" (nothing indexed yet).
func Create(path, namespace, projectName string, orderLen int) (*Index, error) {
	if _, err := os.Stat(path); err == nil {
		return nil, fmt.Errorf("index: file already exists: %s", path)
	} else if !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, fmt.Errorf("index: create parent dir: %w", err)
	}
	db, err := bolt.Open(path, 0o600, &bolt.Options{Timeout: 1 * time.Second})
	if err != nil {
		return nil, fmt.Errorf("index: create %s: %w", path, err)
	}
	idx := newIndex(db, path, orderLen)
	now := time.Now().UTC().Format(time.RFC3339Nano)
	err = db.Update(func(tx *bolt.Tx) error {
		if _, err := tx.CreateBucketIfNotExists([]byte(filesBucket)); err != nil {
			return err
		}
		meta, err := tx.CreateBucketIfNotExists([]byte(metaBucket))
		if err != nil {
			return err
		}
		rows := []struct{ k, v string }{
			{MetaSchemaVersion, CurrentSchemaVersion},
			{MetaCreatedAt, now},
			{MetaNamespace, namespace},
			{MetaProjectName, projectName},
			{MetaLastIndexedCommit, ""},
		}
		for _, r := range rows {
			if err := meta.Put([]byte(r.k), []byte(r.v)); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		_ = db.Close()
		_ = os.Remove(path)
		return nil, fmt.Errorf("index: initialise %s: %w", path, err)
	}
	return idx, nil
}

// Close closes the underlying bbolt DB.
func (idx *Index) Close() error {
	if idx == nil || idx.db == nil {
		return nil
	}
	return idx.db.Close()
}

// Path returns the index's filesystem path (useful for logging).
func (idx *Index) Path() string { return idx.path }

// PutRecord inserts or updates the record at a within-project path, together with the
// document's BM25 statistics. The path is normalised to forward-slash form (no leading
// "/").
//
// One transaction for both. The bigram record and the lexical statistics are derived
// from the same bytes at the same moment, and a crash that left one written and another
// not would leave a document findable by substring and unfindable by term — so they
// commit together or not at all.
func (idx *Index) PutRecord(p string, rec IndexRecord, lex LexDoc) error {
	np := document.NormalizePath(p)
	if np == "" {
		return fmt.Errorf("index: cannot put a record at an empty path")
	}
	val, err := json.Marshal(rec)
	if err != nil {
		return fmt.Errorf("index: encode record: %w", err)
	}
	var change countChange
	return idx.updateThen("index.put_record", func(tx *bolt.Tx) error {
		b, err := tx.CreateBucketIfNotExists([]byte(filesBucket))
		if err != nil {
			return err
		}
		if perr := b.Put([]byte(np), val); perr != nil {
			return perr
		}
		return putLex(tx, idx.orderLen, np, lex, &change)
	}, func() { idx.changed(change) })
}

// DeleteRecord removes the record at a path. Idempotent: removing an absent path
// is not an error.
func (idx *Index) DeleteRecord(p string) error {
	np := document.NormalizePath(p)
	if np == "" {
		return nil
	}
	var change countChange
	return idx.updateThen("index.delete_record", func(tx *bolt.Tx) error {
		if b := tx.Bucket([]byte(filesBucket)); b != nil {
			if derr := b.Delete([]byte(np)); derr != nil {
				return derr
			}
		}
		// The document's postings go with it. A posting left behind would keep the
		// document scoring for terms it no longer has anywhere — and would keep
		// inflating those terms' df, which is a corpus-wide error from a single-file
		// operation.
		return deleteLex(tx, idx.orderLen, np, &change)
	}, func() { idx.changed(change) })
}

// GetRecord returns the record at a path, or false if not present.
func (idx *Index) GetRecord(p string) (IndexRecord, bool, error) {
	var rec IndexRecord
	np := document.NormalizePath(p)
	if np == "" {
		return rec, false, nil
	}
	found := false
	err := idx.db.View(func(tx *bolt.Tx) error {
		b := tx.Bucket([]byte(filesBucket))
		if b == nil {
			return nil
		}
		v := b.Get([]byte(np))
		if v == nil {
			return nil
		}
		found = true
		return json.Unmarshal(v, &rec)
	})
	if err != nil {
		return IndexRecord{}, false, err
	}
	return rec, found, nil
}

// ReplaceAll atomically replaces the entire forward map with records and sets
// last_indexed_commit to commit, in a single transaction. This is the wholesale
// rebuild the repair sweep performs from working-tree bytes (I1 build order §3.3,
// decision 4): the files bucket is dropped and recreated so stale paths cannot
// survive, then every record is written and the marker advanced — all-or-nothing.
func (idx *Index) ReplaceAll(records map[string]IndexRecord, lex map[string]LexDoc, commit string) error {
	return idx.update("index.replace_all", func(tx *bolt.Tx) error {
		if b := tx.Bucket([]byte(filesBucket)); b != nil {
			if err := tx.DeleteBucket([]byte(filesBucket)); err != nil {
				return err
			}
		}
		b, err := tx.CreateBucket([]byte(filesBucket))
		if err != nil {
			return err
		}
		for p, rec := range records {
			np := document.NormalizePath(p)
			if np == "" {
				continue
			}
			val, merr := json.Marshal(rec)
			if merr != nil {
				return fmt.Errorf("index: encode record %q: %w", p, merr)
			}
			if err := b.Put([]byte(np), val); err != nil {
				return err
			}
		}
		// The lexical statistics are rebuilt in the same transaction and on the same
		// terms: both buckets dropped, so no stale posting can survive a rebuild, and
		// the counters recomputed from the records rather than adjusted.
		if lerr := replaceAllLex(tx, idx.orderLen, lex); lerr != nil {
			return lerr
		}
		// A store written before the boundaries went holds a file_lines bucket nothing
		// opens. A wholesale rebuild is the moment to reclaim it: dropped here, never
		// created again, and absent from every store this build writes.
		if tx.Bucket([]byte(deadLinesBucket)) != nil {
			if derr := tx.DeleteBucket([]byte(deadLinesBucket)); derr != nil {
				return derr
			}
		}
		meta, err := tx.CreateBucketIfNotExists([]byte(metaBucket))
		if err != nil {
			return err
		}
		return meta.Put([]byte(MetaLastIndexedCommit), []byte(commit))
	})
}

// Referrers returns the sorted within-project paths of every record whose
// OutboundLinks contains target — the inversion of the forward outbound-link map
// (I3). target is normalised the same way record paths are, so a queried target
// with a leading "/" or "./" matches the stored (already path.Clean'd) outbound
// entries. It is a single read-only scan of the files bucket: no maintained
// inverted bucket, so the write path stays a single record field and ReplaceAll
// rebuilds the inversion atomically. The fix_links worker is the only consumer.
func (idx *Index) Referrers(target string) ([]string, error) {
	nt := document.NormalizePath(target)
	if nt == "" {
		return nil, nil
	}
	var refs []string
	err := idx.db.View(func(tx *bolt.Tx) error {
		b := tx.Bucket([]byte(filesBucket))
		if b == nil {
			return nil
		}
		return b.ForEach(func(k, v []byte) error {
			var rec IndexRecord
			if err := json.Unmarshal(v, &rec); err != nil {
				return nil // skip an undecodable record rather than fail the scan
			}
			for _, out := range rec.OutboundLinks {
				if out == nt {
					refs = append(refs, string(k))
					break
				}
			}
			return nil
		})
	})
	if err != nil {
		return nil, err
	}
	sort.Strings(refs)
	return refs, nil
}

// Count returns the number of records in the forward map (for tests + inertness
// assertions).
func (idx *Index) Count() (int, error) {
	n := 0
	err := idx.db.View(func(tx *bolt.Tx) error {
		b := tx.Bucket([]byte(filesBucket))
		if b == nil {
			return nil
		}
		cur := b.Cursor()
		for k, _ := cur.First(); k != nil; k, _ = cur.Next() {
			n++
		}
		return nil
	})
	return n, err
}

// LastIndexedCommit returns the git HEAD the index currently reflects, or "" if
// nothing has been indexed yet.
func (idx *Index) LastIndexedCommit() (string, error) {
	return idx.Meta(MetaLastIndexedCommit)
}

// SetLastIndexedCommit records the git HEAD the index reflects.
func (idx *Index) SetLastIndexedCommit(commit string) error {
	return idx.SetMeta(MetaLastIndexedCommit, commit)
}

// Meta returns a meta-bucket value. Returns "" if unset.
func (idx *Index) Meta(key string) (string, error) {
	var val string
	err := idx.db.View(func(tx *bolt.Tx) error {
		b := tx.Bucket([]byte(metaBucket))
		if b == nil {
			return nil
		}
		if v := b.Get([]byte(key)); v != nil {
			val = string(v)
		}
		return nil
	})
	return val, err
}

// SetMeta sets a meta-bucket value.
func (idx *Index) SetMeta(key, value string) error {
	return idx.update("index.set_meta", func(tx *bolt.Tx) error {
		b, err := tx.CreateBucketIfNotExists([]byte(metaBucket))
		if err != nil {
			return err
		}
		return b.Put([]byte(key), []byte(value))
	})
}

// normalizePath is document.NormalizePath, as of 2026-08-28. The rule was declared three
// times — here, in internal/storage/index and in internal/storage/vectorindex — byte for
// byte identical and unexported in each, because a path key that differs only in a leading
// slash is a second entry for one document in all three stores. It is one rule and now one
// declaration; this stays as a local name so the call sites read as they did.
