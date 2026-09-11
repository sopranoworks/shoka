//go:build ignore

// Package badanalyser is a DELIBERATELY-BAD fixture for the analyser-seam self-test
// (TestAnalyserSeamScannersDetectViolations). It imports a morphological analyser from
// outside internal/lexeme — exactly what TestAnalysersConfinedToTheLexemeSeam forbids. It
// lives under testdata/, which the go tool ignores, so it never compiles and never breaks
// the build; the self-test scans it explicitly to prove the detector fires. Do NOT "fix"
// this import — its presence here is the test fixture.
package badanalyser

import (
	_ "github.com/ikawaha/kagome/v2/tokenizer"
)
