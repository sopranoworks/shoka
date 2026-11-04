package lexeme

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"math/rand"
	"runtime"
	"strings"
	"testing"
)

// mixedText is a deterministic document that exercises every path a run can take: spaced
// words, identifiers split at the underscore, digits, upper-case and non-ASCII Latin and
// Greek, kana and kanji sentences the dictionary places, runs it cannot place, a label glued
// to a Japanese phrase ("項目ANを実装"), a Latin word glued to a particle, a script this
// package has no dictionary for, an invalid byte, and one run with no separator in it at
// all. It is generated rather than committed so that its size is a parameter.
func mixedText(seed int64, bytes int) string {
	rng := rand.New(rand.NewSource(seed))
	latin := []string{"Shoka", "index", "handler_agent", "v2", "MCP", "Éclair", "ΣΊΣΥΦΟΣ", "naïve", "ÀÉÎ", "12345", "a", "of", "the", "and", "search", "BM25", "Rohrpost"}
	jp := []string{"今日は良い天気ですね", "設定を確認する", "リランカーの再ランク付けを有効にする", "項目ANを実装", "Rohrpostの実装", "文档检索系统", "案Aを採用", "ファイルを書き込む", "インデックスの構築", "สวัสดีครับ", "한국어 문장입니다"}
	punct := []string{" ", " ", " ", ", ", ". ", "\n", "\n\n", "。", "、", " - ", "\"", "(", ")"}
	var b strings.Builder
	for b.Len() < bytes {
		switch rng.Intn(10) {
		case 0, 1, 2, 3:
			b.WriteString(latin[rng.Intn(len(latin))])
		case 4, 5, 6:
			b.WriteString(jp[rng.Intn(len(jp))])
		case 7:
			for i, n := 0, 5+rng.Intn(40); i < n; i++ {
				b.WriteRune(rune(0x4e00 + rng.Intn(3000)))
			}
		case 8:
			b.WriteString("\xff\xfe broken \xc3")
		case 9:
			for i, n := 0, 5+rng.Intn(20); i < n; i++ {
				b.WriteRune(rune(0x3041 + rng.Intn(80)))
			}
		}
		b.WriteString(punct[rng.Intn(len(punct))])
	}
	// one run with nothing to break it, long enough to make a run's own buffers matter
	for i := 0; i < 20000; i++ {
		b.WriteRune(rune(0x4e00 + (i*7919)%4000))
	}
	return b.String()
}

func tokenStreamHash(text string) (string, int) {
	h := sha256.New()
	n := 0
	for t := range Tokens(text) {
		fmt.Fprintf(h, "%q|%d|%d|%v\n", t.Text, t.Off, t.Len, t.Ordinary)
		n++
	}
	return hex.EncodeToString(h.Sum(nil))[:24], n
}

// TestTokenStreamIsUnchanged pins the whole token stream — text, span and flag, in order —
// over a document that takes every path a run can take. The hash was taken from the
// implementation before the run's buffers were reused (2026-11-04, at 020a963f);
// a change to how a run is built must leave it where it is.
func TestTokenStreamIsUnchanged(t *testing.T) {
	for _, c := range []struct {
		seed  int64
		bytes int
		want  string
		n     int
	}{
		{1, 1 << 10, "fa2de187822b360a5a75a421", 20232},
		{2, 1 << 16, "9fa5a345000cc5f1e7e546a9", 35248},
		{3, 1 << 20, "c252f2149dab438a7b75720b", 266931},
	} {
		got, n := tokenStreamHash(mixedText(c.seed, c.bytes))
		t.Logf("GOLDEN seed=%d bytes=%d hash=%s tokens=%d", c.seed, c.bytes, got, n)
		if c.want != "" && (got != c.want || n != c.n) {
			t.Errorf("seed %d: token stream changed: %s (%d tokens), want %s (%d)", c.seed, got, n, c.want, c.n)
		}
	}
}

// TestARunCostsNoAllocationOfItsOwn pins that building the runs of a text does not allocate
// per run. Tokens used to make four slices on the way to holding a six-letter word's runes
// and offsets, so a megabyte of ordinary prose was tens of megabytes of allocation before
// any token was named. What a token costs now is its own text, which unclaimed makes with
// string(r.runes), and that is one allocation.
func TestARunCostsNoAllocationOfItsOwn(t *testing.T) {
	rng := rand.New(rand.NewSource(3))
	var b strings.Builder
	for b.Len() < 1<<20 {
		for n := 3 + rng.Intn(8); n > 0; n-- {
			b.WriteByte(byte('a' + rng.Intn(26)))
		}
		b.WriteByte(' ')
	}
	text := b.String()

	tokens := 0
	for range Tokens(text) {
		tokens++
	}
	var m0, m1 runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&m0)
	for range Tokens(text) {
	}
	runtime.ReadMemStats(&m1)
	mallocs := m1.Mallocs - m0.Mallocs
	t.Logf("%d tokens, %d allocations", tokens, mallocs)
	// One allocation a token (its text) and a handful for the scan itself.
	if limit := uint64(tokens) + 64; mallocs > limit {
		t.Errorf("%d tokens took %d allocations, want at most one each (%d): a run is allocating storage of its own", tokens, mallocs, limit)
	}
	// And the bytes: a token's text is a few bytes rounded up to an allocation class, so
	// the whole scan is a small multiple of the text, where it used to be about thirty times
	// it.
	if bytes := m1.TotalAlloc - m0.TotalAlloc; bytes > 4*uint64(len(text)) {
		t.Errorf("tokenising %d bytes allocated %d bytes, want no more than four times the text's length", len(text), bytes)
	}
}
