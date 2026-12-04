// Package catalog is the per-project cache of the files Shoka manages, backed by
// a single bbolt database at <base_dir>/<namespace>/@<project>.project.db (one per
// project, kept open for the server's lifetime).
//
// The catalog records, for every Shoka-managed file, its etag, size, and
// modification time. It exists to make list_files fast and to exclude
// working-tree noise (.DS_Store, .claude/, anything Shoka did not write). It is
// a cache derived from git, disposable, and rebuilt automatically when missing
// or unreadable. One invariant governs it: if the catalog records a path, the
// working tree must contain content at that path (see the 2026-05-30 catalog
// design log and implementation directive).
//
// Bucket layout (bbolt buckets are flat/top-level; the path hierarchy is encoded
// in bucket names): one bucket per directory, named by the directory's absolute
// path with a leading slash — root is "/", a subdirectory is "/directives" or
// "/reports/progress". Within each bucket, file entries are stored as
// key=filename (no path prefix), value=JSON-encoded FileEntry. Subdirectory
// existence is implied by the existence of the corresponding bucket; there are
// no marker keys. One special top-level bucket, "_meta", holds the meta rows
// (the leading underscore avoids collision with a directory literally named
// "meta", whose bucket would be "/meta"). A second special bucket,
// "_commit_times", records each live path's last landed commit instant (the
// 2026-08-15 record-the-commit-time directive); the leading underscore marks a
// non-directory bucket, and every walker that iterates directory buckets skips
// "_"-prefixed names.
package catalog

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	bolt "go.etcd.io/bbolt"

	"github.com/sopranoworks/shoka/pkg/document"
)

// FileEntry is what the catalog stores for each managed file.
type FileEntry struct {
	Etag       string    `json:"etag"`
	Size       int64     `json:"size"`
	ModifiedAt time.Time `json:"modified_at"` // RFC3339Nano UTC when serialised
}

// MetaKey constants — fields stored in the meta bucket.
const (
	MetaSchemaVersion = "schema_version" // "1" for this directive's release
	MetaCreatedAt     = "created_at"     // RFC3339Nano UTC
	MetaNamespace     = "namespace"
	MetaProjectName   = "project_name"
	MetaState         = "state" // last-known state; not authoritative at runtime
	// MetaCommitTimesComplete is the commit-times completeness marker: its
	// PRESENCE (any value) means the _commit_times bucket covers the whole
	// history up to when the marker was set, and the commit-land hook maintains
	// it from there — so a MISSING key under a present marker is the fact "this
	// path has no landed commit", not an unknown. Absent on catalogs written
	// before the record existed (and on every rebuild, which creates a fresh
	// db); the reader backfills from git and sets it. The absence statement is
	// a bucket miss, never a sentinel value.
	MetaCommitTimesComplete = "commit_times_complete"
)

// CurrentSchemaVersion is the schema version this build writes and requires.
const CurrentSchemaVersion = "1"

const (
	metaBucket        = "_meta"
	commitTimesBucket = "_commit_times"
	rootBucket        = "/"
)

// isDirectoryBucket reports whether a top-level bucket name denotes a
// directory (they all start with "/"); the "_"-prefixed special buckets
// (_meta, _commit_times) are not directories and every directory walker
// skips them through this predicate.
func isDirectoryBucket(name string) bool {
	return strings.HasPrefix(name, "/")
}

// Errors returned by the package.
var (
	ErrNotFound       = errors.New("catalog: file not found")
	ErrSchemaMismatch = errors.New("catalog: schema version mismatch")
	ErrCorrupt        = errors.New("catalog: corrupt")
)

// Catalog is the per-project catalog handle. One per project, kept open for the
// server's lifetime. Safe for concurrent use; bbolt's transaction model
// serialises writes and allows concurrent reads.
type Catalog struct {
	db       *bolt.DB
	path     string
	decoding func() // test hook: a listing is about to decode a record; nil in service
}

// Open opens the catalog at path. Returns ErrNotFound if the file does not
// exist (the caller decides whether to rebuild). Returns ErrSchemaMismatch if
// the file exists but its schema_version is not CurrentSchemaVersion. Other
// errors (corrupt file, permission, lock timeout, etc.) wrap the underlying
// bbolt error.
func Open(path string) (*Catalog, error) {
	if _, err := os.Stat(path); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	db, err := bolt.Open(path, 0o600, &bolt.Options{Timeout: 1 * time.Second})
	if err != nil {
		// A file that is not a valid bbolt database (e.g. arbitrary garbage, a
		// truncated or version-mismatched DB) is a corruption to be rebuilt from
		// git, distinct from a lock timeout or permission error (unreadable).
		if errors.Is(err, bolt.ErrInvalid) ||
			errors.Is(err, bolt.ErrVersionMismatch) ||
			errors.Is(err, bolt.ErrChecksum) {
			return nil, fmt.Errorf("%w: %v", ErrCorrupt, err)
		}
		return nil, fmt.Errorf("catalog: open %s: %w", path, err)
	}
	c := &Catalog{db: db, path: path}
	sv, err := c.Meta(MetaSchemaVersion)
	if err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("%w: reading schema version: %v", ErrCorrupt, err)
	}
	if sv != CurrentSchemaVersion {
		_ = db.Close()
		return nil, ErrSchemaMismatch
	}
	return c, nil
}

// Create creates a new empty catalog at path. Fails if the file already exists;
// the caller must remove (or rename) the existing file first. namespace and
// projectName populate the meta bucket; created_at is set to time.Now().UTC().
func Create(path, namespace, projectName string) (*Catalog, error) {
	if _, err := os.Stat(path); err == nil {
		return nil, fmt.Errorf("catalog: file already exists: %s", path)
	} else if !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, fmt.Errorf("catalog: create parent dir: %w", err)
	}
	db, err := bolt.Open(path, 0o600, &bolt.Options{Timeout: 1 * time.Second})
	if err != nil {
		return nil, fmt.Errorf("catalog: create %s: %w", path, err)
	}
	c := &Catalog{db: db, path: path}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	err = db.Update(func(tx *bolt.Tx) error {
		if _, err := tx.CreateBucketIfNotExists([]byte(rootBucket)); err != nil {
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
			{MetaState, "healthy"},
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
		return nil, fmt.Errorf("catalog: initialise %s: %w", path, err)
	}
	return c, nil
}

// Close closes the underlying bbolt DB.
func (c *Catalog) Close() error {
	if c == nil || c.db == nil {
		return nil
	}
	return c.db.Close()
}

// Path returns the catalog's filesystem path (useful for logging).
func (c *Catalog) Path() string { return c.path }

// PutFile inserts or updates a file entry at the given path. The path is
// normalised to forward-slash form (no leading "/"). Intermediate directory
// buckets are created as needed.
func (c *Catalog) PutFile(p string, entry FileEntry) error {
	np := document.NormalizePath(p)
	if np == "" {
		return fmt.Errorf("catalog: cannot put a file at an empty path")
	}
	dir, file := splitDirFile(np)
	val, err := json.Marshal(entry)
	if err != nil {
		return fmt.Errorf("catalog: encode entry: %w", err)
	}
	return c.db.Update(func(tx *bolt.Tx) error {
		b, err := ensureBuckets(tx, dir)
		if err != nil {
			return err
		}
		return b.Put([]byte(file), val)
	})
}

// DeleteFile removes a file entry. Returns nil if the entry did not exist; the
// operation is idempotent. Also removes any now-empty parent directory buckets
// (recursive cleanup), never the root bucket.
func (c *Catalog) DeleteFile(p string) error {
	np := document.NormalizePath(p)
	if np == "" {
		return nil
	}
	dir, file := splitDirFile(np)
	return c.db.Update(func(tx *bolt.Tx) error {
		b := tx.Bucket([]byte(bucketName(dir)))
		if b == nil {
			return nil
		}
		if err := b.Delete([]byte(file)); err != nil {
			return err
		}
		return cleanupEmptyBuckets(tx, dir)
	})
}

// GetFile returns the entry at path, or false if not present.
func (c *Catalog) GetFile(p string) (FileEntry, bool, error) {
	var entry FileEntry
	np := document.NormalizePath(p)
	if np == "" {
		return entry, false, nil
	}
	dir, file := splitDirFile(np)
	found := false
	err := c.db.View(func(tx *bolt.Tx) error {
		b := tx.Bucket([]byte(bucketName(dir)))
		if b == nil {
			return nil
		}
		v := b.Get([]byte(file))
		if v == nil {
			return nil
		}
		found = true
		return json.Unmarshal(v, &entry)
	})
	if err != nil {
		return FileEntry{}, false, err
	}
	return entry, found, nil
}

// HasFile is GetFile without returning the entry. Used by read_file's ENOENT
// path to detect invariant violations.
func (c *Catalog) HasFile(p string) (bool, error) {
	_, ok, err := c.GetFile(p)
	return ok, err
}

// ListEntry is a file returned by List, with its catalog data.
type ListEntry struct {
	Name  string    // last path segment (no leading directory)
	Entry FileEntry // file's data
}

// List returns the direct children of the given directory path. path is the
// directory ("" = root, "directives" = directives directory). Returns the file
// entries and the immediate subdirectory names (without trailing slash), each
// sorted ascending. Returns an empty result (no error) if the directory does
// not exist.
func (c *Catalog) List(p string) (files []ListEntry, subdirs []string, err error) {
	dir := document.NormalizePath(p)
	bn := bucketName(dir)
	files = []ListEntry{}
	subdirs = []string{}
	childPrefix := bn
	if bn != rootBucket {
		childPrefix = bn + "/"
	}
	// Read, release, then decode: an open read transaction holds up a write that has to grow
	// the file, so it lasts for the copying out of the directory and no longer.
	type record struct {
		name  string
		value []byte
	}
	var records []record
	err = c.db.View(func(tx *bolt.Tx) error {
		if b := tx.Bucket([]byte(bn)); b != nil {
			cur := b.Cursor()
			for k, v := cur.First(); k != nil; k, v = cur.Next() {
				if v == nil {
					continue
				}
				records = append(records, record{string(k), bytes.Clone(v)})
			}
		}
		return tx.ForEach(func(name []byte, _ *bolt.Bucket) error {
			n := string(name)
			if n == metaBucket || n == bn {
				return nil
			}
			if !strings.HasPrefix(n, childPrefix) {
				return nil
			}
			rem := n[len(childPrefix):]
			if rem == "" || strings.Contains(rem, "/") {
				return nil // not an immediate child
			}
			subdirs = append(subdirs, rem)
			return nil
		})
	})
	if err != nil {
		return nil, nil, err
	}
	for _, r := range records {
		if c.decoding != nil {
			c.decoding()
		}
		var e FileEntry
		if uerr := json.Unmarshal(r.value, &e); uerr != nil {
			return nil, nil, uerr
		}
		files = append(files, ListEntry{Name: r.name, Entry: e})
	}
	sort.Slice(files, func(i, j int) bool { return files[i].Name < files[j].Name })
	sort.Strings(subdirs)
	return files, subdirs, nil
}

// Meta returns a meta-bucket value. Returns "" if unset.
func (c *Catalog) Meta(key string) (string, error) {
	var val string
	err := c.db.View(func(tx *bolt.Tx) error {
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
func (c *Catalog) SetMeta(key, value string) error {
	return c.db.Update(func(tx *bolt.Tx) error {
		b, err := tx.CreateBucketIfNotExists([]byte(metaBucket))
		if err != nil {
			return err
		}
		return b.Put([]byte(key), []byte(value))
	})
}

// --- commit times ------------------------------------------------------------
//
// The _commit_times bucket records, per live path, the instant of the last
// landed commit that changed it — the fact the librarian's recency signal used
// to walk git history for on every search. It is written by the commit-land
// funnel (the walworker), NOT by the write-API path that maintains FileEntry:
// the instant does not exist until the commit lands, and keeping the two
// writers in separate buckets keeps them out of each other's values. Keys are
// normalised within-project paths; values are RFC3339Nano UTC. Absence is a
// bucket miss read against MetaCommitTimesComplete — see that key's doc.

// commitTimeFormat serialises a commit instant. Nanosecond precision because
// the fact is a comparator input (the same-day recency tie-break), and two
// commits in one second must not collapse into a tie the git objects do not
// have.
const commitTimeFormat = time.RFC3339Nano

// PutCommitTime records p's last landed commit instant, overwriting any
// previous record (a newer commit supersedes).
func (c *Catalog) PutCommitTime(p string, t time.Time) error {
	np := document.NormalizePath(p)
	if np == "" {
		return fmt.Errorf("catalog: cannot record a commit time at an empty path")
	}
	return c.db.Update(func(tx *bolt.Tx) error {
		b, err := tx.CreateBucketIfNotExists([]byte(commitTimesBucket))
		if err != nil {
			return err
		}
		return b.Put([]byte(np), []byte(t.UTC().Format(commitTimeFormat)))
	})
}

// DropCommitTime removes p's record (the path was deleted, or was a move
// source). Idempotent.
func (c *Catalog) DropCommitTime(p string) error {
	np := document.NormalizePath(p)
	if np == "" {
		return nil
	}
	return c.db.Update(func(tx *bolt.Tx) error {
		b := tx.Bucket([]byte(commitTimesBucket))
		if b == nil {
			return nil
		}
		return b.Delete([]byte(np))
	})
}

// CommitTimes answers each requested path with its recorded instant — one
// point read per path, no scan. Paths without a record are absent from the
// result; under a present MetaCommitTimesComplete marker that absence IS the
// answer "no landed commit". An unparseable stored value is an error, so a
// corrupt record degrades to the caller's slow-but-correct fallback rather
// than silently reading as "no commit".
func (c *Catalog) CommitTimes(paths []string) (map[string]time.Time, error) {
	out := make(map[string]time.Time, len(paths))
	err := c.db.View(func(tx *bolt.Tx) error {
		b := tx.Bucket([]byte(commitTimesBucket))
		if b == nil {
			return nil
		}
		for _, p := range paths {
			np := document.NormalizePath(p)
			if np == "" {
				continue
			}
			v := b.Get([]byte(np))
			if v == nil {
				continue
			}
			t, perr := time.Parse(commitTimeFormat, string(v))
			if perr != nil {
				return fmt.Errorf("catalog: corrupt commit time for %q: %w", np, perr)
			}
			out[p] = t
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// CommitTimeIfComplete is ONE path's recorded instant, read in ONE transaction, and only
// when the record is known to cover the whole project.
//
// It is CommitTimes for a caller that wants a single path and cannot afford three
// transactions to get it (the marker, then the value) — the search's tie-break asks this
// once per document whose NAME cannot place it, so its fixed cost is paid per document
// rather than per project. The marker and the value are read under the same read
// transaction, so the pair cannot be seen half-updated.
//
// complete=false means the record is not known to cover everything and the caller must
// take the slow route (backfill, or the history walk); it is NOT "this path has no
// commit". Under complete=true a bucket miss IS that answer, exactly as it is for
// CommitTimes.
func (c *Catalog) CommitTimeIfComplete(p string) (t time.Time, found, complete bool, err error) {
	np := document.NormalizePath(p)
	if np == "" {
		return time.Time{}, false, false, nil
	}
	err = c.db.View(func(tx *bolt.Tx) error {
		meta := tx.Bucket([]byte(metaBucket))
		if meta == nil || len(meta.Get([]byte(MetaCommitTimesComplete))) == 0 {
			return nil
		}
		complete = true
		b := tx.Bucket([]byte(commitTimesBucket))
		if b == nil {
			return nil
		}
		v := b.Get([]byte(np))
		if v == nil {
			return nil
		}
		parsed, perr := time.Parse(commitTimeFormat, string(v))
		if perr != nil {
			return fmt.Errorf("catalog: corrupt commit time for %q: %w", np, perr)
		}
		t, found = parsed, true
		return nil
	})
	if err != nil {
		return time.Time{}, false, false, err
	}
	return t, found, complete, nil
}

// CommitTimesComplete reports whether the completeness marker is present.
func (c *Catalog) CommitTimesComplete() (bool, error) {
	v, err := c.Meta(MetaCommitTimesComplete)
	return v != "", err
}

// metaCommitTimesForgotten counts how often the record has been dropped: what tells a backfill
// that was walking the history meanwhile that its walk is of the history before.
const metaCommitTimesForgotten = "commit_times_forgotten"

// commitTimesPerTx is how many records a backfill puts in one write transaction. The catalog
// takes one writer at a time, so this is what a write to a file of the project can wait behind.
const commitTimesPerTx = 256

// ErrCommitTimesForgotten is BackfillCommitTimes' refusal of a walk made before the record was
// last dropped.
var ErrCommitTimesForgotten = errors.New("catalog: the commit times were dropped while the history was walked")

// CommitTimesForgotten is asked before a history walk, and handed to BackfillCommitTimes.
func (c *Catalog) CommitTimesForgotten() (uint64, error) {
	var n uint64
	err := c.db.View(func(tx *bolt.Tx) error {
		n = forgotten(tx)
		return nil
	})
	return n, err
}

func forgotten(tx *bolt.Tx) uint64 {
	meta := tx.Bucket([]byte(metaBucket))
	if meta == nil {
		return 0
	}
	n, _ := strconv.ParseUint(string(meta.Get([]byte(metaCommitTimesForgotten))), 10, 64)
	return n
}

// BackfillCommitTimes writes the history-derived record set and then the
// completeness marker, a bounded number of records to a transaction, so a write
// to the project waits for one of those and not for the whole set. A reader sees
// the unmarked state, which it does not read the record under, until the marker:
// never a marker over half a backfill. Each put is if-absent: a commit that lands
// while the history walk runs stamps its own (newer) record, and the backfill's
// older first-sighting must not overwrite it. since is what CommitTimesForgotten
// answered before the walk: where the record has been dropped from then on,
// nothing more is written and nothing is marked.
func (c *Catalog) BackfillCommitTimes(times map[string]time.Time, since uint64) error {
	paths := make([]string, 0, len(times))
	for p := range times {
		paths = append(paths, p)
	}
	for {
		n := min(len(paths), commitTimesPerTx)
		some, rest := paths[:n], paths[n:]
		if err := c.db.Update(func(tx *bolt.Tx) error {
			if forgotten(tx) != since {
				return ErrCommitTimesForgotten
			}
			b, err := tx.CreateBucketIfNotExists([]byte(commitTimesBucket))
			if err != nil {
				return err
			}
			for _, p := range some {
				np := document.NormalizePath(p)
				if np == "" || b.Get([]byte(np)) != nil {
					continue // a landed commit already stamped a newer value
				}
				if err := b.Put([]byte(np), []byte(times[p].UTC().Format(commitTimeFormat))); err != nil {
					return err
				}
			}
			if len(rest) > 0 {
				return nil
			}
			meta, err := tx.CreateBucketIfNotExists([]byte(metaBucket))
			if err != nil {
				return err
			}
			return meta.Put([]byte(MetaCommitTimesComplete), []byte("1"))
		}); err != nil {
			return err
		}
		if len(rest) == 0 {
			return nil
		}
		paths = rest
	}
}

// Paths returns every file path the catalog records. It reads keys only: what is recorded under
// each is read when that file is looked at.
func (c *Catalog) Paths() ([]string, error) {
	var out []string
	err := c.db.View(func(tx *bolt.Tx) error {
		return tx.ForEach(func(name []byte, b *bolt.Bucket) error {
			n := string(name)
			if !isDirectoryBucket(n) {
				return nil
			}
			dir := strings.TrimPrefix(n, "/")
			return b.ForEach(func(k, v []byte) error {
				if v == nil {
					return nil
				}
				rel := string(k)
				if dir != "" {
					rel = dir + "/" + rel
				}
				out = append(out, rel)
				return nil
			})
		})
	})
	return out, err
}

// metaRebuilding marks a catalog that does not yet record every file: it was started empty over
// a repository with a history, or its rebuild was begun and not finished.
const metaRebuilding = "rebuilding"

// SetRebuilding sets or clears the mark.
func (c *Catalog) SetRebuilding(on bool) error {
	v := ""
	if on {
		v = "1"
	}
	return c.SetMeta(metaRebuilding, v)
}

// Rebuilding reports whether the mark is set.
func (c *Catalog) Rebuilding() (bool, error) {
	v, err := c.Meta(metaRebuilding)
	return v != "", err
}

// ForgetCommitTimes drops the record of when each path last landed, and its completeness mark:
// for a history that moved without Shoka. The next reader of the record derives it again.
func (c *Catalog) ForgetCommitTimes() error {
	return c.db.Update(func(tx *bolt.Tx) error {
		if tx.Bucket([]byte(commitTimesBucket)) != nil {
			if err := tx.DeleteBucket([]byte(commitTimesBucket)); err != nil {
				return err
			}
			if _, err := tx.CreateBucket([]byte(commitTimesBucket)); err != nil {
				return err
			}
		}
		meta, err := tx.CreateBucketIfNotExists([]byte(metaBucket))
		if err != nil {
			return err
		}
		if err := meta.Put([]byte(metaCommitTimesForgotten), []byte(strconv.FormatUint(forgotten(tx)+1, 10))); err != nil {
			return err
		}
		return meta.Delete([]byte(MetaCommitTimesComplete))
	})
}

// InvariantViolation describes a single inconsistency between the catalog and a
// working tree. Returned by VerifyInvariant.
type InvariantViolation struct {
	Path string
	Kind string // "missing_from_working_tree" | "etag_mismatch"
	Want string // catalog etag (for etag_mismatch)
	Got  string // working-tree etag (for etag_mismatch)
}

// VerifyInvariant walks the catalog and checks every entry against the working
// tree at workingTreeRoot. Returns violations (empty slice if everything is
// consistent). It holds one read of the whole catalog while it compares, so the server
// does not use it; tests do.
func (c *Catalog) VerifyInvariant(workingTreeRoot string) ([]InvariantViolation, error) {
	violations := []InvariantViolation{}
	err := c.db.View(func(tx *bolt.Tx) error {
		return tx.ForEach(func(name []byte, b *bolt.Bucket) error {
			n := string(name)
			if !isDirectoryBucket(n) {
				return nil
			}
			dir := strings.TrimPrefix(n, "/")
			return b.ForEach(func(k, v []byte) error {
				if v == nil {
					return nil
				}
				var e FileEntry
				if uerr := json.Unmarshal(v, &e); uerr != nil {
					return uerr
				}
				rel := string(k)
				if dir != "" {
					rel = dir + "/" + string(k)
				}
				full := filepath.Join(workingTreeRoot, filepath.FromSlash(rel))
				data, rerr := os.ReadFile(full)
				if rerr != nil {
					if errors.Is(rerr, fs.ErrNotExist) {
						violations = append(violations, InvariantViolation{
							Path: rel, Kind: "missing_from_working_tree",
						})
						return nil
					}
					return rerr
				}
				if got := sha256Hex(data); got != e.Etag {
					violations = append(violations, InvariantViolation{
						Path: rel, Kind: "etag_mismatch", Want: e.Etag, Got: got,
					})
				}
				return nil
			})
		})
	})
	if err != nil {
		return nil, err
	}
	return violations, nil
}

// Stats reports aggregate counts for metrics.
type Stats struct {
	FileCount int
	DirCount  int // count of distinct directory buckets (includes the root)
	SchemaVer string
}

// Stats returns aggregate counts.
func (c *Catalog) Stats() (Stats, error) {
	var st Stats
	err := c.db.View(func(tx *bolt.Tx) error {
		return tx.ForEach(func(name []byte, b *bolt.Bucket) error {
			if !isDirectoryBucket(string(name)) {
				return nil
			}
			st.DirCount++
			cur := b.Cursor()
			for k, v := cur.First(); k != nil; k, v = cur.Next() {
				if v != nil {
					st.FileCount++
				}
			}
			return nil
		})
	})
	if err != nil {
		return Stats{}, err
	}
	sv, err := c.Meta(MetaSchemaVersion)
	if err != nil {
		return Stats{}, err
	}
	st.SchemaVer = sv
	return st, nil
}

// --- internal helpers -------------------------------------------------------

// normalizePath is document.NormalizePath, as of 2026-08-28. The rule was declared three
// times — here, in internal/storage/index and in internal/storage/vectorindex — byte for
// byte identical and unexported in each, because a path key that differs only in a leading
// slash is a second entry for one document in all three stores. It is one rule and now one
// declaration; this stays as a local name so the call sites read as they did.

// splitDirFile splits a normalised path into its directory (normalised, no
// leading slash, "" for root) and final segment.
func splitDirFile(np string) (dir, file string) {
	if i := strings.LastIndex(np, "/"); i >= 0 {
		return np[:i], np[i+1:]
	}
	return "", np
}

// bucketName maps a normalised directory path to its bucket name: "" -> "/",
// "reports/progress" -> "/reports/progress".
func bucketName(dir string) string {
	if dir == "" {
		return rootBucket
	}
	return "/" + dir
}

// ensureBuckets creates the root bucket and every ancestor bucket for dir,
// returning the bucket for dir itself.
func ensureBuckets(tx *bolt.Tx, dir string) (*bolt.Bucket, error) {
	root, err := tx.CreateBucketIfNotExists([]byte(rootBucket))
	if err != nil {
		return nil, err
	}
	if dir == "" {
		return root, nil
	}
	var b *bolt.Bucket = root
	cum := ""
	for _, seg := range strings.Split(dir, "/") {
		cum += "/" + seg
		b, err = tx.CreateBucketIfNotExists([]byte(cum))
		if err != nil {
			return nil, err
		}
	}
	return b, nil
}

// cleanupEmptyBuckets deletes dir's bucket and walks up its ancestors, deleting
// each that has become empty (no file keys and no descendant directory
// buckets). The root bucket is never deleted.
func cleanupEmptyBuckets(tx *bolt.Tx, dir string) error {
	for dir != "" {
		bn := bucketName(dir)
		if b := tx.Bucket([]byte(bn)); b != nil {
			if bucketHasKeys(b) || hasDescendantBuckets(tx, bn) {
				return nil // not empty; stop climbing
			}
			if err := tx.DeleteBucket([]byte(bn)); err != nil {
				return err
			}
		}
		if i := strings.LastIndex(dir, "/"); i >= 0 {
			dir = dir[:i]
		} else {
			dir = ""
		}
	}
	return nil
}

func bucketHasKeys(b *bolt.Bucket) bool {
	k, _ := b.Cursor().First()
	return k != nil
}

func hasDescendantBuckets(tx *bolt.Tx, bn string) bool {
	prefix := bn + "/"
	found := false
	_ = tx.ForEach(func(name []byte, _ *bolt.Bucket) error {
		if strings.HasPrefix(string(name), prefix) {
			found = true
		}
		return nil
	})
	return found
}

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}
