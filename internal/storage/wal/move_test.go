package wal

import (
	"encoding/base64"
	"github.com/sopranoworks/shoka/pkg/testspan"
	"os"
	"strings"
	"testing"
)

func TestWAL_MoveEntryRoundTrip(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestWAL_MoveEntryRoundTrip")()
	dir, err := os.MkdirTemp("", "wal-move-*")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	l, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()

	seq, err := l.Append(Entry{
		Namespace: "ns",
		Project:   "proj",
		Op:        "move",
		MoveFrom:  "old.md",
		Path:      "new.md",
		Content:   []byte("# moved bytes\n"),
		Aux: []AuxFile{
			{Path: "ref.md", Content: []byte("see [x](new.md)\n")},
			{Path: "docs/deep.md", Content: []byte("[y](../new.md)\n")},
		},
	})
	if err != nil {
		t.Fatalf("append: %v", err)
	}

	got, err := l.ReadByID(seq)
	if err != nil {
		t.Fatalf("read back: %v", err)
	}
	if got.Op != "move" || got.MoveFrom != "old.md" || got.Path != "new.md" {
		t.Errorf("move fields wrong: op=%q from=%q path=%q", got.Op, got.MoveFrom, got.Path)
	}
	if string(got.Content) != "# moved bytes\n" {
		t.Errorf("content = %q", string(got.Content))
	}
	if len(got.Aux) != 2 {
		t.Fatalf("aux len = %d, want 2", len(got.Aux))
	}
	if got.Aux[0].Path != "ref.md" || string(got.Aux[0].Content) != "see [x](new.md)\n" {
		t.Errorf("aux[0] = %+v", got.Aux[0])
	}
	// Append must have filled each aux's integrity fields.
	if got.Aux[0].Version != sha256Hex([]byte("see [x](new.md)\n")) || got.Aux[0].Size != int64(len("see [x](new.md)\n")) {
		t.Errorf("aux[0] integrity not populated: size=%d ver=%s", got.Aux[0].Size, got.Aux[0].Version)
	}
}

// TestWAL_CorruptAuxIsQuarantined proves the aux payload is integrity-checked
// exactly like the primary content: a tampered aux content (without an updated
// version) fails the read and the entry is quarantined.
func TestWAL_CorruptAuxIsQuarantined(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestWAL_CorruptAuxIsQuarantined")()
	dir, err := os.MkdirTemp("", "wal-aux-corrupt-*")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	l, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()

	seq, err := l.Append(Entry{
		Namespace: "ns", Project: "proj", Op: "move",
		MoveFrom: "a.md", Path: "b.md", Content: []byte("x"),
		Aux: []AuxFile{{Path: "ref.md", Content: []byte("orig")}},
	})
	if err != nil {
		t.Fatal(err)
	}
	// Tamper the on-disk aux content but not its recorded version.
	path := dir + "/.shoka/wal/" + seqName(seq)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	// The anchor is derived from the SAME encoder the writer uses (wireAux.ContentB64,
	// wal.go:439) rather than written down as the literal "b3JpZw==", so a change to
	// the representation moves the anchor with it instead of silently unanchoring the
	// test. If the anchor is still not found, the aux payload is no longer stored as
	// the base64 of its own bytes: this test would then be tampering with nothing, so
	// it FAILS. It was a t.Skip from 2026-06-03 to 2026-08-21 — and the layout never
	// changed in that window, so the skip never once fired: `git log -S wireAux --
	// internal/storage/wal/` names exactly one commit, d0d33f5, which added the aux
	// wire shape and this test together. A run that cannot find its anchor has not
	// tested tamper detection, whenever it happens.
	anchor := base64.StdEncoding.EncodeToString([]byte("orig"))
	evil := base64.StdEncoding.EncodeToString([]byte("evil"))
	s := string(data)
	if !strings.Contains(s, anchor) {
		t.Fatalf("tamper anchor %q not found in the on-disk entry: the aux payload is no longer stored "+
			"as the base64 of its bytes, so nothing was tampered and aux integrity went UNTESTED\nentry: %s",
			anchor, s)
	}
	tampered := strings.Replace(s, anchor, evil, 1)
	if err := os.WriteFile(path, []byte(tampered), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := l.ReadByID(seq); err == nil {
		t.Fatal("tampered aux content must fail the integrity check")
	}
}
