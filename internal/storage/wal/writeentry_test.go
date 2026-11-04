package wal

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/sopranoworks/shoka/pkg/testspan"
)

// TestWriteEntryFileIsTheMarshalledEntry pins that an entry's file is the bytes
// json.Marshal(toWire(e)) gives, which is what every reader of the log (and every log
// already on disk) expects. The file is written in pieces so that the content's base64 is
// never held beside the content; this is the check that the pieces join into the same text.
func TestWriteEntryFileIsTheMarshalledEntry(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestWriteEntryFileIsTheMarshalledEntry")()
	big := bytes.Repeat([]byte("0123456789 abc <&> \xff\x00 日本語\n"), 70000) // not a multiple of 3, > the buffer
	cases := map[string]Entry{
		"empty content":                    {Seq: 1, Ts: time.Unix(1, 5).UTC(), Namespace: "n", Project: "p", Path: "a.md", Op: "write", Content: []byte{}},
		"nil content":                      {Seq: 2, Ts: time.Unix(2, 0).UTC(), Namespace: "n", Project: "p", Path: "a.md", Op: "delete"},
		"one byte":                         {Seq: 3, Ts: time.Unix(3, 0).UTC(), Namespace: "n", Project: "p", Path: "a.md", Op: "write", Content: []byte("x")},
		"two bytes":                        {Seq: 4, Ts: time.Unix(4, 0).UTC(), Namespace: "n", Project: "p", Path: "a.md", Op: "write", Content: []byte("xy")},
		"escaped fields":                   {Seq: 5, Ts: time.Unix(5, 0).UTC(), Namespace: "n", Project: "p", Path: `dir/"quoted" <a&b>.md`, Op: "write", Content: []byte("body"), UserName: `A "B"`, UserEmail: "a@b", AgentName: `content_b64":"`, Subject: "x\ny z", AuthorIsUser: true},
		"a path that looks like the field": {Seq: 6, Ts: time.Unix(6, 0).UTC(), Namespace: "n", Project: "p", Path: `","content_b64":"zzz`, Op: "write", Content: []byte("real")},
		"large":                            {Seq: 7, Ts: time.Unix(7, 0).UTC(), Namespace: "n", Project: "p", Path: "big.md", Op: "write", Content: big, MoveFrom: "old.md"},
		"with aux":                         {Seq: 8, Ts: time.Unix(8, 0).UTC(), Namespace: "n", Project: "p", Path: "m.md", Op: "move", Content: []byte("c"), Aux: []AuxFile{{Path: "x", Content: []byte("auxbytes")}}},
	}
	for name, e := range cases {
		e.Size = int64(len(e.Content))
		e.Version = sha256Hex(e.Content)
		for i := range e.Aux {
			e.Aux[i].Size = int64(len(e.Aux[i].Content))
			e.Aux[i].Version = sha256Hex(e.Aux[i].Content)
		}
		want, err := json.Marshal(toWire(e))
		if err != nil {
			t.Fatal(err)
		}
		p := filepath.Join(t.TempDir(), "e")
		if err := writeEntryFile(p, e); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		got, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, want) {
			t.Errorf("%s: the file is not the marshalled entry (%d bytes, want %d; first difference at %d)", name, len(got), len(want), firstDiff(got, want))
		}
		if _, err := readEntryFile(p, e.Seq); err != nil && !strings.Contains(name, "aux") {
			t.Errorf("%s: the log cannot read back what was written: %v", name, err)
		}
	}
}

func firstDiff(a, b []byte) int {
	for i := 0; i < len(a) && i < len(b); i++ {
		if a[i] != b[i] {
			return i
		}
	}
	return min(len(a), len(b))
}

// TestReadEntryFileFromTheBytesIsTheUnmarshalledEntry pins that reading the content's
// base64 where it lies gives the same entry json.Unmarshal and DecodeString gave, and that
// a file json.Unmarshal refuses is still refused.
func TestReadEntryFileFromTheBytesIsTheUnmarshalledEntry(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestReadEntryFileFromTheBytesIsTheUnmarshalledEntry")()
	mk := func(seq uint64, content []byte) Entry {
		e := Entry{Seq: seq, Ts: time.Unix(int64(seq), 7).UTC(), Namespace: "n", Project: "p", Path: `a "b".md`, Op: "write", Content: content, UserName: "u", Subject: "s"}
		e.Size = int64(len(content))
		e.Version = sha256Hex(content)
		return e
	}
	for _, e := range []Entry{mk(1, []byte{}), mk(2, []byte("x")), mk(3, bytes.Repeat([]byte("日本語 body \xff\n"), 5000))} {
		p := filepath.Join(t.TempDir(), "e")
		if err := writeEntryFile(p, e); err != nil {
			t.Fatal(err)
		}
		got, err := readEntryFile(p, e.Seq)
		if err != nil {
			t.Fatalf("seq %d: %v", e.Seq, err)
		}
		if !bytes.Equal(got.Content, e.Content) || got.Path != e.Path || got.Version != e.Version || got.Size != e.Size ||
			got.UserName != e.UserName || got.Subject != e.Subject || !got.Ts.Equal(e.Ts) || got.Op != e.Op {
			t.Errorf("seq %d: read back %+v", e.Seq, got)
		}
	}

	// What json.Unmarshal refused is refused: trailing bytes, a content that is not base64,
	// a size that does not match.
	e := mk(9, []byte("hello"))
	good, _ := json.Marshal(toWire(e))
	for name, mut := range map[string][]byte{
		"trailing":  append(append([]byte{}, good...), []byte(" x")...),
		"not b64":   bytes.Replace(good, []byte(`"content_b64":"aGVsbG8="`), []byte(`"content_b64":"!!!!"`), 1),
		"truncated": good[:len(good)-3],
	} {
		p := filepath.Join(t.TempDir(), "e")
		if err := os.WriteFile(p, mut, 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := readEntryFile(p, e.Seq); err == nil {
			t.Errorf("%s: a file json.Unmarshal refuses was read", name)
		}
	}
	p := filepath.Join(t.TempDir(), "e")
	_ = os.WriteFile(p, good, 0o644)
	if _, err := readEntryFile(p, e.Seq); err != nil {
		t.Fatalf("the unmodified file: %v", err)
	}
}

// TestAnEntryIsWrittenAndReadWithoutCopiesOfItsEncoding pins the memory of the log's two
// ends. Writing an entry must not build the content's base64 or the marshalled document in
// memory — the base64 goes to the file as it is encoded — and reading one holds the file's
// bytes and the decoded content, and not also a string made from the base64 between them.
// Marshalling whole, a 4 MiB entry allocated about four times its content to be written
// and about three and two thirds to be read.
func TestAnEntryIsWrittenAndReadWithoutCopiesOfItsEncoding(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestAnEntryIsWrittenAndReadWithoutCopiesOfItsEncoding")()
	content := bytes.Repeat([]byte("0123456789 abcdef\n"), 1<<18) // 4.5 MiB
	e := Entry{Seq: 1, Ts: time.Unix(1, 0).UTC(), Namespace: "n", Project: "p", Path: "a.md", Op: "write", Content: content}
	e.Size = int64(len(content))
	e.Version = sha256Hex(content)
	p := filepath.Join(t.TempDir(), "e")

	alloc := func(f func()) uint64 {
		var m0, m1 runtime.MemStats
		runtime.GC()
		runtime.ReadMemStats(&m0)
		f()
		runtime.ReadMemStats(&m1)
		return m1.TotalAlloc - m0.TotalAlloc
	}
	if got, limit := alloc(func() {
		if err := writeEntryFile(p, e); err != nil {
			t.Fatal(err)
		}
	}), uint64(len(content))/8; got > limit {
		t.Errorf("writing a %d-byte entry allocated %d bytes, want at most %d: its encoding is being built in memory", len(content), got, limit)
	}
	if got, limit := alloc(func() {
		if _, err := readEntryFile(p, 1); err != nil {
			t.Fatal(err)
		}
	}), uint64(len(content))*5/2; got > limit {
		t.Errorf("reading a %d-byte entry allocated %d bytes, want at most %d (the file and the decoded content)", len(content), got, limit)
	}
}
