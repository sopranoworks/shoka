//go:build ignore

// Package badtag is a DELIBERATELY-BAD fixture for the analyser-seam self-test
// (TestAnalyserSeamScannersDetectViolations). It writes a part-of-speech tag literal
// outside internal/lexeme — the second copy of the stopword rule, reached without
// importing any analyser, which is exactly what the import scanner cannot see and what
// TestNoTagLiteralOutsideTheLexemeSeam forbids. It lives under testdata/, which the go tool
// ignores. Do NOT "fix" this constant — its presence here is the test fixture.
package badtag

// dropped is the rule, written a second time, in a package that imports nothing.
var dropped = map[string]bool{"助詞": true, "助動詞": true}
