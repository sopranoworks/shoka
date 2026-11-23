//go:build devtool && linux

package main

// The two kernel mechanisms this supervisor rests on, kept here because they are Linux's.

import (
	"os"
	"os/exec"
	"syscall"
)

// childCommand builds the unit's process.
//
//   - Setpgid with a zero Pgid makes the child the LEADER OF A NEW PROCESS GROUP, so
//     everything it spawns is in one group and one kill reaches all of it. This supervisor
//     is deliberately NOT in that group: it has to survive the signals it sends in order to
//     report what happened.
//   - Pdeathsig is the strand the guard pipe cannot cover. If this supervisor is SIGKILLed
//     — by anything, including a mistake — the kernel sends SIGKILL to the child, which is
//     the group leader. The residual hole is stated rather than papered over: a grandchild
//     that survived its own parent would not be reached by Pdeathsig alone, which is why
//     the group sweep exists and why its result is verified.
//
// RLIMITs are applied to this supervisor's own process before the child is started, so the
// child and everything it forks inherits them: an rlimit is per-process and inherited
// across fork and exec, which is what makes it a bound on a TREE rather than on one pid.
func childCommand(o superviseOpts) *exec.Cmd {
	applyLimits(o)
	// NO CONTEXT: this IS the thing that enforces the deadline. supervise() selects on its
	// own timer and kills the process GROUP, which is what a context's kill of the direct
	// child would miss.
	cmd := exec.Command(o.childArgv[0], o.childArgv[1:]...)
	cmd.Stdin = nil
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{
		Setpgid:   true,
		Pgid:      0,
		Pdeathsig: syscall.SIGKILL,
	}
	return cmd
}

// applyLimits sets the bounds a launched unit may hold. Each is the kernel's to enforce, so
// a child that ignores every signal is still bounded:
//
//   - RLIMIT_CPU is CPU-seconds. At the soft limit the kernel raises SIGXCPU; at the hard
//     limit SIGKILL. A runaway spin therefore DIES and its unit fails, rather than the
//     machine stalling. Both are set to the same value so there is no window in which a
//     process catches SIGXCPU and continues.
//   - RLIMIT_NOFILE and RLIMIT_FSIZE bound descriptors and written bytes; a test that fills
//     the disk is the other way a run has eaten a machine.
//   - RLIMIT_CORE is set to zero unconditionally. A killed test binary dumping core is
//     gigabytes written for nothing.
//
// Memory is NOT bounded by an rlimit, deliberately: RLIMIT_AS bounds address space, and the
// race detector reserves terabytes of it, so an RLIMIT_AS small enough to mean anything
// would kill every `-race` unit. Memory is the cgroup's to bound, which is the orchestrator's
// side (see --mem-max), and when no cgroup is available the orchestrator SAYS the bound was
// not obtained rather than implying one.
func applyLimits(o superviseOpts) {
	set := func(res int, v uint64) {
		if v == 0 {
			return
		}
		_ = syscall.Setrlimit(res, &syscall.Rlimit{Cur: v, Max: v})
	}
	set(syscall.RLIMIT_CPU, o.cpuSecs)
	set(syscall.RLIMIT_NOFILE, o.noFile)
	set(syscall.RLIMIT_FSIZE, o.fileSize)
	_ = syscall.Setrlimit(syscall.RLIMIT_CORE, &syscall.Rlimit{Cur: 0, Max: 0})
}
