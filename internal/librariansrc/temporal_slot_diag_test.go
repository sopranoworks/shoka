package librariansrc_test

import (
	"os"

	"github.com/sopranoworks/shoka/pkg/librarian"
)

func slotEnv(k, d string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return d
}

// eligibility decides which hits outside the top-N may win the slot. Each rule under
// evaluation is one of these.
type eligibility func(hits []librarian.Hit, cov librarian.SearchCoverage, i int) bool
