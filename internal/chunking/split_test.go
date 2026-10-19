package chunking

import (
	"github.com/sopranoworks/shoka/pkg/testspan"
	"strings"
	"testing"
	"unicode/utf8"
)

// The JSON and YAML rules (structured.go) and the pointer's map (split.go), pinned as
// the decision states them: reports/progress/2026-09-06-dividing-json-and-yaml.md and
// reports/progress/2026-09-06-the-pointer-is-the-index.md. The fixtures are synthetic
// shapes, described by shape; nothing of any corpus is in them.

const yamlFixture = "# Server settings.\n# Two lines of comment.\nserver:\n  host: \"example.com\" # the host\n  port: 8080\n  tls:\n    cert: 'c''ert.pem'\n    note: |\n      first line\n      second line\n\n# The librarian.\nlibrarian:\n  model: gpt\n  tags: [a, \"b c\", 3]\n  steps:\n    - one\n    - name: two\n      desc: second step\n\n# trailing run\n# more\n"

const jsonFixture = "{\n  \"name\": \"ans-one\",\n  \"version\": 7,\n  \"docs\": [\n    {\"id\": 1, \"text\": \"caf\\u00e9 \\\"quoted\\\" line\"},\n    {\"id\": 2, \"text\": \"second\"}\n  ],\n  \"nested\": {\"k\": \"v\", \"n\": null}\n}\n"

func texts(chunks []Chunk) []string {
	out := make([]string, len(chunks))
	for i, c := range chunks {
		out[i] = c.Text
	}
	return out
}

func equalStrings(t *testing.T, what string, got, want []string) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("%s: %d chunks, want %d:\n got: %q\nwant: %q", what, len(got), len(want), got, want)
	}
	for i := range got {
		if got[i] != want[i] {
			t.Fatalf("%s: chunk %d:\n got: %q\nwant: %q", what, i, got[i], want[i])
		}
	}
}

// TestSplit_RecognisesByExtensionAndNothingElse: `.json` takes the JSON rule, `.yaml`
// and `.yml` the YAML rule, case-insensitively; everything else — `.md`, no extension,
// a `.txt` holding JSON — the Markdown rule, byte for byte as SplitHeadings. A `.md`
// whose content is JSON is one Markdown chunk; a `.json` that is not JSON is one unit
// retaining its bytes.
func TestSplit_RecognisesByExtensionAndNothingElse(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestSplit_RecognisesByExtensionAndNothingElse")()
	md := "# T\n\nbody one\n\nbody two\n"
	for _, p := range []string{"a.md", "A.MD", "notes", "dir/x.markdown", "data.txt"} {
		got := Split(p, md, 400)
		want := SplitHeadings(md)
		if snapshot(got) != snapshot(want) {
			t.Fatalf("%s: not the Markdown rule's output", p)
		}
		for _, c := range got {
			if c.Closed {
				t.Fatalf("%s: a Markdown chunk is closed", p)
			}
		}
	}
	for _, p := range []string{"a.json", "A.JSON", "dir/land.Json"} {
		got := Split(p, jsonFixture, 0)
		if len(got) != 4 || !got[0].Closed || !strings.HasPrefix(got[0].Text, "name\n") {
			t.Fatalf("%s: not the JSON rule's output: %q", p, texts(got))
		}
	}
	for _, p := range []string{"a.yaml", "b.YML", "dir/c.Yaml"} {
		got := Split(p, yamlFixture, 0)
		if len(got) != 3 || !got[0].Closed || !strings.HasPrefix(got[0].Text, "server\n") {
			t.Fatalf("%s: not the YAML rule's output: %q", p, texts(got))
		}
	}
	// A `.md` holding JSON is Markdown: one chunk of the whole (no heading, no blank
	// line), pointed at byte 0, open.
	asMD := Split("x.md", jsonFixture, 400)
	if len(asMD) != 1 || asMD[0].Closed || asMD[0].StartByte != 0 {
		t.Fatalf("a .md holding JSON: %+v", asMD)
	}
	// A `.json` that is not JSON: one unit, its bytes retained as text, not rejected.
	notJSON := Split("x.json", "just words here\n", 400)
	if len(notJSON) != 1 || notJSON[0].Text != "just words here" || !notJSON[0].Closed {
		t.Fatalf("a .json that is not JSON: %+v", notJSON)
	}
}

// TestSplit_YAMLDividesAtItsElements: the fixture's three top-level units — two
// mapping entries, each with the comment lines immediately above it, and a trailing
// comment run that precedes nothing — with their retained text: comments with the
// marker stripped, string values with quotes removed and escapes decoded, a trailing
// comment joining its line, a block scalar's lines, a flow collection's strings; and
// nothing of the keys, the number, the punctuation. A `#` at column 0 is a comment,
// never a heading.
func TestSplit_YAMLDividesAtItsElements(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestSplit_YAMLDividesAtItsElements")()
	got := Split("a.yaml", yamlFixture, 0)
	equalStrings(t, "yaml at no width", texts(got), []string{
		"server\nServer settings.\nTwo lines of comment.\nexample.com the host\nc'ert.pem\nfirst line\nsecond line",
		"librarian\nThe librarian.\ngpt\na\nb c\none\ntwo\nsecond step",
		"trailing run\nmore",
	})
	for i, c := range got {
		if !c.Closed {
			t.Fatalf("chunk %d is not closed", i)
		}
		if c.Ordinal != i {
			t.Fatalf("chunk %d has ordinal %d", i, c.Ordinal)
		}
	}
	// The spans: an element runs from its first head comment to its last line, and the
	// source at the span is the raw text a reader is shown.
	if src := yamlFixture[got[0].StartByte:got[0].EndByte]; !strings.HasPrefix(src, "# Server settings.\n") || !strings.HasSuffix(src, "      second line") {
		t.Fatalf("chunk 0's span is not the element with its head comments: %q", src)
	}
	if got[0].StartLine != 0 || got[0].EndLine != 10 || got[2].StartLine != 20 {
		t.Fatalf("line spans: %+v %+v", got[0], got[2])
	}
	// No SplitHeadings heading was seen: the Markdown rule would have made a chunk at
	// every column-0 comment.
	if n := len(SplitHeadings(yamlFixture)); n <= len(got) {
		t.Fatalf("the fixture does not pose the comment-as-heading case: Markdown makes %d chunks", n)
	}
}

// TestSplit_YAMLDescendsByWidthAndKeepsItsOwnCommentRun: at a width the `server` and
// `librarian` elements exceed, their children are the units, each with its key path
// from the root and the comments immediately above it; the parent's own comment run is a
// unit of its own; a leaf — a scalar, a block scalar, a flow collection — is not
// descended whatever its size; there is no depth number.
func TestSplit_YAMLDescendsByWidthAndKeepsItsOwnCommentRun(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestSplit_YAMLDescendsByWidthAndKeepsItsOwnCommentRun")()
	got := Split("a.yaml", yamlFixture, 40)
	equalStrings(t, "yaml at width 40", texts(got), []string{
		"server\nServer settings.\nTwo lines of comment.",
		"server.host\nexample.com the host",
		"server.port",
		"server.tls.cert\nc'ert.pem",
		"server.tls.note\nfirst line\nsecond line",
		"librarian\nThe librarian.",
		"librarian.model\ngpt",
		"librarian.tags\na\nb c",
		"librarian.steps\none\ntwo\nsecond step",
		"trailing run\nmore",
	})
	// The own run's span is the head comments and the key's own line; a child's span is
	// its own lines; every span is inside the document and they do not overlap.
	if src := yamlFixture[got[0].StartByte:got[0].EndByte]; src != "# Server settings.\n# Two lines of comment.\nserver:" {
		t.Fatalf("the own run's span: %q", src)
	}
	for i := 1; i < len(got); i++ {
		if got[i].StartByte < got[i-1].EndByte {
			t.Fatalf("chunks %d and %d overlap", i-1, i)
		}
	}
	// A wider width descends less: at 100 the librarian element fits and stays whole.
	at100 := texts(Split("a.yaml", yamlFixture, 100))
	if len(at100) >= len(got) || at100[len(at100)-2] != "librarian\nThe librarian.\ngpt\na\nb c\none\ntwo\nsecond step" {
		t.Fatalf("at width 100: %q", at100)
	}
}

// TestSplit_YAMLStreamAndMalformedInput: a stream's documents each contribute their
// elements, prefixed by the document's ordinal, and a `---` is a document marker and
// not frontmatter (frontmatterEnd is not consulted: the first document is a document);
// a file broken after its first line is divided as far as the column-0 starts read —
// the unterminated quote runs to its line's end, the indented line continues the
// element, and the stray item opens one; a prose file named .yaml is embedded as its
// lines; a file of nothing yields nothing.
func TestSplit_YAMLStreamAndMalformedInput(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestSplit_YAMLStreamAndMalformedInput")()
	stream := "---\na: 1\n---\n# doc two\nb: \"x\"\n...\n"
	got := Split("s.yml", stream, 0)
	equalStrings(t, "stream", texts(got), []string{"[0].a", "[1].b\ndoc two\nx"})
	for _, c := range got {
		if c.IsFrontmatter {
			t.Fatal("a YAML document was taken for frontmatter")
		}
	}
	if got[0].StartLine != 1 || got[1].StartLine != 3 {
		t.Fatalf("the markers belong to no element: %+v %+v", got[0], got[1])
	}
	// One document: no ordinal in front.
	if one := Split("s.yml", "---\na: x\n", 0); len(one) != 1 || one[0].Text != "a\nx" {
		t.Fatalf("one document: %q", texts(one))
	}

	broken := "ok: fine\nbroken: \"unterminated\n  cont\n- and a list\n"
	equalStrings(t, "broken", texts(Split("b.yaml", broken, 0)), []string{
		"ok\nfine", "broken\nunterminated\ncont", "[0]\nand a list",
	})
	var many strings.Builder
	for i := 0; i < 200; i++ {
		many.WriteString("key" + strings.Repeat("x", i%7) + ": value " + strings.Repeat("v", i%5) + "\n")
	}
	many.WriteString(broken[9:]) // the broken tail
	if n := len(Split("m.yaml", many.String(), 0)); n != 202 {
		t.Fatalf("200 good lines then the broken tail: %d elements, want 202", n)
	}

	prose := Split("p.yaml", "Just some prose here.\nAnother line of it.\n", 0)
	if len(prose) != 1 || prose[0].Text != "Just some prose here.\nAnother line of it." {
		t.Fatalf("prose as yaml: %q", texts(prose))
	}
	if got := Split("e.yaml", "\n  \n", 0); len(got) != 0 {
		t.Fatalf("whitespace: %d chunks", len(got))
	}
	if got := Split("e.yaml", "", 0); got != nil {
		t.Fatal("empty: not nil")
	}
}

// TestSplit_JSONDividesAtItsMembers: the root object's four members are the units,
// pretty-printed and minified alike; each embeds its key path and its string VALUES —
// escapes decoded, keys, numbers and null not embedded; a nested member's strings are
// its own; an array root's elements are `[i]`; a root string is its text; a truncated
// file is divided as far as it reads, its last member running to the end with an open
// string retained to the end.
func TestSplit_JSONDividesAtItsMembers(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestSplit_JSONDividesAtItsMembers")()
	want := []string{
		"name\nans-one",
		"version",
		"docs\ncafé \"quoted\" line\nsecond",
		"nested\nv",
	}
	pretty := Split("l.json", jsonFixture, 0)
	equalStrings(t, "pretty", texts(pretty), want)
	minified := strings.ReplaceAll(strings.ReplaceAll(jsonFixture, "\n", ""), "  ", "")
	mini := Split("m.json", minified, 0)
	equalStrings(t, "minified", texts(mini), want)
	for i, c := range mini {
		if c.StartLine != 0 || c.EndLine != 1 {
			t.Fatalf("minified chunk %d is not on line 0: %+v", i, c)
		}
		if !c.Closed {
			t.Fatalf("chunk %d is not closed", i)
		}
	}
	// The spans are the members: key, colon and value, without the root's braces and
	// without the commas between members.
	if src := jsonFixture[pretty[0].StartByte:pretty[0].EndByte]; src != "\"name\": \"ans-one\"" {
		t.Fatalf("member 0's span: %q", src)
	}
	if src := jsonFixture[pretty[3].StartByte:pretty[3].EndByte]; src != "\"nested\": {\"k\": \"v\", \"n\": null}" {
		t.Fatalf("member 3's span: %q", src)
	}
	// Descent: at a width the docs member exceeds, its elements are the units.
	at30 := texts(Split("l.json", jsonFixture, 30))
	equalStrings(t, "descended", at30, []string{
		"name\nans-one", "version", "docs[0]\ncafé \"quoted\" line", "docs[1]\nsecond", "nested\nv",
	})
	// Other roots.
	equalStrings(t, "array root", texts(Split("a.json", "[\"a\", \"b\", {\"c\": \"d\"}]", 0)), []string{"[0]\na", "[1]\nb", "[2]\nd"})
	equalStrings(t, "root string", texts(Split("r.json", "\"a string\\nvalue\"", 0)), []string{"a string\nvalue"})
	if got := Split("z.json", "{}", 0); len(got) != 0 {
		t.Fatalf("an empty object: %d chunks", len(got))
	}
	// Truncated inside the third member's string: three units, the last running to the
	// end of the file with the open string's text retained.
	cut := jsonFixture[:strings.Index(jsonFixture, "quoted")]
	trunc := Split("t.json", cut, 0)
	equalStrings(t, "truncated", texts(trunc), []string{"name\nans-one", "version", "docs\ncafé \""})
	if trunc[2].EndByte != len(cut) {
		t.Fatalf("the last member does not run to the end: %d of %d", trunc[2].EndByte, len(cut))
	}
}

// TestSplit_ThePointerMapsBackToSourceThroughAStrippedChunk is the map, asked at bytes
// it was not written for: inside a decoded escape (the é of café, decoded from \u00e9,
// maps to the backslash), on a decoded quote, on the newline the strip inserted between
// two runs (the next run's first source byte), inside the prefix (0, the element's
// start), at a run's end, and past the last run. Every answer is a byte of the chunk's
// own source, and the map is monotone over every offset of Text.
func TestSplit_ThePointerMapsBackToSourceThroughAStrippedChunk(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestSplit_ThePointerMapsBackToSourceThroughAStrippedChunk")()
	docs := Split("l.json", jsonFixture, 0)[2] // "docs\ncafé \"quoted\" line\nsecond"
	src := jsonFixture[docs.StartByte:docs.EndByte]
	at := func(sub string) int { return strings.Index(src, sub) }
	cases := map[int]int{
		0: 0, 2: 0, 4: 0, // the prefix, and the newline after it: the element's start
		len("docs\n"):                             at("caf") + 0,                                 // the run's first byte
		len("docs\ncaf"):                          at("\\u00e9"),                                 // é: the first byte of the escape
		len("docs\ncaf") + 1:                      at("\\u00e9"),                                 // its second byte: the same escape
		len("docs\ncafé "):                        at("\\\"quoted"),                              // a decoded quote: its backslash
		len("docs\ncafé \"quoted\" line"):         at("\\\"quoted") + len("\\\"quoted\\\" line"), // the run's end
		len("docs\ncafé \"quoted\" line") + 1:     at("second"),                                  // the inserted newline: the next run
		len("docs\ncafé \"quoted\" line\nsecond"): at("second") + len("second"),                  // past the last run
	}
	for off, want := range cases {
		if got := docs.SourceOffset(off); got != want {
			t.Fatalf("SourceOffset(%d) = %d, want %d (%q)", off, got, want, src[want:min(want+8, len(src))])
		}
	}
	prev := -1
	for off := 0; off <= len(docs.Text); off++ {
		got := docs.SourceOffset(off)
		if got < prev || got > len(src) {
			t.Fatalf("SourceOffset(%d) = %d: not monotone or outside the source (%d)", off, got, len(src))
		}
		prev = got
	}
	// Every retained byte's source is the byte it was taken from, over both rules: for
	// an identity run the source byte IS the text byte; for a decoded run the text byte
	// begins the escape that decodes to it.
	for _, tc := range []struct{ path, content string }{{"a.yaml", yamlFixture}, {"l.json", jsonFixture}} {
		for _, c := range Split(tc.path, tc.content, 40) {
			s := tc.content[c.StartByte:c.EndByte]
			for _, r := range c.runs {
				for i := 0; i < r.textLen; i++ {
					if r.textOff+i == 0 {
						continue // the part's start: held at 0 whatever byte the first run begins on
					}
					so := c.SourceOffset(r.textOff + i)
					if so < r.srcOff || so >= r.srcOff+r.srcLen {
						t.Fatalf("%s %q: text byte %d maps outside its run's source", tc.path, c.Text, r.textOff+i)
					}
					if r.kind == runIdentity && s[so] != c.Text[r.textOff+i] {
						t.Fatalf("%s %q: text byte %d (%q) maps to source byte %q", tc.path, c.Text, r.textOff+i, c.Text[r.textOff+i], s[so])
					}
				}
			}
		}
	}
	// A chunk with no prefix — a comment run before nothing — begins at its first
	// retained byte, which sits past the comment marker; text offset 0 still maps to 0,
	// the part's start (the store requires the first window there), and offset 1 maps
	// to the marker-stripped text's second byte.
	run := Split("a.yaml", yamlFixture, 0)[2] // "trailing run\nmore" from "# trailing run\n# more"
	if got := run.SourceOffset(0); got != 0 {
		t.Fatalf("a prefix-less chunk's offset 0 maps to %d, not the part's start", got)
	}
	if got := run.SourceOffset(1); got != len("# t") {
		t.Fatalf("a prefix-less chunk's offset 1 maps to %d, want %d", got, len("# t"))
	}
	// A YAML single-quoted scalar's '' is one quote, and the quote maps to its pair.
	cert := Split("a.yaml", yamlFixture, 40)[3] // "server.tls.cert\nc'ert.pem"
	csrc := yamlFixture[cert.StartByte:cert.EndByte]
	if got := cert.SourceOffset(len("server.tls.cert\nc")); got != strings.Index(csrc, "''") {
		t.Fatalf("the decoded quote maps to %d, want %d", got, strings.Index(csrc, "''"))
	}
}

// TestSplit_TheMarkdownMapIsThePrefixShift: for a Markdown chunk SourceOffset is, byte
// for byte, the arithmetic storage.sourceWindow performed until 2026-09-06 — the offset
// less the heading prefix, held at zero inside it — over a one-chunk document's
// paragraph pieces and over a chunk with no prefix.
func TestSplit_TheMarkdownMapIsThePrefixShift(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestSplit_TheMarkdownMapIsThePrefixShift")()
	doc := "# Heading here\n\nA first paragraph.\n\n" + strings.Repeat("灯台の記録は港の実装に従う。", 20) + "\n"
	for _, c := range SplitHeadings(doc) {
		prefix := len(c.Text) - (c.EndByte - c.StartByte)
		if prefix < 0 {
			t.Fatalf("a Markdown chunk shorter than its span: %+v", c)
		}
		for off := 0; off <= len(c.Text); off++ {
			want := off - prefix
			if want < 0 {
				want = 0
			}
			if got := c.SourceOffset(off); got != want {
				t.Fatalf("chunk %d: SourceOffset(%d) = %d, want %d (prefix %d)", c.Ordinal, off, got, want, prefix)
			}
		}
		if c.runs != nil {
			t.Fatalf("a Markdown chunk carries a run table")
		}
	}
	_ = utf8.RuneLen
}
