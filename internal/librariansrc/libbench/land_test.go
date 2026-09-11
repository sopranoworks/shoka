package libbench

// A land's identity has to be CHECKED, not asserted (2026-08-11 directive "persistent
// lands").
//
// The failure these tests exist for is specific and it is named in the directive: a loader
// that silently fell back to in-process generation would reproduce every recorded number
// perfectly and prove nothing. So the tests here do not ask "does a land round-trip" — they
// ask "does the loader REFUSE a land that has drifted", which is the only property that makes
// a land citable in a report.
//
// All hermetic: nothing here writes outside t.TempDir() and nothing runs inference.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func landTestSpec() Spec {
	s := DefaultSpec()
	s.Seed = 0x1A4D
	s.Documents = 120
	s.Questions = 8
	s.NotFoundFraction = 0.25
	s.SupersededFraction = 0.5
	s.SupersededDateRelations = []string{SupDateEarlier, SupDateSameDay}
	s.SupersededRetractions = []bool{false, true}
	s.SupersededBalances = []string{SupBalanceEqual, SupBalanceSkewed}
	s.SupersededRestateEach = 1
	s.SupersededSkewFactor = 4
	return s
}

func writeTestLand(t *testing.T) (string, *GenCorpus, *LandManifest) {
	t.Helper()
	c, err := Generate(landTestSpec())
	require.NoError(t, err)
	dir := filepath.Join(t.TempDir(), "land-under-test")
	man, err := WriteLand(dir, "land-under-test", "deadbeef", c)
	require.NoError(t, err)
	return dir, c, man
}

// TestLand_RoundTripsExactly — a loaded land must be the same corpus, document for document
// and question for question, or every measurement against it is against something else.
func TestLand_RoundTripsExactly(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestLand_RoundTripsExactly")()
	dir, orig, man := writeTestLand(t)

	loaded, lman, err := LoadLand(dir)
	require.NoError(t, err)
	assert.Equal(t, man.ContentHash, lman.ContentHash)
	assert.Equal(t, "deadbeef", lman.GeneratorCommit)

	require.Len(t, loaded.Docs, len(orig.Docs))
	for i := range orig.Docs {
		assert.Equal(t, orig.Docs[i].Path, loaded.Docs[i].Path)
		assert.Equal(t, orig.Docs[i].Text(), loaded.Docs[i].Text(), "document %s", orig.Docs[i].Path)
		assert.Equal(t, orig.Docs[i].Kind, loaded.Docs[i].Kind)
		assert.True(t, orig.Docs[i].Time.Equal(loaded.Docs[i].Time), "document %s time", orig.Docs[i].Path)
	}
	require.Len(t, loaded.Questions, len(orig.Questions))
	for i := range orig.Questions {
		assert.Equal(t, orig.Questions[i].ID, loaded.Questions[i].ID)
		assert.Equal(t, orig.Questions[i].AnswerPath, loaded.Questions[i].AnswerPath)
		assert.Equal(t, orig.Questions[i].MustContain, loaded.Questions[i].MustContain)
		assert.Equal(t, orig.Questions[i].SupersededPath, loaded.Questions[i].SupersededPath)
	}

	// The generator's own identity for the corpus survives the round trip, which is what
	// lets a land be compared against a fingerprint recorded in an earlier report.
	assert.Equal(t, orig.Fingerprint(), loaded.Fingerprint())
	assert.True(t, LandFingerprintMatches(loaded, lman))

	n, err := landDocCount(dir)
	require.NoError(t, err)
	assert.Equal(t, len(orig.Docs), n, "the tree must hold exactly the documents the manifest lists")
}

// TestLand_RefusesAnEditedDocument is THE test. Change one byte of one document and the
// loader must refuse — otherwise "measured against land X" means nothing.
func TestLand_RefusesAnEditedDocument(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestLand_RefusesAnEditedDocument")()
	dir, orig, _ := writeTestLand(t)

	victim := filepath.Join(dir, LandDocumentsDir, filepath.FromSlash(orig.Docs[3].Path))
	body, err := os.ReadFile(victim)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(victim, append(body, []byte("one extra sentence.\n")...), 0o644))

	_, _, err = LoadLand(dir)
	require.Error(t, err, "an edited land must not load")
	assert.Contains(t, err.Error(), "content hash mismatch")
}

// TestLand_RefusesAMissingDocument — a truncated land is a different corpus, not a smaller
// one, and it must not quietly measure as one.
func TestLand_RefusesAMissingDocument(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestLand_RefusesAMissingDocument")()
	dir, orig, _ := writeTestLand(t)
	require.NoError(t, os.Remove(filepath.Join(dir, LandDocumentsDir, filepath.FromSlash(orig.Docs[0].Path))))

	_, _, err := LoadLand(dir)
	require.Error(t, err)
	assert.NotContains(t, err.Error(), "content hash mismatch",
		"a missing file should be reported as missing, not as a hash difference")
}

// TestLand_RefusesAnEditedManifest — the ground truth is as much of the land as the
// documents are, and a question edited after the fact would regrade a recorded run.
func TestLand_RefusesAnEditedManifest(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestLand_RefusesAnEditedManifest")()
	dir, _, _ := writeTestLand(t)
	path := filepath.Join(dir, LandManifestName)
	blob, err := os.ReadFile(path)
	require.NoError(t, err)

	var man LandManifest
	require.NoError(t, json.Unmarshal(blob, &man))
	for i := range man.Manifest {
		if man.Manifest[i].Answerable {
			man.Manifest[i].MustContain = []string{"something-else-entirely"}
			break
		}
	}
	edited, err := json.MarshalIndent(&man, "", " ")
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(path, edited, 0o644))

	_, _, err = LoadLand(dir)
	require.Error(t, err, "an edited manifest must not load")
	assert.Contains(t, err.Error(), "content hash mismatch")
}

// TestLand_NeverRegenerates is the directive's named broken measurement, pinned. A loader
// that fell back to generating from the spec would return a corpus for a land whose
// documents are gone — and would then reproduce every number and prove nothing.
func TestLand_NeverRegenerates(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestLand_NeverRegenerates")()
	dir, _, _ := writeTestLand(t)
	require.NoError(t, os.RemoveAll(filepath.Join(dir, LandDocumentsDir)))

	c, _, err := LoadLand(dir)
	require.Error(t, err, "with its documents gone a land must fail, not regenerate them")
	assert.Nil(t, c)
}

// TestLand_IsImmutable — changing a land means a new name.
func TestLand_IsImmutable(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestLand_IsImmutable")()
	dir, c, _ := writeTestLand(t)
	_, err := WriteLand(dir, "land-under-test", "deadbeef", c)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "immutable")
}

// TestLand_RefusesToWriteACorpusThatFailsItsCheck — a land that failed its own condition
// check must not reach disk, because everything downstream treats a land on disk as vouched
// for.
func TestLand_RefusesToWriteACorpusThatFailsItsCheck(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestLand_RefusesToWriteACorpusThatFailsItsCheck")()
	c, err := Generate(landTestSpec())
	require.NoError(t, err)

	// Break the planted answer the same way the generator's own guard test does.
	broken := *c
	broken.Docs = append([]GenDocument(nil), c.Docs...)
	var target string
	for _, q := range c.Questions {
		if q.Answerable {
			target = q.AnswerPath
			break
		}
	}
	require.NotEmpty(t, target)
	for i := range broken.Docs {
		if broken.Docs[i].Path == target {
			lines := append([]string(nil), broken.Docs[i].Lines...)
			for j := range lines {
				lines[j] = "the answer was removed"
			}
			broken.Docs[i].Lines = lines
		}
	}

	dir := filepath.Join(t.TempDir(), "bad-land")
	_, err = WriteLand(dir, "bad-land", "deadbeef", &broken)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "refusing to write")
	_, statErr := os.Stat(filepath.Join(dir, LandManifestName))
	assert.Error(t, statErr, "no manifest may be left behind for a refused land")
}

// TestLand_RejectsUnsafeDocumentPaths — a land read from disk is input, and a path escaping
// the land directory would have the loader read, and the writer write, outside it.
func TestLand_RejectsUnsafeDocumentPaths(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestLand_RejectsUnsafeDocumentPaths")()
	for _, bad := range []string{"../escape.md", "/etc/passwd", "a/../../b.md", ""} {
		assert.Errorf(t, landSafePath(bad), "path %q must be rejected", bad)
	}
	for _, ok := range []string{"notes/a.md", "a.md", "x/y/z.md"} {
		assert.NoErrorf(t, landSafePath(ok), "path %q must be accepted", ok)
	}
}

// TestLand_HashCoversDocumentsAndQuestions pins what the hash is OVER, because a hash that
// silently ignored part of the land would refuse nothing that mattered.
func TestLand_HashCoversDocumentsAndQuestions(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestLand_HashCoversDocumentsAndQuestions")()
	c, err := Generate(landTestSpec())
	require.NoError(t, err)
	base, err := landContentHash(c.Docs, c.Questions)
	require.NoError(t, err)

	// A changed document body.
	docs := append([]GenDocument(nil), c.Docs...)
	docs[0].Lines = append(append([]string(nil), docs[0].Lines...), "extra")
	changed, err := landContentHash(docs, c.Questions)
	require.NoError(t, err)
	assert.NotEqual(t, base, changed, "a changed document must change the hash")

	// A changed question.
	qs := append([]GenQuestion(nil), c.Questions...)
	qs[0].Text = qs[0].Text + "?"
	changedQ, err := landContentHash(c.Docs, qs)
	require.NoError(t, err)
	assert.NotEqual(t, base, changedQ, "a changed question must change the hash")

	// Order of the document slice must NOT change it: the hash is over content, and a
	// loader reads the tree in whatever order the filesystem gives.
	shuffled := append([]GenDocument(nil), c.Docs...)
	for i, j := 0, len(shuffled)-1; i < j; i, j = i+1, j-1 {
		shuffled[i], shuffled[j] = shuffled[j], shuffled[i]
	}
	same, err := landContentHash(shuffled, c.Questions)
	require.NoError(t, err)
	assert.Equal(t, base, same, "document order must not change the hash")
	assert.True(t, strings.HasPrefix(base, "sha256:"))
}
