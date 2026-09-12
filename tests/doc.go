// Package tests holds the root module's end-to-end and integration suite.
//
// # A bare package run reaches a real backend (open.md item AM)
//
// TestLibrarianE2E_MCP (librarian_e2e_test.go) carries no `-run` guard of its own:
// `go test ./tests` and `go test ./tests/...` both activate it, and it dials the backend
// internal/librariansrc/testdata/embedder.yaml names — never SHOKA_CONFIG, never a
// deployment's own configuration. A session working under a no-contact directive must
// scope with `-run` or skip this package; there is no package-level guard that does it
// for you. manifest/never.md's *Test invocation* states which invocations reach a
// backend generally; this says it where a session actually reads it before typing the
// command.
package tests
