package utils

import "github.com/sopranoworks/shoka/pkg/reposcaffold"

// IsValidName checks if a name (namespace or project name) is valid. It
// delegates to the shared reposcaffold.IsValidName (promoted 2026-07-22) so
// Shoka and the rest of the service family enforce one validation rule rather
// than hand-copied parallel ones. Allowed characters: alphanumeric, hyphens,
// underscores, and dots — matching the practical GitHub repository naming set.
// Additional rules:
//   - not empty, max 100 characters
//   - not "." or ".." (filesystem reserved)
//   - must not start with "." (dot-prefixed dirs are Shoka-internal)
//   - must not end with ".git" (Git convention)
//   - "@" is excluded (reserved for @-prefixed sibling DB filenames)
func IsValidName(name string) bool {
	return reposcaffold.IsValidName(name)
}
