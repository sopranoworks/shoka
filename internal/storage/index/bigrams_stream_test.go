package index

import (
	"math/rand"
	"reflect"
	"runtime"
	"sort"
	"strings"
	"testing"

	"github.com/sopranoworks/shoka/pkg/testspan"
)

// referenceBigrams is Bigrams as it was written before it stopped holding the lower-cased
// copy, the rune slice and a map sized for the number of positions. It is the specification
// the streaming form is held to, and it is kept here, in a test, so that the comparison
// does not depend on anyone remembering what the old one did.
func referenceBigrams(s string) []string {
	runes := []rune(strings.ToLower(s))
	if len(runes) < 2 {
		return nil
	}
	set := make(map[string]struct{}, len(runes)-1)
	for i := 0; i+1 < len(runes); i++ {
		set[string(runes[i:i+2])] = struct{}{}
	}
	out := make([]string, 0, len(set))
	for bg := range set {
		out = append(out, bg)
	}
	sort.Strings(out)
	return out
}

// TestBigramsMatchTheReference compares Bigrams with the implementation it replaced over
// the inputs where a difference could hide: invalid UTF-8 (which both read as U+FFFD),
// upper-case letters outside ASCII (whose lower case is a different length in bytes), the
// shortest inputs, supplementary-plane runes, and a few thousand random strings drawn from
// an alphabet that mixes all of them.
func TestBigramsMatchTheReference(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestBigramsMatchTheReference")()
	fixed := []string{
		"", "a", "ab", "aA", "abab", "HEllo", "日本語", "日", "İstanbul", "ΣΊΣΥΦΟΣ", "ÀÉÎ ÕÜ", "\xff", "\xff\xfe", "a\xffb",
		"\xc3", "\xc3\x28", "ok\xe2\x82", "\U0001F600\U0001F601\U0001F600", "x\u0000y", "��", "a�\xffb",
		strings.Repeat("ab", 1000), strings.Repeat("日本", 1000), "Rohrpostの実装\n\nMCP設定",
	}
	for _, s := range fixed {
		if got, want := Bigrams(s), referenceBigrams(s); !reflect.DeepEqual(got, want) {
			t.Errorf("Bigrams(%q) = %q, want %q", s, got, want)
		}
	}
	alphabet := []string{"a", "B", "z", "É", "é", "Σ", "ς", "İ", "日", "本", "あ", "ア", " ", "\n", "\xff", "\xc3", "\U0001F600", "_", "9"}
	rng := rand.New(rand.NewSource(1))
	for i := 0; i < 3000; i++ {
		var b strings.Builder
		for n := rng.Intn(40); n > 0; n-- {
			b.WriteString(alphabet[rng.Intn(len(alphabet))])
		}
		s := b.String()
		if got, want := Bigrams(s), referenceBigrams(s); !reflect.DeepEqual(got, want) {
			t.Fatalf("Bigrams(%q) = %q, want %q", s, got, want)
		}
	}
}

// TestBigramsHoldsThePairsAndNotTheLength pins what the set costs: it is a function of how
// many DISTINCT pairs a text has, not of how long it is. A text of a small alphabet repeated
// to several megabytes has a few hundred pairs, and building its set must allocate a small
// multiple of nothing but the text's own length. The implementation this replaced allocated
// about sixty times the text (a map sized for every position, a rune slice, a lower-cased
// copy), and a four-megabyte file was most of a gigabyte of garbage before it reached the
// index.
func TestBigramsHoldsThePairsAndNotTheLength(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestBigramsHoldsThePairsAndNotTheLength")()
	rng := rand.New(rand.NewSource(2))
	var b strings.Builder
	for b.Len() < 4<<20 {
		for n := 3 + rng.Intn(8); n > 0; n-- {
			b.WriteByte(byte('a' + rng.Intn(26)))
		}
		b.WriteByte(' ')
	}
	text := b.String()

	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	got := Bigrams(text)
	runtime.ReadMemStats(&after)
	allocated := after.TotalAlloc - before.TotalAlloc

	if len(got) == 0 || len(got) > 27*27 {
		t.Fatalf("the text has at most 27*27 distinct pairs, Bigrams returned %d", len(got))
	}
	// The text is not copied and no per-position structure is built; what is allocated is
	// the set of pairs (a few hundred entries) and the result. A quarter of the text's
	// length is generous for that and far below one copy of it.
	if limit := uint64(len(text)) / 4; allocated > limit {
		t.Errorf("Bigrams of a %d-byte text over %d pairs allocated %d bytes, want at most %d: something proportional to the text is being built", len(text), len(got), allocated, limit)
	}
}
