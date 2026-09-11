package libbench

import (
	"strings"
	"testing"

	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/require"
)

// denseSpec is DefaultSpec with the dense-line condition on, small enough to generate fast.
func denseSpec(fraction float64, bytes int) Spec {
	s := DefaultSpec()
	s.Seed = 20260904
	s.Documents = 60
	s.Questions = 12
	s.DenseLineFraction = fraction
	s.DenseLineBytes = bytes
	return s
}

// TestASpecWithNoDenseLineGeneratesWhatItDid is the compatibility half: the condition is
// off by default, so every land and every sweep written before it is byte-identical.
func TestASpecWithNoDenseLineGeneratesWhatItDid(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestASpecWithNoDenseLineGeneratesWhatItDid")()
	spec := denseSpec(0, 0)
	a, err := Generate(spec)
	require.NoError(t, err)
	for _, d := range a.Docs {
		require.Zero(t, d.DenseLineBytes, "%s carries a dense line under a spec that asked for none", d.Path)
		require.NotContains(t, d.Text(), denseSectionHeading)
	}
	require.NotContains(t, a.Conditions(), "dense_line", "the axis is reported only when it is present")
}

// TestTheDenseLineIsInEveryKindAndInAShareOfIt holds the balance the condition promises:
// the share is taken WITHIN each kind, so the answering documents carry it too.
func TestTheDenseLineIsInEveryKindAndInAShareOfIt(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheDenseLineIsInEveryKindAndInAShareOfIt")()
	c, err := Generate(denseSpec(0.1, 40000))
	require.NoError(t, err)

	total, byKind := 0, map[string][2]int{}
	for _, d := range c.Docs {
		k := byKind[d.Kind]
		k[1]++
		if d.DenseLineBytes > 0 {
			k[0]++
			total++
		}
		byKind[d.Kind] = k
	}
	require.NotZero(t, total)
	for kind, k := range byKind {
		require.NotZero(t, k[0], "kind %q carries no dense line at all", kind)
		require.Less(t, k[0], k[1], "kind %q carries a dense line in EVERY document", kind)
	}
	require.Contains(t, c.Conditions(), "dense_line")
}

// TestTheDenseLineIsOneLineOfTheDocumentsOwnWords is the property itself: one line, at
// least the requested length, no newline inside it, and made of words the document already
// used.
func TestTheDenseLineIsOneLineOfTheDocumentsOwnWords(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheDenseLineIsOneLineOfTheDocumentsOwnWords")()
	const want = 40000
	c, err := Generate(denseSpec(0.1, want))
	require.NoError(t, err)

	checked := 0
	for _, d := range c.Docs {
		if d.DenseLineBytes == 0 {
			continue
		}
		checked++
		lines := d.Lines
		last := lines[len(lines)-1]
		require.Equal(t, d.DenseLineBytes, len(last))
		require.GreaterOrEqual(t, len(last), want)
		require.NotContains(t, last, "\n")
		require.Equal(t, denseSectionHeading, lines[len(lines)-3])
		require.Contains(t, last, densePunctuation)

		// Its words are the document's, not a second vocabulary.
		before := docWords(lines[:len(lines)-4])
		have := map[string]bool{}
		for _, w := range before {
			have[w] = true
		}
		for _, w := range docWords([]string{last}) {
			require.True(t, have[w], "dense line word %q is not in the document", w)
		}
	}
	require.NotZero(t, checked)
}

// TestTheDenseLineIsReproducibleFromItsSeed — a land is citable only if the bytes are a
// function of the seed.
func TestTheDenseLineIsReproducibleFromItsSeed(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheDenseLineIsReproducibleFromItsSeed")()
	a, err := Generate(denseSpec(0.1, 8000))
	require.NoError(t, err)
	b, err := Generate(denseSpec(0.1, 8000))
	require.NoError(t, err)
	require.Equal(t, len(a.Docs), len(b.Docs))
	for i := range a.Docs {
		require.Equal(t, a.Docs[i].Path, b.Docs[i].Path)
		require.Equal(t, a.Docs[i].DenseLineBytes, b.Docs[i].DenseLineBytes)
		require.Equal(t, a.Docs[i].Text(), b.Docs[i].Text())
	}
}

// TestADenseLineIsRefusedBySpecOnItsOwn — the two fields are one condition.
func TestADenseLineIsRefusedBySpecOnItsOwn(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestADenseLineIsRefusedBySpecOnItsOwn")()
	_, err := Generate(denseSpec(0.1, 0))
	require.Error(t, err)
	require.Contains(t, err.Error(), "DenseLineBytes")
	_, err = Generate(denseSpec(1.5, 100))
	require.Error(t, err)
	require.Contains(t, err.Error(), "DenseLineFraction")
}

// TestTheDenseLineIsMostlyPunctuation is what makes the condition what it is: the bytes a
// word-piece tokeniser makes one token of each are the majority, so a chunk cut from the
// line carries several times the tokens the same bytes of prose would.
//
// It asserts a RATIO of the line's own bytes and names no endpoint and no limit.
func TestTheDenseLineIsMostlyPunctuation(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheDenseLineIsMostlyPunctuation")()
	c, err := Generate(denseSpec(0.1, 40000))
	require.NoError(t, err)
	for _, d := range c.Docs {
		if d.DenseLineBytes == 0 {
			continue
		}
		line := d.Lines[len(d.Lines)-1]
		punct := 0
		for _, r := range line {
			if strings.ContainsRune(densePunctuation, r) {
				punct++
			}
		}
		require.Greater(t, float64(punct)/float64(len(line)), 0.5,
			"%s: the dense line is %d punctuation of %d bytes", d.Path, punct, len(line))
	}
}
