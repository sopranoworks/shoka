package librarian

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sopranoworks/shoka/pkg/testspan"
)

// Search is what the search tool returns for the question, with no model: the rows in rank
// order, the read places carrying the document's excerpt and the rest the snippet.
func TestSearch_ReturnsTheSearchRowsAndNoModelIsConsulted(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestSearch_ReturnsTheSearchRowsAndNoModelIsConsulted")()
	root := t.TempDir()
	for i := 0; i < 6; i++ {
		writeFile(t, filepath.Join(root, fmt.Sprintf("d%d.md", i)),
			fmt.Sprintf("# D%d\nthe orchid is documented here, part %d.\n", i, i))
	}
	res, err := Search(context.Background(), Request{Question: "orchid", Root: root})
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if len(res.Passages) != 6 {
		t.Fatalf("passages = %d, want the 6 rows the search returned", len(res.Passages))
	}
	read, listed := 0, 0
	seen := map[string]bool{}
	for _, p := range res.Passages {
		if p.Marker == "" || p.Path == "" || p.Text == "" {
			t.Errorf("a passage lacks its marker, path or text: %+v", p)
		}
		if seen[p.Marker] {
			t.Errorf("marker %q is on two passages", p.Marker)
		}
		seen[p.Marker] = true
		switch p.Status {
		case ReferenceRead:
			read++
			if !strings.Contains(p.Text, "orchid") {
				t.Errorf("a read passage carries no excerpt of the document: %q", p.Text)
			}
		case ReferenceListed:
			listed++
		default:
			t.Errorf("status %q", p.Status)
		}
	}
	if read != AutoReadPlaces() || listed != 6-AutoReadPlaces() {
		t.Errorf("read=%d listed=%d, want the read cut (%d) read and the rest listed", read, listed, AutoReadPlaces())
	}
}

func TestSearch_NothingFoundIsNoPassages(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestSearch_NothingFoundIsNoPassages")()
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "a.md"), "nothing relevant\n")
	res, err := Search(context.Background(), Request{Question: "zzzqqq", Root: root})
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if len(res.Passages) != 0 {
		t.Errorf("passages = %+v, want none", res.Passages)
	}
}

// The guard still applies: a symlink or an ignored file is never a passage.
func TestSearch_TheGuardStillFilters(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestSearch_TheGuardStillFilters")()
	root, ignore, secret := fixtureCorpus(t)
	res, err := Search(context.Background(), Request{Question: "TOP-SECRET-DO-NOT-LEAK", Root: root, IgnorePatterns: ignore})
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	for _, p := range res.Passages {
		if strings.Contains(p.Text, secret) || strings.Contains(p.Path, "leak") {
			t.Errorf("a guarded file came back: %+v", p)
		}
	}
}
