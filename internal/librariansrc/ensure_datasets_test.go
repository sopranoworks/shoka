package librariansrc_test

import (
	"testing"

	"github.com/sopranoworks/shoka/internal/librariansrc/libbench"
)

// ensureDatasets is what the live row and the downloaded-haystack diagnostics call for the
// haystack: it is there, or it is fetched into libbench.DatasetRoot() where it stays. cached
// is false only when the haystack is still not whole after the fetch, and then what carries
// the fetch's own failure as well as the account of what is missing — "no route to
// huggingface.co" is a different thing to go and fix from "the cache was never filled".
func ensureDatasets(t *testing.T) (cached bool, what string) {
	t.Helper()
	fetched, what, err := libbench.EnsureDatasets()
	if err != nil {
		return false, what + " (" + err.Error() + ")"
	}
	if fetched {
		t.Logf("the downloaded haystack was not on this machine; FETCHED into %s: %s", libbench.DatasetRoot(), what)
	}
	return true, what
}
