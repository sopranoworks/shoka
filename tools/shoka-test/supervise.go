//go:build devtool && linux

package main

// The supervisor: the half of the orchestrator that runs beside a launched unit.
//
// WHAT IT IS DESIGNED AGAINST, NAMED
//
// On 2026-08-11 a run started about ten `llama-server` processes, asserted that it had
// stopped them, and had not: two were left in D state holding a socket and a share of the
// GPU, and `kill -9` could not reap them. The kills it did issue named a COMMAND-LINE
// PATTERN, and the report then had to argue that the pattern did not match the operator's
// own judge. The measurement that run existed to take was retracted in full, because its
// independent variable — which server answered — was never established.
// (reports/2026-08-11-same-score-at-any-slot-count-complete.md §0.)
//
// Four things follow, and they are this file:
//
//  1. IDENTITY COMES FROM THE LAUNCH. What may be signalled is the process group this
//     supervisor created for its own child. There is no pkill, no pgrep, no killall, no
//     `ps | grep`, no name match, no command-line match and no port match anywhere in this
//     program. It never looks outside its own child.
//  2. THE GROUP, NOT THE PID. A server that forks, or a `go test` binary that launches a
//     server, leaves children a PID kill does not reach. The child is made a process-group
//     leader and the GROUP is signalled.
//  3. EXIT IS OBSERVED, NEVER ASSERTED. After the group is signalled the supervisor waits
//     for its child and then asks the kernel whether the group still exists
//     (kill(-pgid, 0) == ESRCH). What it reports is that answer.
//  4. A CHILD IT CANNOT ACCOUNT FOR IS A DEFECT TO REPORT, NOT A THING TO HUNT. If the
//     group is still there after SIGKILL — which is what D state looks like — the
//     supervisor says so, with the pgid, and exits non-zero. It does not go looking for
//     processes that resemble its child.
//
// AND ITS OWN DEATH KILLS THE TREE. The orchestrator holds the write end of a pipe whose
// read end this process inherits as fd 3. The orchestrator dying — cleanly, by crash, by
// SIGKILL, or because its terminal went away — closes that write end, and the read here
// returns EOF. That is the signal to kill the group. PR_SET_PDEATHSIG on the child is the
// second strand: the child dies when this process does, for any reason including SIGKILL,
// which the pipe cannot cover.

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// Exit codes this supervisor adds to whatever the child's own were. They are above the
// shell's signal range (128+n) so they cannot be confused with one.
const (
	exitDeadline = 200 // the unit exceeded its deadline and was killed
	exitGuard    = 201 // the orchestrator went away and the unit was killed
	exitUnreaped = 202 // the group survived SIGKILL: a defect, reported, not hunted
	exitLaunch   = 203 // the unit could not be started at all
)

// guardFD is where the orchestrator's pipe arrives. exec.Cmd.ExtraFiles[0] is fd 3.
const guardFD = 3

type superviseOpts struct {
	deadline  time.Duration
	grace     time.Duration
	pgidFile  string
	memFile   string
	cpuSecs   uint64
	noFile    uint64
	fileSize  uint64
	guard     bool
	childArgv []string
}

func runSupervise(argv []string) int {
	fs := flag.NewFlagSet("supervise", flag.ContinueOnError)
	var o superviseOpts
	fs.DurationVar(&o.deadline, "deadline", 10*time.Minute, "kill the unit's process group after this much wall time")
	fs.DurationVar(&o.grace, "grace", 10*time.Second, "how long the group has between SIGINT and SIGKILL")
	fs.StringVar(&o.pgidFile, "pgid-file", "", "write the created process group id here, immediately")
	fs.StringVar(&o.memFile, "mem-file", "", "write the unit's cgroup peak memory and OOM-kill count here when it ends")
	fs.Uint64Var(&o.cpuSecs, "rlimit-cpu", 0, "RLIMIT_CPU in seconds, applied to every process in the unit (0 = unset)")
	fs.Uint64Var(&o.noFile, "rlimit-nofile", 0, "RLIMIT_NOFILE (0 = unset)")
	fs.Uint64Var(&o.fileSize, "rlimit-fsize", 0, "RLIMIT_FSIZE in bytes (0 = unset)")
	fs.BoolVar(&o.guard, "guard", true, "watch fd 3 for the orchestrator's death")
	if err := fs.Parse(argv); err != nil {
		return exitLaunch
	}
	o.childArgv = fs.Args()
	if len(o.childArgv) == 0 {
		fmt.Fprintln(os.Stderr, "supervise: no command")
		return exitLaunch
	}
	return supervise(o)
}

func supervise(o superviseOpts) int {
	// This process ignores the signals it sends to the group, so that signalling the group
	// and surviving to report on it are not in tension. Its own death comes from the guard
	// or from the orchestrator, and both are handled below.
	sigs := make(chan os.Signal, 4)
	signal.Notify(sigs, syscall.SIGINT, syscall.SIGTERM)

	// Read what the unit held, on every way out. The scope this supervisor was launched in
	// is the unit's whole tree and nothing else, so its own peak IS the unit's.
	defer writeMemory(o.memFile)

	cmd := childCommand(o)
	if err := cmd.Start(); err != nil {
		fmt.Fprintf(os.Stderr, "supervise: start: %v\n", err)
		return exitLaunch
	}
	// The identity, and the only identity: the group this launch created. Setpgid with a
	// zero Pgid makes the child its own group leader, so pgid == the child's pid.
	pgid := cmd.Process.Pid
	if o.pgidFile != "" {
		writePgid(o.pgidFile, pgid)
	}
	// When a cgroup memory bound is reached, the kernel picks a victim from the cgroup —
	// and this supervisor is IN that cgroup, because the scope is what the orchestrator
	// wrapped around it. A supervisor chosen as the victim cannot report on its unit, so
	// the unit is made the preferred victim. Raising another process's oom_score_adj is
	// allowed to its own user; lowering one is not, which is why this is done to the child
	// rather than to this process. It is written by pid, immediately after the launch, and
	// it is a control file of this supervisor's own child — not a search of the machine.
	preferAsOOMVictim(pgid)

	waited := make(chan error, 1)
	go func() { waited <- cmd.Wait() }()

	guard := make(chan struct{})
	if o.guard {
		go watchGuard(guard)
	}

	// DERIVED, by the caller, and the derivation is written where the number is chosen:
	// tools/shoka-test's deadlineFor, whose per-unit and per-iteration figures come from the
	// unit's own measured wall clock times -deadline-factor. Nothing is decided here — the
	// supervisor is handed a deadline and enforces it.
	timer := time.NewTimer(o.deadline)
	defer timer.Stop()

	reason := 0
	select {
	case err := <-waited:
		// The child is gone on its own. Its group may not be: sweep it, then verify.
		code := childExit(err)
		if left := sweep(pgid, o.grace); left {
			fmt.Fprintf(os.Stderr, "supervise: process group %d survived SIGKILL after the unit exited\n", pgid)
			return exitUnreaped
		}
		return code
	case <-timer.C:
		fmt.Fprintf(os.Stderr, "supervise: deadline %s exceeded; killing process group %d\n", o.deadline, pgid)
		reason = exitDeadline
	case <-guard:
		fmt.Fprintf(os.Stderr, "supervise: the orchestrator went away; killing process group %d\n", pgid)
		reason = exitGuard
	case s := <-sigs:
		fmt.Fprintf(os.Stderr, "supervise: %v; killing process group %d\n", s, pgid)
		reason = exitGuard
	}

	left := sweep(pgid, o.grace)
	select {
	case <-waited:
	// DERIVED, by the caller: o.grace is -kill-grace, whose default and derivation live with
	// the flag. It is the same grace sweep just used, reused here so the wait for the child
	// to be reaped cannot outlast the wait for its group to die.
	case <-time.After(o.grace):
	}
	if left {
		fmt.Fprintf(os.Stderr, "supervise: process group %d survived SIGKILL\n", pgid)
		return exitUnreaped
	}
	return reason
}

// sweep signals the group — SIGINT, then SIGKILL after the grace — and reports whether the
// group still exists afterwards. The report is the KERNEL'S answer (kill(-pgid, 0)), never
// an assertion that a signal was delivered.
func sweep(pgid int, grace time.Duration) (stillThere bool) {
	_ = syscall.Kill(-pgid, syscall.SIGINT)
	deadline := time.Now().Add(grace)
	for time.Now().Before(deadline) {
		if !groupExists(pgid) {
			return false
		}
		// DERIVED. This is the RESOLUTION of the grace above, not a wait of its own: it is
		// how late the loop can notice that the group has gone. Twenty milliseconds is 247
		// times testspan.InProcessLatency (81us, the worst goroutine start-to-run measured
		// in this repository under -race), so the poll cannot spin, and it is a five
		// hundredth of -grace's own default of ten seconds, so the error it adds to a grace
		// is a fifth of a per cent.
		time.Sleep(20 * time.Millisecond)
	}
	_ = syscall.Kill(-pgid, syscall.SIGKILL)
	// SIGKILL is delivered at once to a runnable process; a process in uninterruptible
	// sleep is not reaped until the driver it is waiting on returns. Poll briefly, then
	// report what is true rather than what was issued.
	for i := 0; i < 100; i++ {
		if !groupExists(pgid) {
			return false
		}
		// DERIVED: 100 polls at this 20ms resolution is two seconds, which is what a process
		// in uninterruptible sleep costs when the driver behind it is a disk. The resolution
		// itself is 247 times testspan.InProcessLatency (81us, the worst goroutine
		// start-to-run measured in this repository under -race), so it cannot spin. It is a
		// bound on REPORTING, not on killing — SIGKILL has already been sent and cannot be
		// refused — so exceeding it changes what is reported (unreaped) and nothing else,
		// which is why it is a count here and not a second grace flag.
		time.Sleep(20 * time.Millisecond)
	}
	return groupExists(pgid)
}

// groupExists asks the kernel whether any process is left in the group. ESRCH is the
// answer that means empty; EPERM means something is there that this user may not signal,
// which is still something there.
func groupExists(pgid int) bool {
	err := syscall.Kill(-pgid, 0)
	if err == nil {
		return true
	}
	return !errors.Is(err, syscall.ESRCH)
}

func watchGuard(done chan<- struct{}) {
	f := os.NewFile(guardFD, "orchestrator-guard")
	if f == nil {
		return
	}
	var b [1]byte
	for {
		_, err := f.Read(b[:])
		if err != nil {
			if errors.Is(err, io.EOF) || err != nil {
				close(done)
				return
			}
		}
	}
}

// preferAsOOMVictim marks the launched process (and, by inheritance at fork, everything it
// spawns) as the one the kernel should kill first. The window between Start and this write
// is stated rather than hidden: a child that allocated its whole bound in that window could
// still see the supervisor chosen instead, and the outcome would then be a supervisor
// failure rather than a unit recorded as failed-by-memory.
func preferAsOOMVictim(pid int) {
	_ = os.WriteFile("/proc/"+strconv.Itoa(pid)+"/oom_score_adj", []byte("1000\n"), 0o644)
}

func writePgid(path string, pgid int) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o644)
	if err != nil {
		return
	}
	_, _ = f.WriteString(strconv.Itoa(pgid) + "\n")
	_ = f.Sync()
	_ = f.Close()
}

func superviseAvailable() bool { return true }

// childExit turns a *exec.Cmd Wait error into the process's own exit status, so what the
// orchestrator records is the unit's verdict and not this supervisor's.
func childExit(err error) int {
	if err == nil {
		return 0
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		if ee.ExitCode() >= 0 {
			return ee.ExitCode()
		}
		if ws, ok := ee.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
			return 128 + int(ws.Signal())
		}
	}
	return exitLaunch
}

// writeMemory records the peak memory and the OOM-kill count of the cgroup this process is
// in, as "<peak bytes> <oom kills>". It is a measurement and not an enforcement: the bound
// is the scope's MemoryMax, and this says how near to it the unit came. Where there is no
// cgroup v2 file to read — no scope was obtained — nothing is written, and the orchestrator
// reads the absence as "not measured", never as zero.
func writeMemory(path string) {
	if path == "" {
		return
	}
	b, err := os.ReadFile("/proc/self/cgroup")
	if err != nil {
		return
	}
	var rel string
	for _, l := range strings.Split(string(b), "\n") {
		if strings.HasPrefix(l, "0::") {
			rel = strings.TrimPrefix(l, "0::")
		}
	}
	if rel == "" || rel == "/" {
		return
	}
	dir := "/sys/fs/cgroup" + rel
	pb, err := os.ReadFile(dir + "/memory.peak")
	if err != nil {
		return
	}
	peak := strings.TrimSpace(string(pb))
	kills := "0"
	if eb, err := os.ReadFile(dir + "/memory.events"); err == nil {
		for _, l := range strings.Split(string(eb), "\n") {
			if f := strings.Fields(l); len(f) == 2 && f[0] == "oom_kill" {
				kills = f[1]
			}
		}
	}
	_ = os.WriteFile(path, []byte(peak+" "+kills+"\n"), 0o644)
}
