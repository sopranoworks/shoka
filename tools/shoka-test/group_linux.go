//go:build devtool && linux

package main

import (
	"errors"
	"syscall"
)

// groupStillThere is the orchestrator's own verification, asked of the kernel. Exit is
// observed, never asserted: a report says the group is empty because kill(-pgid, 0) said
// ESRCH, not because a signal was issued.
func groupStillThere(pgid int) bool {
	err := syscall.Kill(-pgid, 0)
	if err == nil {
		return true
	}
	return !errors.Is(err, syscall.ESRCH)
}
