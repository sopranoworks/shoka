// Package wal is Shoka's persistent write-ahead log. Every write/delete that has
// landed on the working tree (layer 1) is appended here (layer 2) before the
// background worker commits it to git (layer 3). The WAL is what makes the file
// system and git safely asynchronous: if Shoka crashes between writing a file
// and committing it, the entry survives and the worker resumes on restart.
//
// On-disk layout (rooted at <base_dir>/.shoka/wal/):
//
//	<base_dir>/.shoka/wal/0000000000000001.json   one file per pending entry
//	<base_dir>/.shoka/wal/.tmp/                    staging for atomic rename
//	<base_dir>/.shoka/wal-corrupted/               quarantined integrity failures
//
// One file per entry (rather than one appended log) is trivially robust to
// crashes (atomic os.Rename, no partial-line problem), observable (ls), and
// garbage-collected (delete the file). Every field is always present and the
// format is uniform across write and delete.
package wal

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Entry is a single WAL record. Content is the decoded bytes; the on-disk form
// stores it base64-encoded. Version is the SHA-256 hex of Content (not a git
// hash). For a delete, Content is empty, Size is 0, and Version is the SHA-256
// of the empty byte slice.
type Entry struct {
	Seq       uint64
	Ts        time.Time
	Namespace string
	Project   string
	Path      string
	Op        string // "write", "delete", or "move"
	Version   string // sha256 hex of content
	Size      int64
	Content   []byte

	// MoveFrom is the source path of an Op=="move" entry; Path is then the
	// destination. Content carries the moved file's (unchanged) bytes so the
	// destination git blob is rebuilt from the WAL — its hash equals the source's
	// last-committed blob, which is what makes `git log --follow` detect the
	// rename. Empty for write/delete. (move-file directive, backlog B-24.)
	MoveFrom string

	// Aux carries additional file writes committed atomically *with* this entry,
	// in the same single git commit — used by "move" to bundle the internal
	// markdown link rewrites alongside the rename. Each AuxFile is integrity-
	// checked independently (its own Size+Version), exactly like the primary
	// Content payload. Empty for write/delete and for a move with no incoming
	// links. (move-file directive §1.4.)
	Aux []AuxFile

	// Commit-author identity (the 2026-06-01 identity-config directive). Carried
	// here because the commit is produced asynchronously by the WAL worker, so
	// the identity must survive a restart mid-drain. Empty on entries written
	// before identity existed; the worker fills those from the configured
	// default. PROVISIONAL — see internal/identity (backlog B-28).
	UserName  string
	UserEmail string
	AgentName string
	WorkerID  string

	// AuthorIsUser records that the git Author should be the owning user rather
	// than the agent (the web /ws/ui SAVE_FILE path). Carried here so the async
	// commit worker honours it after a restart. Defaults to false (agent-author),
	// so entries written before this field decode to today's behaviour.
	AuthorIsUser bool

	// Subject is an optional commit-subject override. Empty (the default for every
	// existing write path) yields commitEntry's per-op default ("Update <path>" etc.),
	// so entries written before this field decode to today's behaviour. Set by
	// restore_file_at_version so a restore commit identifies its source version and
	// history is self-explanatory. It is metadata only — it does not affect the
	// content-integrity invariant (Size/Version cover Content) nor the machine-readable
	// Shoka-Op trailer that classifies delete-vs-move.
	Subject string
}

// AuxFile is one secondary file write bundled into the same atomic commit as its
// parent Entry (the "move" op uses it for internal-link rewrites). Size and
// Version mirror the parent's content-integrity contract: Size == len(Content)
// and Version == sha256hex(Content), validated on read so a corrupt aux payload
// is quarantined exactly like a corrupt primary payload. Append fills Size and
// Version from Content, so callers set only Path and Content.
type AuxFile struct {
	Path    string
	Content []byte
	Size    int64
	Version string // sha256 hex of Content
}

// EntryHead is an entry's metadata without its content, used by the dispatcher.
type EntryHead struct {
	Seq, Size                             int64
	Ts                                    time.Time
	Namespace, Project, Path, Op, Version string
	// MoveFrom is the path a move takes the file from.
	MoveFrom string
}

// wireEntry is the exact on-disk JSON shape. seq is a 16-hex string; ts is
// RFC3339Nano; content is base64. Every field is always emitted.
type wireEntry struct {
	Seq        string `json:"seq"`
	Ts         string `json:"ts"`
	Namespace  string `json:"namespace"`
	Project    string `json:"project"`
	Path       string `json:"path"`
	Op         string `json:"op"`
	Version    string `json:"version"`
	Size       int64  `json:"size"`
	ContentB64 string `json:"content_b64"`
	// Identity fields, omitempty so older entries (and the integrity invariant)
	// are unaffected; absent fields decode to "" and the worker defaults them.
	UserName     string `json:"user_name,omitempty"`
	UserEmail    string `json:"user_email,omitempty"`
	AgentName    string `json:"agent_name,omitempty"`
	WorkerID     string `json:"worker_id,omitempty"`
	AuthorIsUser bool   `json:"author_is_user,omitempty"`
	// Move fields, omitempty so write/delete entries are byte-identical to before.
	MoveFrom string    `json:"move_from,omitempty"`
	Aux      []wireAux `json:"aux,omitempty"`
	// Subject is the optional commit-subject override, omitempty so entries that
	// do not set it are byte-identical to before and older entries decode to "".
	Subject string `json:"subject,omitempty"`
}

// wireAux is one AuxFile's on-disk JSON shape: base64 content plus its own
// size+sha, so the integrity check covers each aux payload independently.
type wireAux struct {
	Path       string `json:"path"`
	ContentB64 string `json:"content_b64"`
	Size       int64  `json:"size"`
	Version    string `json:"version"`
}

// Log is an open write-ahead log. It is safe for concurrent use.
type Log struct {
	dir          string // <base_dir>/.shoka/wal
	tmpDir       string // <base_dir>/.shoka/wal/.tmp
	corruptedDir string // <base_dir>/.shoka/wal-corrupted

	// lock-scope: store, memory
	mu           sync.Mutex
	nextSeq      uint64
	pending      map[uint64]EntryHead
	pendingBytes int64
	inProject    map[string]int // pending entries by namespace/project

	logger *slog.Logger
}

// Open opens (or creates) the WAL rooted at baseDir/.shoka/wal/. It scans
// existing entries to recover the next seq number and moves any integrity-failed
// entries to baseDir/.shoka/wal-corrupted/.
func Open(baseDir string) (*Log, error) {
	dir := filepath.Join(baseDir, ".shoka", "wal")
	l := &Log{
		dir:          dir,
		tmpDir:       filepath.Join(dir, ".tmp"),
		corruptedDir: filepath.Join(baseDir, ".shoka", "wal-corrupted"),
		nextSeq:      1,
		pending:      make(map[uint64]EntryHead),
		inProject:    make(map[string]int),
		logger:       slog.Default(),
	}
	if err := os.MkdirAll(l.tmpDir, 0o755); err != nil {
		return nil, fmt.Errorf("wal: create dir: %w", err)
	}
	if err := l.scan(); err != nil {
		return nil, err
	}
	return l, nil
}

// scan reads the WAL directory, validating each entry and quarantining failures.
func (l *Log) scan() error {
	dirents, err := os.ReadDir(l.dir)
	if err != nil {
		return fmt.Errorf("wal: read dir: %w", err)
	}
	var maxSeq uint64
	for _, de := range dirents {
		if de.IsDir() {
			continue // skip .tmp/
		}
		seq, ok := parseSeqName(de.Name())
		if !ok {
			continue // ignore non-entry files
		}
		full := filepath.Join(l.dir, de.Name())
		e, err := readEntryFile(full, seq)
		if err != nil {
			l.quarantine(full, de.Name(), err)
			continue
		}
		l.add(seq, headOf(e))
		if seq > maxSeq {
			maxSeq = seq
		}
	}
	l.nextSeq = maxSeq + 1
	return nil
}

// Close releases resources. WAL files on disk are not removed.
func (l *Log) Close() error { return nil }

// Append writes a new entry. Seq and Ts are assigned here (callers leave them
// zero); Version and Size are (re)computed from Content so the on-disk integrity
// invariant always holds. Returns the assigned seq.
//
// The entry's file is written holding nothing: the log is held to take a sequence and again to
// make the entry pending, so one append waits for no other's disk. An entry becomes pending, and
// its append returns, only once its file is in place; of two appends under way at once, either
// may become pending first. A sequence taken by an append that fails is not used again.
func (l *Log) Append(e Entry) (uint64, error) {
	l.mu.Lock()
	seq := l.nextSeq
	l.nextSeq++
	l.mu.Unlock()

	e.Seq = seq
	e.Ts = time.Now().UTC()
	if e.Content == nil {
		e.Content = []byte{}
	}
	e.Size = int64(len(e.Content))
	e.Version = sha256Hex(e.Content)
	// Fill each aux's integrity fields from its content, so the on-disk per-aux
	// invariant always holds regardless of what the caller set.
	for i := range e.Aux {
		if e.Aux[i].Content == nil {
			e.Aux[i].Content = []byte{}
		}
		e.Aux[i].Size = int64(len(e.Aux[i].Content))
		e.Aux[i].Version = sha256Hex(e.Aux[i].Content)
	}

	name := seqName(seq)
	tmp := filepath.Join(l.tmpDir, name)
	final := filepath.Join(l.dir, name)
	if err := writeEntryFile(tmp, e); err != nil {
		_ = os.Remove(tmp)
		return 0, err
	}
	if err := os.Rename(tmp, final); err != nil {
		_ = os.Remove(tmp)
		return 0, fmt.Errorf("wal: rename: %w", err)
	}

	l.mu.Lock()
	l.add(seq, headOf(e))
	l.mu.Unlock()
	return seq, nil
}

// contentField is the JSON text that opens the primary content's value in an entry's file.
// wireEntry has no omitempty on it, so it is always there, and the first one is the
// primary content's: encoding/json escapes a quote inside a string, so no path, subject or
// name can contain this sequence, and content_b64 is declared before the aux list.
const contentField = `"content_b64":"`

// writeEntryFile writes the entry's file at path: exactly the bytes json.Marshal(toWire(e))
// gives (TestWriteEntryFileIsTheMarshalledEntry compares them), without holding them.
//
// json.Marshal of the wire form builds the content's base64 as a string, copies it into the
// encoder's buffer, which grows by doubling, and returns the buffer: for a file of n bytes
// that is about four copies of it alive together, on top of the content itself. Here the
// entry is marshalled with the content left out, which is a few hundred bytes, and the
// content's base64 is encoded straight into the file between the two halves.
//
// An entry with auxiliary files keeps the old form. Its payloads are what a move carries
// along, not a file the caller wrote.
func writeEntryFile(path string, e Entry) error {
	if len(e.Aux) > 0 {
		data, err := json.Marshal(toWire(e))
		if err != nil {
			return fmt.Errorf("wal: marshal entry: %w", err)
		}
		if err := os.WriteFile(path, data, 0o644); err != nil {
			return fmt.Errorf("wal: write temp: %w", err)
		}
		return nil
	}
	body := e
	body.Content = nil
	head, err := json.Marshal(toWire(body))
	if err != nil {
		return fmt.Errorf("wal: marshal entry: %w", err)
	}
	cut := bytes.Index(head, []byte(contentField))
	if cut < 0 {
		return fmt.Errorf("wal: marshal entry: no content field in %d bytes", len(head))
	}
	cut += len(contentField)

	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o644)
	if err != nil {
		return fmt.Errorf("wal: write temp: %w", err)
	}
	bw := bufio.NewWriterSize(f, 64<<10)
	enc := base64.NewEncoder(base64.StdEncoding, bw)
	_, werr := bw.Write(head[:cut])
	if werr == nil {
		_, werr = enc.Write(e.Content)
	}
	if werr == nil {
		werr = enc.Close()
	}
	if werr == nil {
		_, werr = bw.Write(head[cut:])
	}
	if werr == nil {
		werr = bw.Flush()
	}
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	if werr != nil {
		return fmt.Errorf("wal: write temp: %w", werr)
	}
	return nil
}

// splitContent finds the primary content's base64 in an entry's file and decodes it where it
// lies. It returns the decoded content and a reader over the rest of the file with that
// value emptied (`"content_b64":""`), which parses to the same entry with ContentB64 "".
// ok is false when the file is not in the shape writeEntryFile writes (no such field, an
// escape inside the value, a value that is not base64), and the caller then reads it whole.
func splitContent(data []byte) (content []byte, rest io.Reader, ok bool) {
	at := bytes.Index(data, []byte(contentField))
	if at < 0 {
		return nil, nil, false
	}
	from := at + len(contentField)
	n := bytes.IndexByte(data[from:], '"')
	if n < 0 {
		return nil, nil, false
	}
	to := from + n
	enc := data[from:to]
	if bytes.IndexByte(enc, '\\') >= 0 {
		return nil, nil, false
	}
	content = make([]byte, base64.StdEncoding.DecodedLen(len(enc)))
	m, err := base64.StdEncoding.Decode(content, enc)
	if err != nil {
		return nil, nil, false
	}
	return content[:m], io.MultiReader(bytes.NewReader(data[:from]), bytes.NewReader(data[to:])), true
}

// PendingCount returns the number of entries currently on disk. Backs the
// shoka_wal_pending_entries metric.
func (l *Log) PendingCount() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.pending)
}

// NextSeq is the sequence the next appended entry will get: every entry acknowledged so far has
// a smaller one. A caller that needs "everything acknowledged before now" takes it as a barrier.
func (l *Log) NextSeq() uint64 {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.nextSeq
}

// add and drop keep the pending set and what is counted from it. l.mu is held, or the log is
// not yet open.
func (l *Log) add(seq uint64, h EntryHead) {
	l.pending[seq] = h
	l.pendingBytes += h.Size
	l.inProject[h.Namespace+"/"+h.Project]++
}

func (l *Log) drop(seq uint64) {
	h, ok := l.pending[seq]
	if !ok {
		return
	}
	delete(l.pending, seq)
	l.pendingBytes -= h.Size
	key := h.Namespace + "/" + h.Project
	if l.inProject[key]--; l.inProject[key] == 0 {
		delete(l.inProject, key)
	}
}

// ProjectCount is the number of entries a project has pending.
func (l *Log) ProjectCount(namespace, project string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.inProject[namespace+"/"+project]
}

// FullestCount is the largest number of entries any one project has pending.
func (l *Log) FullestCount() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	most := 0
	for _, n := range l.inProject {
		most = max(most, n)
	}
	return most
}

// PendingInProject counts the pending entries of a project below seq.
func (l *Log) PendingInProject(namespace, project string, seq uint64) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	n := 0
	for q, h := range l.pending {
		if q < seq && h.Namespace == namespace && h.Project == project {
			n++
		}
	}
	return n
}

// PendingBytes returns the summed Size of pending entries. Backs the
// shoka_wal_pending_bytes metric. (Not in the directive's §5.2 surface list but
// required by the §11 metric; cached, refreshed on add/remove.)
func (l *Log) PendingBytes() int64 {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.pendingBytes
}

// PendingFor returns the latest pending entry that changes path in a project: one that writes or
// deletes it, or moves a file to or from it.
func (l *Log) PendingFor(namespace, project, path string) (EntryHead, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	var found EntryHead
	ok := false
	for _, h := range l.pending {
		if h.Namespace == namespace && h.Project == project && (h.Path == path || h.MoveFrom == path) && (!ok || h.Seq > found.Seq) {
			found, ok = h, true
		}
	}
	return found, ok
}

// ListPending returns all pending entries (without Content), sorted by seq.
func (l *Log) ListPending() ([]EntryHead, error) {
	l.mu.Lock()
	heads := make([]EntryHead, 0, len(l.pending))
	for _, h := range l.pending {
		heads = append(heads, h)
	}
	l.mu.Unlock()
	sort.Slice(heads, func(i, j int) bool { return heads[i].Seq < heads[j].Seq })
	return heads, nil
}

// ReadByID returns the full entry (Content decoded). A failed integrity check
// quarantines the file and returns an error.
func (l *Log) ReadByID(seq uint64) (Entry, error) {
	full := filepath.Join(l.dir, seqName(seq))
	e, err := readEntryFile(full, seq)
	if err != nil {
		l.quarantine(full, seqName(seq), err)
		l.mu.Lock()
		l.drop(seq)
		l.mu.Unlock()
		return Entry{}, err
	}
	return e, nil
}

// Remove deletes the entry from disk (idempotent if already gone). Called by the
// worker after a successful git commit.
func (l *Log) Remove(seq uint64) error {
	full := filepath.Join(l.dir, seqName(seq))
	err := os.Remove(full)
	if err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("wal: remove %d: %w", seq, err)
	}
	l.mu.Lock()
	l.drop(seq)
	l.mu.Unlock()
	return nil
}

// OldestEntryAge reports the age of the oldest pending entry, or zero if none.
// Backs the shoka_wal_oldest_entry_age_seconds metric.
func (l *Log) OldestEntryAge() time.Duration {
	l.mu.Lock()
	defer l.mu.Unlock()
	var oldest time.Time
	for _, h := range l.pending {
		if oldest.IsZero() || h.Ts.Before(oldest) {
			oldest = h.Ts
		}
	}
	if oldest.IsZero() {
		return 0
	}
	return time.Since(oldest)
}

// --- helpers ---

func (l *Log) quarantine(fullPath, name string, cause error) {
	if err := os.MkdirAll(l.corruptedDir, 0o755); err != nil {
		l.logger.Error("wal: cannot create quarantine dir", "error", err)
		return
	}
	dst := filepath.Join(l.corruptedDir, name)
	if err := os.Rename(fullPath, dst); err != nil {
		l.logger.Error("wal: failed to quarantine corrupt entry", "file", name, "cause", cause, "error", err)
		return
	}
	l.logger.Error("wal: quarantined corrupt entry", "file", name, "moved_to", dst, "cause", cause)
}

// readEntryFile reads, parses, and integrity-checks one entry file. wantSeq is
// the seq encoded in the filename; the on-disk seq must match it.
func readEntryFile(path string, wantSeq uint64) (Entry, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return Entry{}, fmt.Errorf("wal: read %s: %w", filepath.Base(path), err)
	}
	var w wireEntry
	// The content's base64 is decoded from the file's own bytes, and the entry is parsed
	// with that value cut out. json.Unmarshal would build the base64 as a string first, a
	// second copy of the file's text, only for DecodeString to read it and discard it.
	var content []byte
	if c, rest, ok := splitContent(data); ok {
		dec := json.NewDecoder(rest)
		err := dec.Decode(&w)
		if err == nil {
			// json.Unmarshal refuses anything after the value; a Decoder stops at its end.
			if _, terr := dec.Token(); terr != io.EOF {
				err = fmt.Errorf("data after the entry")
			}
		}
		if err != nil {
			return Entry{}, fmt.Errorf("wal: parse %s: %w", filepath.Base(path), err)
		}
		content = c
	} else {
		if err := json.Unmarshal(data, &w); err != nil {
			return Entry{}, fmt.Errorf("wal: parse %s: %w", filepath.Base(path), err)
		}
	}
	seq, err := strconv.ParseUint(strings.TrimSpace(w.Seq), 16, 64)
	if err != nil {
		return Entry{}, fmt.Errorf("wal: bad seq field %q: %w", w.Seq, err)
	}
	if seq != wantSeq {
		return Entry{}, fmt.Errorf("wal: seq mismatch: filename=%d body=%d", wantSeq, seq)
	}
	if content == nil {
		content, err = base64.StdEncoding.DecodeString(w.ContentB64)
		if err != nil {
			return Entry{}, fmt.Errorf("wal: bad base64 content: %w", err)
		}
	}
	if int64(len(content)) != w.Size {
		return Entry{}, fmt.Errorf("wal: size mismatch: field=%d actual=%d", w.Size, len(content))
	}
	if got := sha256Hex(content); got != w.Version {
		return Entry{}, fmt.Errorf("wal: hash mismatch: field=%s actual=%s", w.Version, got)
	}
	ts, err := time.Parse(time.RFC3339Nano, w.Ts)
	if err != nil {
		return Entry{}, fmt.Errorf("wal: bad ts %q: %w", w.Ts, err)
	}
	// Decode and integrity-check each aux payload (same size+sha contract as the
	// primary content), so a corrupt aux quarantines the whole entry.
	var aux []AuxFile
	if len(w.Aux) > 0 {
		aux = make([]AuxFile, 0, len(w.Aux))
		for i, wa := range w.Aux {
			ac, aerr := base64.StdEncoding.DecodeString(wa.ContentB64)
			if aerr != nil {
				return Entry{}, fmt.Errorf("wal: bad base64 aux[%d] content: %w", i, aerr)
			}
			if int64(len(ac)) != wa.Size {
				return Entry{}, fmt.Errorf("wal: aux[%d] size mismatch: field=%d actual=%d", i, wa.Size, len(ac))
			}
			if got := sha256Hex(ac); got != wa.Version {
				return Entry{}, fmt.Errorf("wal: aux[%d] hash mismatch: field=%s actual=%s", i, wa.Version, got)
			}
			aux = append(aux, AuxFile{Path: wa.Path, Content: ac, Size: wa.Size, Version: wa.Version})
		}
	}
	return Entry{
		Seq:          seq,
		Ts:           ts,
		Namespace:    w.Namespace,
		Project:      w.Project,
		Path:         w.Path,
		Op:           w.Op,
		Version:      w.Version,
		Size:         w.Size,
		Content:      content,
		UserName:     w.UserName,
		UserEmail:    w.UserEmail,
		AgentName:    w.AgentName,
		WorkerID:     w.WorkerID,
		AuthorIsUser: w.AuthorIsUser,
		MoveFrom:     w.MoveFrom,
		Aux:          aux,
		Subject:      w.Subject,
	}, nil
}

func toWire(e Entry) wireEntry {
	var aux []wireAux
	if len(e.Aux) > 0 {
		aux = make([]wireAux, 0, len(e.Aux))
		for _, a := range e.Aux {
			aux = append(aux, wireAux{
				Path:       a.Path,
				ContentB64: base64.StdEncoding.EncodeToString(a.Content),
				Size:       a.Size,
				Version:    a.Version,
			})
		}
	}
	return wireEntry{
		Seq:          seqHex(e.Seq),
		Ts:           e.Ts.UTC().Format(time.RFC3339Nano),
		Namespace:    e.Namespace,
		Project:      e.Project,
		Path:         e.Path,
		Op:           e.Op,
		Version:      e.Version,
		Size:         e.Size,
		ContentB64:   base64.StdEncoding.EncodeToString(e.Content),
		UserName:     e.UserName,
		UserEmail:    e.UserEmail,
		AgentName:    e.AgentName,
		WorkerID:     e.WorkerID,
		AuthorIsUser: e.AuthorIsUser,
		MoveFrom:     e.MoveFrom,
		Aux:          aux,
		Subject:      e.Subject,
	}
}

func headOf(e Entry) EntryHead {
	return EntryHead{
		Seq:       int64(e.Seq),
		Size:      e.Size,
		Ts:        e.Ts,
		Namespace: e.Namespace,
		Project:   e.Project,
		Path:      e.Path,
		Op:        e.Op,
		Version:   e.Version,
		MoveFrom:  e.MoveFrom,
	}
}

func seqHex(seq uint64) string  { return fmt.Sprintf("%016x", seq) }
func seqName(seq uint64) string { return seqHex(seq) + ".json" }

// parseSeqName extracts the seq from a "<16-hex>.json" filename.
func parseSeqName(name string) (uint64, bool) {
	if !strings.HasSuffix(name, ".json") {
		return 0, false
	}
	base := strings.TrimSuffix(name, ".json")
	if len(base) != 16 {
		return 0, false
	}
	seq, err := strconv.ParseUint(base, 16, 64)
	if err != nil {
		return 0, false
	}
	return seq, true
}

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}
