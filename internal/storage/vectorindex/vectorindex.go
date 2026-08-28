// Package vectorindex is the per-project vector embedding store, backed by a
// single bbolt database at <base_dir>/<namespace>/@<project>.vector.db (one per
// project, a sibling alongside the catalog, index, and deleted-log DBs).
//
// Schema v3 is CHUNK-keyed (heading-level chunk indexing): a file is split into
// chunks and each chunk's vector is stored under K = "<path>\x1f<ordinal:be32>",
// V = a magic-tagged span header (startLine, endLine, startByte, endByte as be32)
// ++ float64 vector — see encodeChunk for the layout and why it is tagged. A `filemeta`
// bucket maps K = "<path>" to V = content-hash ++ chunk-count(be32) for staleness
// detection. The `_meta` bucket stores the schema version plus the caller's
// BuildConditions (model identity, dimensions, chunker version, max_bytes, …) so
// a change in what PRODUCED the vectors — not just the schema — is detected and
// triggers a rebuild.
//
// The store is a DERIVATIVE of the truth (the working tree): disposable, rebuilt
// when missing, corrupt, schema/condition-mismatched. Crash-safety is by
// fallback-and-repair, not WAL durability. This package has no LLM/embedder
// dependency — it stores pre-computed vectors passed in by the storage layer.
package vectorindex

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"time"

	bolt "go.etcd.io/bbolt"

	"github.com/sopranoworks/shoka/internal/storage/document"
	"github.com/sopranoworks/shoka/pkg/vector"
)

const (
	metaBucket     = "_meta"
	chunksBucket   = "chunks"
	filemetaBucket = "filemeta"
	chunkKeySep    = 0x1f // unit separator between a path and its chunk ordinal
)

const (
	MetaSchemaVersion = "schema_version"
	MetaCreatedAt     = "created_at"
	MetaNamespace     = "namespace"
	MetaProjectName   = "project_name"
	MetaModel         = "model"
	MetaDimensions    = "dimensions"
)

// CurrentSchemaVersion is "3": chunk-keyed storage whose records carry a byte span
// beside the line span. A store at an older version (or newer than this code) is
// treated as a mismatch and rebuilt.
//
// "3" is a FORMAT BREAK, not an added field: the record header widened and the old
// decode derived the vector's length from the record's length, so an old record read by
// this build would be misread rather than merely incomplete. It is also
// BuildConditions.SchemaVersion (vector_store.go), so the bump both refuses the store at
// Open and names schema_version as the condition that changed — which is what makes the
// existing repair discard the file and re-embed rather than leave it half-readable.
const CurrentSchemaVersion = "3"

var (
	ErrNotFound       = errors.New("vectorindex: not found")
	ErrCorrupt        = errors.New("vectorindex: corrupt")
	ErrSchemaMismatch = errors.New("vectorindex: schema version mismatch")
	ErrModelMismatch  = errors.New("vectorindex: model or dimensions changed")
)

// Store is the per-project vector index handle. One per project, kept open for
// the server's lifetime. Safe for concurrent use; bbolt serialises writes and
// allows concurrent reads.
type Store struct {
	db   *bolt.DB
	path string
}

// A stored chunk is a document.Chunk: the file, the part's ordinal, the span in both
// units, and the vector WITH ITS NORM — one value, produced here by decodeChunk and
// consumed by the search without any intermediate spelling. ChunkVec, which used to
// stand between the record and the layers above, was a record layout counted as a
// type; the layout is documented at encodeChunk and the type is the document
// package's own — the substrate vocabulary, so this package no longer imports the
// ranking stage to say what it stores.
//
// The two spans cover the same source range in different units, and both are
// stored because both are asked for. The LINE span is what a result reports —
// SearchMatch.Offset and the excerpt are in lines. The BYTE span is what a search
// resolves against: scanning a document yields a byte offset, and matching one to
// a part used to mean opening the document and counting newlines from zero. See
// chunking.Chunk for the invariant they share.

// Open opens the vector index at path. Returns ErrNotFound if the file does not
// exist, ErrCorrupt if it is not a valid bbolt database, and ErrSchemaMismatch if
// its schema_version differs from CurrentSchemaVersion (older OR newer).
func Open(p string) (*Store, error) {
	if _, err := os.Stat(p); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	db, err := bolt.Open(p, 0o600, &bolt.Options{Timeout: 1 * time.Second})
	if err != nil {
		if errors.Is(err, bolt.ErrInvalid) ||
			errors.Is(err, bolt.ErrVersionMismatch) ||
			errors.Is(err, bolt.ErrChecksum) {
			return nil, fmt.Errorf("%w: %v", ErrCorrupt, err)
		}
		return nil, fmt.Errorf("vectorindex: open %s: %w", p, err)
	}
	st := &Store{db: db, path: p}
	sv, err := st.meta(MetaSchemaVersion)
	if err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("%w: reading schema version: %v", ErrCorrupt, err)
	}
	if sv != CurrentSchemaVersion {
		_ = db.Close()
		return nil, ErrSchemaMismatch
	}
	return st, nil
}

// CheckModel verifies the stored model and dimensions match. Returns
// ErrModelMismatch if they differ. (A fast subset of the full BuildConditions
// comparison the storage layer performs.)
func (st *Store) CheckModel(model string, dimensions int) error {
	m, _ := st.meta(MetaModel)
	d, _ := st.meta(MetaDimensions)
	if m != model || d != fmt.Sprintf("%d", dimensions) {
		return ErrModelMismatch
	}
	return nil
}

// Create creates a new empty vector index at path with the base metadata. The
// storage layer writes the remaining BuildConditions via PutMeta.
func Create(p, namespace, projectName, model string, dimensions int) (*Store, error) {
	if _, err := os.Stat(p); err == nil {
		return nil, fmt.Errorf("vectorindex: file already exists: %s", p)
	} else if !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return nil, fmt.Errorf("vectorindex: create parent dir: %w", err)
	}
	db, err := bolt.Open(p, 0o600, &bolt.Options{Timeout: 1 * time.Second})
	if err != nil {
		return nil, fmt.Errorf("vectorindex: create %s: %w", p, err)
	}
	st := &Store{db: db, path: p}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	err = db.Update(func(tx *bolt.Tx) error {
		for _, b := range []string{chunksBucket, filemetaBucket, metaBucket} {
			if _, err := tx.CreateBucketIfNotExists([]byte(b)); err != nil {
				return err
			}
		}
		meta := tx.Bucket([]byte(metaBucket))
		rows := []struct{ k, v string }{
			{MetaSchemaVersion, CurrentSchemaVersion},
			{MetaCreatedAt, now},
			{MetaNamespace, namespace},
			{MetaProjectName, projectName},
			{MetaModel, model},
			{MetaDimensions, fmt.Sprintf("%d", dimensions)},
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
		_ = os.Remove(p)
		return nil, fmt.Errorf("vectorindex: initialise %s: %w", p, err)
	}
	return st, nil
}

// Close closes the underlying bbolt DB.
func (st *Store) Close() error {
	if st == nil || st.db == nil {
		return nil
	}
	return st.db.Close()
}

// Path returns the store's filesystem path.
func (st *Store) Path() string { return st.path }

// chunkKey builds the storage key for a file's chunk: "<path>\x1f<ordinal:be32>".
func chunkKey(np string, ordinal int) []byte {
	k := make([]byte, 0, len(np)+1+4)
	k = append(k, np...)
	k = append(k, chunkKeySep)
	var ob [4]byte
	binary.BigEndian.PutUint32(ob[:], uint32(ordinal))
	return append(k, ob[:]...)
}

func chunkKeyPrefix(np string) []byte {
	return append([]byte(np), chunkKeySep)
}

// PutFileChunks atomically replaces a file's chunk set: deletes any existing
// "<path>\x1f*" chunk keys, writes the new ones, and records the content hash +
// chunk count in filemeta — all in one transaction.
//
// Every chunk must carry a vector: the index exists to hold them, and a chunk
// without one is refused before the transaction starts rather than written as a
// record no decode could accept.
func (st *Store) PutFileChunks(p string, contentHash []byte, chunks []document.Chunk) error {
	np := document.NormalizePath(p)
	if np == "" {
		return fmt.Errorf("vectorindex: cannot put at an empty path")
	}
	for _, c := range chunks {
		if c.Vector() == nil {
			return fmt.Errorf("vectorindex: chunk %d of %q carries no vector", c.Part().Ordinal(), p)
		}
	}
	return st.db.Update(func(tx *bolt.Tx) error {
		cb, err := tx.CreateBucketIfNotExists([]byte(chunksBucket))
		if err != nil {
			return err
		}
		fb, err := tx.CreateBucketIfNotExists([]byte(filemetaBucket))
		if err != nil {
			return err
		}
		// Delete existing chunks for this path.
		if err := deleteChunkKeys(cb, np); err != nil {
			return err
		}
		for _, c := range chunks {
			if err := cb.Put(chunkKey(np, c.Part().Ordinal()), encodeChunk(c)); err != nil {
				return err
			}
		}
		fv := make([]byte, len(contentHash)+4)
		copy(fv, contentHash)
		binary.BigEndian.PutUint32(fv[len(contentHash):], uint32(len(chunks)))
		return fb.Put([]byte(np), fv)
	})
}

func deleteChunkKeys(cb *bolt.Bucket, np string) error {
	prefix := chunkKeyPrefix(np)
	c := cb.Cursor()
	var toDelete [][]byte
	for k, _ := c.Seek(prefix); k != nil && bytes.HasPrefix(k, prefix); k, _ = c.Next() {
		kk := make([]byte, len(k))
		copy(kk, k)
		toDelete = append(toDelete, kk)
	}
	for _, k := range toDelete {
		if err := cb.Delete(k); err != nil {
			return err
		}
	}
	return nil
}

// DeleteFile removes all of a file's chunks and its filemeta entry. Idempotent.
func (st *Store) DeleteFile(p string) error {
	np := document.NormalizePath(p)
	if np == "" {
		return nil
	}
	return st.db.Update(func(tx *bolt.Tx) error {
		if cb := tx.Bucket([]byte(chunksBucket)); cb != nil {
			if err := deleteChunkKeys(cb, np); err != nil {
				return err
			}
		}
		if fb := tx.Bucket([]byte(filemetaBucket)); fb != nil {
			return fb.Delete([]byte(np))
		}
		return nil
	})
}

// FileHash returns the stored content hash for a file, or false if absent.
func (st *Store) FileHash(p string) ([]byte, bool, error) {
	np := document.NormalizePath(p)
	if np == "" {
		return nil, false, nil
	}
	var hash []byte
	found := false
	err := st.db.View(func(tx *bolt.Tx) error {
		fb := tx.Bucket([]byte(filemetaBucket))
		if fb == nil {
			return nil
		}
		v := fb.Get([]byte(np))
		if v == nil || len(v) < 4 {
			return nil
		}
		found = true
		hash = append([]byte(nil), v[:len(v)-4]...)
		return nil
	})
	return hash, found, err
}

// FileChunks returns all chunks stored for a file, ordered by ordinal. Each is a
// complete document.Chunk: file, part, span, and the vector with its stored norm.
//
// # It is a batch, and it does not ask how big
//
// The result and the batch's headers start at the size a file's read usually is
// (fileHeaderBlock) and grow if the file is larger, so a whole file's chunks cost
// one array of headers and one result slice rather than one of each per record.
//
// The file's metadata does record the count, and reading it would size both exactly
// — but that read is a second bucket lookup per file, and bbolt charges more
// allocations for the lookup than the exact size saves: measured at 802 allocations
// per search against 58 file reads. So this asks nothing and grows instead.
func (st *Store) FileChunks(p string) ([]document.Chunk, error) {
	np := document.NormalizePath(p)
	if np == "" {
		return nil, nil
	}
	var out []document.Chunk
	err := st.db.View(func(tx *bolt.Tx) error {
		cb := tx.Bucket([]byte(chunksBucket))
		if cb == nil {
			return nil
		}
		hdrs := headerArena{block: fileHeaderBlock}
		out = make([]document.Chunk, 0, fileHeaderBlock)
		prefix := chunkKeyPrefix(np)
		// The file's ONE reference, shared by every chunk decoded below: the path is
		// fixed for the whole call, so the reference — and the basename parse inside
		// it — happens once per file here, not once per record.
		file := document.NewFileRef(np)
		c := cb.Cursor()
		for k, v := c.Seek(prefix); k != nil && bytes.HasPrefix(k, prefix); k, v = c.Next() {
			// A record this build cannot prove the format of is SKIPPED, not
			// decoded into a plausible-looking zero value. See decodeChunk.
			if cv, ok := decodeChunk(&hdrs, file, k[len(prefix):], v); ok {
				out = append(out, cv)
			}
		}
		return nil
	})
	return out, err
}

// ForEachChunk calls fn for every stored chunk across all files. The scan order
// is bbolt key order (grouped by path). fn must not retain the chunk's vector
// slice beyond the call.
//
// The walk's size is not known before it starts — that is what a walk is — so its
// headers come from fixed blocks rather than from one exactly-sized array. A chunk
// fn retained anyway would pin one block, headerBlock headers and no more; see
// headerArena.
func (st *Store) ForEachChunk(fn func(c document.Chunk)) error {
	return st.db.View(func(tx *bolt.Tx) error {
		cb := tx.Bucket([]byte(chunksBucket))
		if cb == nil {
			return nil
		}
		hdrs := headerArena{block: headerBlock}
		// The walk is in key order, so a file's records are contiguous: one
		// reference is built when the walk crosses into a file's key group and
		// every chunk of that file shares it. This is also where the path STRING
		// is made, so it too is one per file now — the walk used to allocate it
		// per record.
		var file *document.FileRef
		var group []byte
		return cb.ForEach(func(k, v []byte) error {
			i := bytes.IndexByte(k, chunkKeySep)
			if i < 0 || len(k) < i+1+4 {
				return nil
			}
			if file == nil || !bytes.Equal(k[:i], group) {
				group = append(group[:0], k[:i]...)
				file = document.NewFileRef(string(k[:i]))
			}
			cv, ok := decodeChunk(&hdrs, file, k[i+1:], v)
			if !ok {
				return nil
			}
			fn(cv)
			return nil
		})
	})
}

// FilePaths returns the set of file paths that have any stored chunk/filemeta.
func (st *Store) FilePaths() (map[string]bool, error) {
	out := make(map[string]bool)
	err := st.db.View(func(tx *bolt.Tx) error {
		fb := tx.Bucket([]byte(filemetaBucket))
		if fb == nil {
			return nil
		}
		return fb.ForEach(func(k, _ []byte) error {
			out[string(k)] = true
			return nil
		})
	})
	return out, err
}

// ChunkCount returns the total number of stored chunk vectors.
func (st *Store) ChunkCount() (int, error) {
	n := 0
	err := st.db.View(func(tx *bolt.Tx) error {
		cb := tx.Bucket([]byte(chunksBucket))
		if cb == nil {
			return nil
		}
		return cb.ForEach(func(_, _ []byte) error { n++; return nil })
	})
	return n, err
}

// PutMeta writes arbitrary _meta key/values (the storage layer's BuildConditions).
func (st *Store) PutMeta(kv map[string]string) error {
	return st.db.Update(func(tx *bolt.Tx) error {
		b, err := tx.CreateBucketIfNotExists([]byte(metaBucket))
		if err != nil {
			return err
		}
		for k, v := range kv {
			if err := b.Put([]byte(k), []byte(v)); err != nil {
				return err
			}
		}
		return nil
	})
}

// GetMeta reads a single _meta value ("" if absent).
func (st *Store) GetMeta(key string) (string, error) { return st.meta(key) }

// Model returns the stored model name.
func (st *Store) Model() (string, error) { return st.meta(MetaModel) }

// Dimensions returns the stored dimensions as a string.
func (st *Store) Dimensions() (string, error) { return st.meta(MetaDimensions) }

func (st *Store) meta(key string) (string, error) {
	var val string
	err := st.db.View(func(tx *bolt.Tx) error {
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

// The chunk record layout.
//
//	 0 ..  4   magic          uint32, chunkRecMagic
//	 4 ..  8   layout         uint32 big-endian, chunkRecLayout
//	 8 .. 12   StartLine      uint32 big-endian
//	12 .. 16   EndLine        uint32 big-endian
//	16 .. 20   StartByte      uint32 big-endian
//	20 .. 24   EndByte        uint32 big-endian
//	24 .. -8   the vector, float64 little-endian, one after another
//	-8 ..      the vector's NORM, float64 little-endian
//
// # The norm is stored
//
// It was settled when the embedder answered, it is a property of exactly these
// floats, and recomputing it at every read is the second traversal the 2026-08-13
// one-traversal work paid to remove. So it rides at the record's tail and a decoded
// chunk arrives with its vector complete. It sits AFTER the floats rather than in
// the header so the header's arithmetic — which the old-record test pins — is
// unchanged.
//
// # Why there is a magic, when the store already refuses an old schema
//
// Because the failure a widening invites is SILENT. The schema-2 layout had an
// 8-byte header and decode derived the vector's length from the record's length —
// n := (len(v) - 8) / 8 — so reading an old record with a 24-byte header would take two
// floats as line and byte spans, lose two dimensions, and hand back something that still
// looks exactly like a vector. Nothing downstream could tell: a cosine of the wrong
// vector is a number.
//
// Open already rejects a store whose schema_version is not CurrentSchemaVersion, so in
// the running system an old record is never reached. The magic is what makes that a
// property of the RECORD rather than of the path taken to it — the same reasoning the
// bigram store's rule applies, and the reason a decode that cannot prove what it is
// looking at refuses instead of guessing.
//
// # The layout word
//
// The word at bytes 4-8 was reserved — held zero — in the norm-less layout this
// unreleased branch briefly carried, and it exists precisely so the next field had
// somewhere to go. The norm is that field, and the word now says so: norm-bearing
// records write chunkRecLayout, and decode refuses anything else. A norm-less record
// is refused by the word rather than misread by the length, because BY LENGTH the two
// are indistinguishable — a trailing norm is 8 bytes, exactly one float, so a norm-less
// record of n+1 components has the same length as a norm-bearing record of n.
//
// The discrimination against schema-2 records is exact enough to state as a bound: an
// old record's first four bytes are its StartLine, big-endian, so a magic collision
// needs a document with 1,397,969,715 lines.
const (
	chunkRecMagic  = 0x53484B33 // "SHK3"
	chunkRecLayout = 1          // the norm-bearing layout; 0 was the norm-less reserved word
	chunkRecHeader = 24
)

func encodeChunk(c document.Chunk) []byte {
	vals := c.Vector().Values()
	span := c.Span()
	buf := make([]byte, chunkRecHeader+len(vals)*8+8)
	binary.BigEndian.PutUint32(buf[0:], chunkRecMagic)
	binary.BigEndian.PutUint32(buf[4:], chunkRecLayout)
	binary.BigEndian.PutUint32(buf[8:], uint32(span.StartLine))
	binary.BigEndian.PutUint32(buf[12:], uint32(span.EndLine))
	binary.BigEndian.PutUint32(buf[16:], uint32(span.StartByte))
	binary.BigEndian.PutUint32(buf[20:], uint32(span.EndByte))
	for i, f := range vals {
		binary.LittleEndian.PutUint64(buf[chunkRecHeader+i*8:], math.Float64bits(f))
	}
	binary.LittleEndian.PutUint64(buf[chunkRecHeader+len(vals)*8:], math.Float64bits(c.Vector().Norm()))
	return buf
}

// decodeChunk reads one record into a complete document.Chunk, or reports that it
// will not. The file is the caller's per-file reference — a reference exists once
// per FILE, so the per-record loops (FileChunks, ForEachChunk) build it at their
// file boundary and every record of the file decodes into a chunk sharing it.
//
// A false is returned for anything it cannot prove is a record of this format: too
// short, wrong magic, wrong layout word, a payload that is not a whole number of
// float64s, or a stored vector/norm the constructors refuse. Every caller SKIPS such
// a record rather than substituting a zero value, because a chunk with no vector is
// not a chunk and a search must not rank one.
//
// The norm is READ, not recomputed — vector.Decoded is the constructor that carries
// a stored norm through, and this function is its one caller in the repository.
//
// # Where the header comes from
//
// From the caller's batch, not from this record. vector.Decoded is small enough to
// inline, so the header it returns lives in this frame; it is COPIED into a slot of
// the arena the batch allocated, and the chunk carries a pointer to that slot. The
// values slice is not copied — the header in the arena points at the very array
// decoded above, which is what keeps "vectors are shared, never copied" true through
// the batching.
func decodeChunk(a *headerArena, file *document.FileRef, ordBytes, v []byte) (document.Chunk, bool) {
	ordinal := 0
	if len(ordBytes) >= 4 {
		ordinal = int(binary.BigEndian.Uint32(ordBytes))
	}
	if len(v) < chunkRecHeader+16 || // at least one component plus the norm
		binary.BigEndian.Uint32(v[0:]) != chunkRecMagic ||
		binary.BigEndian.Uint32(v[4:]) != chunkRecLayout ||
		(len(v)-chunkRecHeader)%8 != 0 {
		return document.Chunk{}, false
	}
	span := document.Span{
		StartLine: int(binary.BigEndian.Uint32(v[8:])),
		EndLine:   int(binary.BigEndian.Uint32(v[12:])),
		StartByte: int(binary.BigEndian.Uint32(v[16:])),
		EndByte:   int(binary.BigEndian.Uint32(v[20:])),
	}
	n := (len(v)-chunkRecHeader)/8 - 1
	vals := make([]float64, n)
	for i := range vals {
		vals[i] = math.Float64frombits(binary.LittleEndian.Uint64(v[chunkRecHeader+i*8:]))
	}
	norm := math.Float64frombits(binary.LittleEndian.Uint64(v[chunkRecHeader+n*8:]))
	ev, err := vector.Decoded(vals, norm)
	if err != nil {
		return document.Chunk{}, false
	}
	hdr := a.take()
	*hdr = *ev
	// No text: a record holds a span and a vector and no words. What comes out of
	// here is a RECORD, and a retrieval that offers one as a candidate builds it again
	// with the text it read (see document.Chunk's text field).
	ch, err := document.NewStoredChunk(file, ordinal, span, hdr, "")
	if err != nil {
		return document.Chunk{}, false
	}
	return ch, true
}

// normalizePath is document.NormalizePath, as of 2026-08-28. The rule was declared three
// times — here, in internal/storage/index and in internal/storage/vectorindex — byte for
// byte identical and unexported in each, because a path key that differs only in a leading
// slash is a second entry for one document in all three stores. It is one rule and now one
// declaration; this stays as a local name so the call sites read as they did.
