package server

import (
	"bytes"
	"io/fs"
	"testing"
)

// TestDistBundleHasNoStrayKanji guards against the decorative literal kanji 蕉
// (U+8549) appearing in the brand, of which it is no part.
// This walks the ACTUAL embedded server/dist tree (what the
// running server serves) and fails if the codepoint appears in any asset — catching
// it at the shipped-artifact level, independent of the source-level
// Vitest component tests.
func TestDistBundleHasNoStrayKanji(t *testing.T) {
	needle := []byte(string(rune(0x8549))) // 蕉, UTF-8 E8 95 89

	checked := 0
	err := fs.WalkDir(DistFS, "dist", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		data, readErr := fs.ReadFile(DistFS, path)
		if readErr != nil {
			return readErr
		}
		checked++
		if bytes.Contains(data, needle) {
			t.Errorf("embedded bundle file %q contains the stray kanji U+8549 (蕉); remove it from web/src and rebuild server/dist", path)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk embedded dist: %v", err)
	}
	if checked == 0 {
		t.Fatal("no embedded dist files were checked — is server/dist built and embedded?")
	}
}

// TestDistBundleHasNoRepositoryWording guards Shoka's terminology: its terms are
// project + namespace, so the Web UI must not use GitHub-style "repository" wording
// (the list heading "Repositories", the brand label "Back to repositories", the
// sidebar "Choose a repository"). This walks the ACTUAL embedded server/dist tree
// and fails if any of those specific removed phrases reappear in a shipped asset —
// catching a stale (un-rebuilt) bundle at the artifact level, independent of the
// source-level Vitest tests. The needles are the exact removed user-facing strings
// (not the bare word "repository"), so legitimate "project"/"namespace" copy never
// false-positives.
func TestDistBundleHasNoRepositoryWording(t *testing.T) {
	needles := [][]byte{
		[]byte("Repositories"),         // the list heading
		[]byte("Choose a repository"),  // the sidebar empty-state prompt
		[]byte("Back to repositories"), // the brand label + project-page back link
	}

	checked := 0
	err := fs.WalkDir(DistFS, "dist", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		data, readErr := fs.ReadFile(DistFS, path)
		if readErr != nil {
			return readErr
		}
		checked++
		for _, needle := range needles {
			if bytes.Contains(data, needle) {
				t.Errorf("embedded bundle file %q contains the removed repository wording %q; replace it with Shoka's project/namespace terms in web/src and rebuild server/dist", path, needle)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk embedded dist: %v", err)
	}
	if checked == 0 {
		t.Fatal("no embedded dist files were checked — is server/dist built and embedded?")
	}
}
