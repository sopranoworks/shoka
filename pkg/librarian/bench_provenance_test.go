package librarian

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sopranoworks/shoka/pkg/librarian/chatleak"
)

// What the object costs, measured rather than asserted (2026-08-26).
//
// The claim the change rests on is that facts stop being re-derived, so work goes DOWN: one
// record of what was served instead of a hash beside it, one read set instead of four
// derivations of it, and a marker that inserts where the extraction already looked instead
// of searching the prose again per absent path. A claim of that shape is measurable and is
// therefore measured.
//
// # Why the subject is this and not Ask
//
// Ask needs a model. What changed is the LOOP-SIDE record and the ANSWER-SIDE check, and
// both run without one: admit the documents a search would have served, then check the
// answer that came back. That is the whole of the diff's hot path, and it is hermetic.
//
// # The shim
//
// benchServeAndCheck is the one function that differs between columns, and it exists so the
// benchmark body can be byte-identical across them — the same device bench_control_test.go
// uses in internal/storage when a signature moves. On the column BEFORE this change it
// builds a servedMemo, admits through it, derives the read set with readPaths over a call
// trace, and passes that; on the column after, it admits through the memo and passes the
// object. Both columns therefore pay for exactly what their tree does.

// benchDoc is one document a search served into the transcript.
type benchDoc struct{ path, body string }

// benchCorpus is a corpus holding the served documents, so the check's own lookups resolve.
func benchCorpus(b *testing.B, docs []benchDoc) (Corpus, *Guard) {
	b.Helper()
	root := b.TempDir()
	for _, d := range docs {
		if err := os.MkdirAll(filepath.Join(root, filepath.Dir(d.path)), 0o755); err != nil {
			b.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, d.path), []byte(d.body), 0o644); err != nil {
			b.Fatal(err)
		}
	}
	return NewFSCorpus(root), NewGuard(root, nil)
}

// benchServeAndCheck is the column-specific half: record what was served the way this tree
// records it, then check the answer.
//
// The call trace is built in BOTH columns, because the loop builds it in both and it is not
// what changed; what changed is that one column then DERIVES the read set from it and this
// one does not. Charging only one column for a slice production allocates either way would
// measure the benchmark rather than the tree.
func benchServeAndCheck(ctx context.Context, c Corpus, g *Guard, answer string, docs []benchDoc,
	log *slog.Logger) (string, []Citation) {
	mem := newServedMemo()
	calls := make([]ToolCall, 0, len(docs))
	for _, d := range docs {
		mem.admit(d.path, []byte(d.body))
		calls = append(calls, ToolCall{Tool: "read", Path: d.path})
	}
	_ = calls
	return verifyCitations(ctx, c, g, answer, mem.provenance(), log)
}

// benchFixture is a transcript of the size a real question produces: ten documents served,
// three of them cited by the answer, one of the citations a path the corpus does not hold.
func benchFixture() (docs []benchDoc, answer string) {
	for i := 0; i < 10; i++ {
		p := fmt.Sprintf("reports/2026-08-%02d-a-report-with-a-long-enough-name.md", i+1)
		docs = append(docs, benchDoc{p, "# Report\n\n" + strings.Repeat(
			"The subsystem coordinates flow, routing, transport and resolution across nodes. ", 12) +
			"\n\nfuigo installation was added to README.md on August 1, 2026.\n"})
	}
	var b strings.Builder
	b.WriteString("The change is recorded in three places.\n\n")
	for _, d := range docs[:3] {
		fmt.Fprintf(&b, "- **Path:** `%s`  \n  *Excerpt:* “fuigo installation was added to "+
			"README.md on August 1, 2026.”\n", d.path)
	}
	b.WriteString("\nFurther detail is in docs/OPERATIONS.md, which this project does not hold.\n")
	return docs, b.String()
}

// BenchmarkServeAndCheckCitations is the subject: the record the loop keeps of what it
// served, plus the citation check over the answer that came back.
func BenchmarkServeAndCheckCitations(b *testing.B) {
	docs, answer := benchFixture()
	c, g := benchCorpus(b, docs)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	ctx := context.Background()

	b.ReportAllocs()
	for b.Loop() {
		marked, cites := benchServeAndCheck(ctx, c, g, answer, docs, log)
		if len(cites) == 0 || marked == "" {
			b.Fatal("the fixture must produce citations")
		}
	}
}

// BenchmarkStripModelArtifacts is the CONTROL: the strip pass, in the same package, with
// not one line of it in this change's diff. It runs over the same answer for the same
// reason a control always does — if its number moves, the machine moved.
func BenchmarkStripModelArtifacts(b *testing.B) {
	_, answer := benchFixture()
	b.ReportAllocs()
	for b.Loop() {
		out, _ := chatleak.In(answer).Strip()
		if out == "" {
			b.Fatal("the control must produce output")
		}
	}
}
