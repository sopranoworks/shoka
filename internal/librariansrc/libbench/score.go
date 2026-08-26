package libbench

import (
	"regexp"
	"strings"
	"unicode"
)

// controlTokenRe matches leaked chat-template control tokens (e.g. <|end|>) — the
// same pattern the gate tests and the librarian's own strip use.
var controlTokenRe = regexp.MustCompile(`<\|[^|]*\|>`)

// harmonyMarkerRe flags a leaked gpt-oss harmony commentary/analysis channel or
// tool-routing artifact in ANY delimiter form — a <|channel|> token, a bracketed
// harmony keyword, or the to=functions routing syntax. It must NOT match legit
// 【path†Lx-Ly】 citations, so the bracket arm requires a harmony keyword, not any
// bracket. Mirrors the librarian's own leak signature (loop.go harmonyArtifactRes).
var harmonyMarkerRe = regexp.MustCompile(`<\|channel\|>|to=functions\.|[【\[]\s*(?:commentary|analysis|functions\.(?:search|read|list))`)

// harmonyPresent reports whether s carries a gpt-oss harmony leak artifact.
func harmonyPresent(s string) bool { return harmonyMarkerRe.MatchString(s) }

// NormalizeSpaces replaces every Unicode whitespace rune (U+202F, U+00A0, …) with
// an ASCII space so keyword matching works regardless of the model's output
// encoding (gpt-oss emits U+202F narrow no-break spaces).
func NormalizeSpaces(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) {
			return ' '
		}
		return r
	}, s)
}

// ContainsAny reports whether s contains any of the alternatives.
func ContainsAny(s string, alternatives ...string) bool {
	for _, alt := range alternatives {
		if strings.Contains(s, alt) {
			return true
		}
	}
	return false
}

// The `Element` helper that used to live here is gone (2026-08-26). It recorded a
// substring verdict into a Details map and returned it, which meant every element a
// rubric asked was written inline in a Grade method and could not be asked of anything
// except an answer — so no element had ever been run over the CORPUS it grades, and two
// of `mmlu-multifact`'s were satisfied by a document the case is not about. Elements are
// declared as values now (rubric.go) and applied by Rubric.Apply; leaving the old helper
// exported would leave the shape that produced the defect available to the next case.
