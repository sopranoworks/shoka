package librarian

import (
	"context"
	"github.com/sopranoworks/shoka/pkg/testspan"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// What a read of a path the corpus does not hold returns TO THE MODEL (2026-08-22 § 3).
//
// The question is not academic. `mmlu-recall`'s needle names a document the corpus lacks,
// and the requirement on the answer is that it SAYS so — which the model can only do if
// the loop gives it a way to find out. It does: readDispatch (tools.go) turns the corpus
// error into a tool_result carrying isError, and the text names the path and says there is
// no such file. That is categorically different from an empty document, which comes back
// with isError false and no text, so the two are distinguishable in one call.
//
// Pinned because the fix argued in this directive's report depends on it. If a read of a
// missing path ever became indistinguishable from an empty one, an instruction to check
// before citing would be an instruction to do something impossible.
func TestReadTool_MissingPathIsDistinguishableFromAnEmptyDocument(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestReadTool_MissingPathIsDistinguishableFromAnEmptyDocument")()
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "empty.md"), nil, 0o644); err != nil {
		t.Fatalf("write empty.md: %v", err)
	}
	read := readDispatch(NewGuard(root, nil), NewFSCorpus(root), newServedMemo())
	ctx := context.Background()

	empty := read(ctx, readJSON(t, readArgs{Path: "empty.md"}))
	if empty.isError {
		t.Errorf("reading an empty document reported an error: %+v", empty)
	}
	// The document's text is empty; what the result carries beside it is the header naming the
	// document and its marker, which a missing path does not get.
	if body := strings.TrimSpace(strings.TrimPrefix(empty.content, "=== empty.md "+MarkerOf(1)+" ===")); body != "" {
		t.Errorf("reading an empty document returned content: %q", empty.content)
	}

	missing := read(ctx, readJSON(t, readArgs{Path: "README.md"}))
	if !missing.isError {
		t.Fatalf("reading a path the corpus does not hold did NOT report an error: %+v", missing)
	}
	if !strings.Contains(missing.content, "README.md") {
		t.Errorf("the error does not name the path the model asked for: %q", missing.content)
	}
	// The words are the OS's ("no such file or directory") wrapped by the corpus and then
	// by the dispatch. What is asserted is that the result says the read did not happen,
	// not one particular phrasing of it.
	if !strings.Contains(missing.content, "cannot read") {
		t.Errorf("the error does not say the read failed: %q", missing.content)
	}
	t.Logf("read of a missing path returns to the model: isError=%v content=%q", missing.isError, missing.content)
}
