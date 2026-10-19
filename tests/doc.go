// Package tests holds the root module's end-to-end and integration suite.
//
// # A bare package run reaches a real backend
//
// TestLibrarianE2E_MCP (librarian_e2e_test.go) carries no `-run` guard of its own: `go
// test ./tests` and `go test ./tests/...` both activate it, and it dials the backend
// internal/librariansrc/testdata/embedder.yaml names — never SHOKA_CONFIG, never a
// deployment's own configuration. A run that must not contact a backend has to scope
// with `-run` or skip this package; there is no package-level guard that does it for
// you.
package tests
