package libbench

// A LAND is a generated corpus written to disk once and measured against many times
// (2026-08-11 directive "persistent lands").
//
// # What a land buys, measured rather than assumed
//
// The directive's premise is that regenerating a fixed-seed corpus before every sweep spends
// sweep time. The recorded sweeps say otherwise, and the numbers are in the reports they
// wrote: generation costs 0.01–0.11 s of a ~1700 s sweep. Writing the corpus costs ~0.5 s.
// Indexing — embedding ~2150 chunk texts — costs ~107 s. Inference costs 1340–1880 s, which
// is 92–95 % of the whole.
//
// So a land cannot make a sweep meaningfully faster: the in-memory VectorCache does not
// persist across processes, so a loaded land still pays the ~107 s index, and what it
// actually removes is ~0.6 s. That is stated here, in the file that implements the
// mechanism, so nobody reads the existence of lands as evidence of a speedup.
//
// What a land DOES buy is identity. A corpus on disk with a content hash over its documents
// and questions is CITABLE: a report naming a land can be re-run against exactly the bytes
// that were measured, and the loader refuses a land whose contents have drifted from its
// manifest. That is worth having on its own — the previous report had to correct a
// fingerprint that was asserted and never measured — and it does not depend on the speed
// claim being true.
//
// # Immutable
//
// A land is written once. Changing one means writing a new land under a new name, never
// editing in place: a measurement citing a land must be re-runnable against what was
// measured. The loader never regenerates, upgrades or repairs a land — a land built by an
// older generator stays valid and stays measurable, and if that matters it is a decision to
// make in the open by building a new land.

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// LandManifestName and LandDocumentsDir are the land's fixed layout.
const (
	LandManifestName = "land.json"
	LandDocumentsDir = "documents"
)

// LandManifest is everything about a land except the document bodies, which live under
// documents/ so a land is readable with an editor rather than only through this package.
type LandManifest struct {
	// Name is the land's directory name, recorded inside it too so a copied land still
	// says what it is.
	Name string `json:"name"`

	// GeneratorCommit is the git commit of the generator that produced this land. It is
	// recorded, never enforced: a land built by an older generator stays valid, and the
	// loader must not silently regenerate or upgrade one.
	GeneratorCommit string `json:"generator_commit"`

	// Spec and Seed are what would rebuild it, and Fingerprint is the generator's own
	// identity for the corpus. Together with ContentHash they are what makes a land
	// citable: a report naming a land can be checked by rebuilding from these and
	// comparing hashes.
	Spec        Spec   `json:"spec"`
	Seed        uint64 `json:"seed"`
	Fingerprint string `json:"fingerprint"`

	// ContentHash covers the DOCUMENTS AND QUESTIONS, and the loader verifies it. See
	// landContentHash for exactly what goes into it.
	ContentHash string `json:"content_hash"`

	Documents int `json:"documents"`
	Questions int `json:"questions"`

	// Census is the per-condition count, carried so a land's coverage can be read without
	// loading it — a group of three and a group of three hundred read identically in a
	// table otherwise.
	Census map[string]map[string]int `json:"census"`

	// Docs is the document metadata (path, kind, time, topic, shape, overlap, facets). The
	// bodies are NOT here; GenDocument.Lines is json:"-" and the text lives on disk.
	Docs []GenDocument `json:"docs"`

	// Manifest is the ground truth for every question.
	Manifest []GenQuestion `json:"manifest"`
}

// landContentHash is the identity of a land's CONTENT: every document's path and bytes, and
// the questions.
//
// It hashes a canonical rendering — documents sorted by path, each as "path\x00sha256(text)",
// then the questions as compact JSON — so it does not depend on map iteration order, on
// filesystem order, or on how the manifest happens to be indented. Anything that changes a
// document body, adds or removes a document, or changes a question changes the hash.
//
// Document METADATA (kind, time, shape) is deliberately outside the hash: it is carried in
// the manifest, and the hash exists to answer "are these the bytes that were measured".
func landContentHash(docs []GenDocument, questions []GenQuestion) (string, error) {
	ordered := make([]GenDocument, len(docs))
	copy(ordered, docs)
	sort.Slice(ordered, func(i, j int) bool { return ordered[i].Path < ordered[j].Path })

	h := sha256.New()
	for _, d := range ordered {
		body := sha256.Sum256([]byte(d.Text()))
		fmt.Fprintf(h, "%s\x00%s\n", d.Path, hex.EncodeToString(body[:]))
	}
	qs, err := json.Marshal(questions)
	if err != nil {
		return "", fmt.Errorf("hash questions: %w", err)
	}
	h.Write([]byte("\x00questions\x00"))
	h.Write(qs)
	return "sha256:" + hex.EncodeToString(h.Sum(nil)), nil
}

// landSafePath rejects a document path that would escape the land directory. Generated paths
// never do; a land read from disk is input, and input is checked.
func landSafePath(p string) error {
	if p == "" || strings.HasPrefix(p, "/") || filepath.IsAbs(p) {
		return fmt.Errorf("land: unsafe document path %q", p)
	}
	clean := filepath.Clean(p)
	if clean != p || clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
		return fmt.Errorf("land: unsafe document path %q", p)
	}
	return nil
}

// WriteLand writes a corpus to dir as a land.
//
// It REFUSES to write a corpus that does not pass its own self-checks. That is the point of
// doing it here: a land that failed its condition checks must not reach disk, because
// everything downstream treats a land on disk as vouched for. Generate already refuses such
// a corpus, so this is a second gate on the same property for a corpus that arrived by any
// other route.
//
// It also refuses to overwrite an existing land. Lands are immutable; changing one means a
// new name.
func WriteLand(dir, name, generatorCommit string, c *GenCorpus) (*LandManifest, error) {
	if c == nil {
		return nil, fmt.Errorf("land: nil corpus")
	}
	if err := c.selfCheck(); err != nil {
		return nil, fmt.Errorf("land %s: refusing to write a corpus that fails its own check: %w", name, err)
	}
	if _, err := os.Stat(filepath.Join(dir, LandManifestName)); err == nil {
		return nil, fmt.Errorf("land %s: %s already exists; lands are immutable, write a new name",
			name, filepath.Join(dir, LandManifestName))
	}

	hash, err := landContentHash(c.Docs, c.Questions)
	if err != nil {
		return nil, err
	}
	man := &LandManifest{
		Name: name, GeneratorCommit: generatorCommit,
		Spec: c.Spec, Seed: c.Seed, Fingerprint: c.Fingerprint(),
		ContentHash: hash,
		Documents:   len(c.Docs), Questions: len(c.Questions),
		Census:   c.Conditions(),
		Docs:     c.Docs,
		Manifest: c.Questions,
	}

	for _, d := range c.Docs {
		if err := landSafePath(d.Path); err != nil {
			return nil, err
		}
		full := filepath.Join(dir, LandDocumentsDir, filepath.FromSlash(d.Path))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			return nil, fmt.Errorf("land %s: %w", name, err)
		}
		if err := os.WriteFile(full, []byte(d.Text()), 0o644); err != nil {
			return nil, fmt.Errorf("land %s: %w", name, err)
		}
	}

	blob, err := json.MarshalIndent(man, "", " ")
	if err != nil {
		return nil, err
	}
	// The manifest is written LAST, so an interrupted write leaves a land without a
	// manifest — which LoadLand refuses — rather than a manifest describing documents that
	// are not all there.
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(dir, LandManifestName), blob, 0o644); err != nil {
		return nil, err
	}
	return man, nil
}

// LoadLand reads a land and returns it as a corpus, VERIFYING its identity first.
//
// Three checks, in this order, and a failure of any of them is an error rather than a
// repair:
//
//  1. every document named in the manifest is on disk and readable;
//  2. the content hash over what is actually on disk equals the one the manifest recorded;
//  3. the corpus still satisfies its own condition self-checks.
//
// It NEVER regenerates. A loader that fell back to in-process generation on a mismatch would
// reproduce every recorded number perfectly and prove nothing at all, which is precisely the
// broken measurement this directive warns about — so there is no generation path in this
// function to fall back to.
func LoadLand(dir string) (*GenCorpus, *LandManifest, error) {
	blob, err := os.ReadFile(filepath.Join(dir, LandManifestName))
	if err != nil {
		return nil, nil, fmt.Errorf("land %s: %w", dir, err)
	}
	var man LandManifest
	if err := json.Unmarshal(blob, &man); err != nil {
		return nil, nil, fmt.Errorf("land %s: unreadable manifest: %w", dir, err)
	}
	if len(man.Docs) != man.Documents {
		return nil, nil, fmt.Errorf("land %s: manifest says %d documents and lists %d",
			dir, man.Documents, len(man.Docs))
	}

	docs := make([]GenDocument, 0, len(man.Docs))
	for _, d := range man.Docs {
		if err := landSafePath(d.Path); err != nil {
			return nil, nil, err
		}
		body, rerr := os.ReadFile(filepath.Join(dir, LandDocumentsDir, filepath.FromSlash(d.Path)))
		if rerr != nil {
			return nil, nil, fmt.Errorf("land %s: %w", dir, rerr)
		}
		// Text() rejoins Lines with "\n" and appends one, which is exactly how the bytes
		// were written; splitting off that final newline restores the same Lines.
		text := strings.TrimSuffix(string(body), "\n")
		d.Lines = strings.Split(text, "\n")
		docs = append(docs, d)
	}

	c := &GenCorpus{
		Seed: man.Seed, Spec: man.Spec,
		Questions: man.Manifest, Docs: docs,
	}
	for _, d := range c.Docs {
		c.Bytes += len(d.Text())
	}

	hash, err := landContentHash(c.Docs, c.Questions)
	if err != nil {
		return nil, nil, err
	}
	if hash != man.ContentHash {
		return nil, nil, fmt.Errorf(
			"land %s: content hash mismatch — the documents on disk are not the ones this manifest describes\n  manifest: %s\n  on disk:  %s",
			dir, man.ContentHash, hash)
	}
	if err := c.selfCheck(); err != nil {
		return nil, nil, fmt.Errorf("land %s: loaded corpus fails its own check: %w", dir, err)
	}
	return c, &man, nil
}

// LandFingerprintMatches reports whether a loaded land's corpus still hashes to the
// generator fingerprint its manifest recorded.
//
// It is separate from LoadLand's checks because it answers a different question. The content
// hash asks "are these the bytes the manifest describes"; this asks "does the generator's
// own identity for this corpus still agree", which is what lets a land be compared against a
// fingerprint recorded in an earlier report.
func LandFingerprintMatches(c *GenCorpus, man *LandManifest) bool {
	return man.Fingerprint == "" || c.Fingerprint() == man.Fingerprint
}

// LandNames lists the lands under root, for a harness that wants to say which are available.
func LandNames(root string) ([]string, error) {
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		if _, serr := os.Stat(filepath.Join(root, e.Name(), LandManifestName)); serr == nil {
			out = append(out, e.Name())
		}
	}
	sort.Strings(out)
	return out, nil
}

// landDocCount counts the document files actually present under a land, so a check can
// compare the tree against the manifest rather than the manifest against itself.
func landDocCount(dir string) (int, error) {
	n := 0
	root := filepath.Join(dir, LandDocumentsDir)
	err := filepath.WalkDir(root, func(_ string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() {
			n++
		}
		return nil
	})
	return n, err
}
