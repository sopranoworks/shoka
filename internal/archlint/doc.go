// Package archlint holds build-enforced architecture invariants for Shoka.
//
// Each is a plain test that fires under `go test ./...` — one of the mandatory
// gates — so none can be bypassed by `--no-verify` of a git hook. Each rule that
// scans the tree also has a self-test pointed at a deliberately-bad fixture under
// testdata/ (which the go tool ignores, so the fixtures never reach a build), and
// refuses to pass when it scans implausibly few files: a green rule whose detector
// silently stopped working is worse than no rule.
//
// The invariants:
//
//   - Anchor 1/2 — go-git may be imported ONLY from internal/storage and the shared
//     pkg/reposcaffold scaffolding seam. All git access is confined behind a
//     business-intent API (2026-06-01 gitwrap directive; 2026-07-22 reposcaffold
//     promotion). TestNoGoGitImportsOutsideStorage.
//   - Anchor 3 — no file in internal/storage may write a git ref through go-git,
//     storer or porcelain. Every ref write goes through the atomic temp+rename
//     funnel, or the 2026-06-02 ref-write race reopens
//     (atomic-ref-write-enforcement directive). TestNoNonAtomicRefWritesInStorage.
//   - Anchor 4 — no file under pkg/ may import the root module. pkg/ is a separate
//     Go module consumed by GitCote and Rohrpost; an import into the root module is
//     a circular module dependency, and it halted the submodule promotion once
//     already (08f4071). TestPkgModuleImportsNothingFromRootModule.
//   - LLM provider SDKs (anthropic-sdk-go, openai-go, genai) are confined to the
//     librarian's pkg/librarian/llm seam, so the rest of the codebase speaks only
//     the seam's neutral types. TestLLMSDKsConfinedToSeam.
//
// One documentation invariant lives here too, because it guards the same module
// boundary Anchor 4 protects: every package directory under pkg/ must have a row in
// pkg/README.md, so the index explaining what pkg/ actually is cannot rot.
// TestPkgReadmeHasNoDrift.
package archlint
