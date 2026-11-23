//go:build devtool && !linux

package main

import (
	"fmt"
	"os"
)

// This orchestrator's guarantees are Linux's: a process group that a supervisor outside it
// can signal, PR_SET_PDEATHSIG, and rlimits inherited across fork and exec. Rather than run
// with a weaker guarantee that reads the same in a report, it refuses.
func runSupervise([]string) int {
	fmt.Fprintln(os.Stderr, "shoka-test: the supervisor requires Linux")
	return 203
}

func superviseAvailable() bool { return false }
