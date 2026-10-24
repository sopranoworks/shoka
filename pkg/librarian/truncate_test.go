package librarian

import (
	"strings"
	"testing"

	"github.com/sopranoworks/shoka/pkg/testspan"
)

// TestTruncateToChars pins the primitive: it cuts on a rune boundary, marks the
// cut, reports the loss, and leaves a fitting string untouched.
func TestTruncateToChars(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTruncateToChars")()
	t.Run("under the limit is untouched", func(t *testing.T) {
		got, dropped := TruncateToChars("hello", 10)
		if got != "hello" || dropped != 0 {
			t.Errorf("got (%q, %d), want (\"hello\", 0)", got, dropped)
		}
	})

	t.Run("over the limit is cut and marked", func(t *testing.T) {
		got, dropped := TruncateToChars("abcdefghij", 4)
		if !strings.HasPrefix(got, "abcd") {
			t.Errorf("got %q, want it to start with the first 4 chars", got)
		}
		if !strings.Contains(got, "truncated 6 chars") {
			t.Errorf("got %q, want an inline marker naming the loss", got)
		}
		if dropped != 6 {
			t.Errorf("dropped = %d, want 6", dropped)
		}
	})

	t.Run("cuts on a rune boundary, never mid-character", func(t *testing.T) {
		// Each of these is 3 bytes and 1 rune; a byte-level cut would corrupt them.
		s := "日本語のテキスト"
		got, dropped := TruncateToChars(s, 3)
		if !strings.HasPrefix(got, "日本語") {
			t.Errorf("got %q, want the first three runes intact", got)
		}
		if !utf8Valid(got) {
			t.Errorf("got %q, which is not valid UTF-8 — the cut split a rune", got)
		}
		if dropped != 5 {
			t.Errorf("dropped = %d runes, want 5", dropped)
		}
	})

	t.Run("zero budget drops everything and says so", func(t *testing.T) {
		got, dropped := TruncateToChars("abc", 0)
		if got != "" || dropped != 3 {
			t.Errorf("got (%q, %d), want (\"\", 3)", got, dropped)
		}
	})
}

func utf8Valid(s string) bool {
	for _, r := range s {
		if r == '�' {
			return false
		}
	}
	return true
}
