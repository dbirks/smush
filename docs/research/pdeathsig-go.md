# Is the API child's `Pdeathsig` safe with the Go runtime? (research, 2026-12-04)

Research only. No Go code was changed by this task; the verdict section gives exact code.
Environment for the measurements: `go1.27.4-X:nodwarf5 linux/amd64`, `CGO_ENABLED=0`, Linux
7.3.6-arch1-1 (Arch), 8 cores. CI runs the same supervisor built with plain `go build` on
`ubuntu-24.04` (`.github/workflows/android.yml:19,43`) and on macOS runners
(`.github/workflows/apple-simulator.yml:30,233`), i.e. both the Linux `Pdeathsig` path and the
macOS parent-watch path are exercised.

## TL;DR verdict

**Change needed.** `PR_SET_PDEATHSIG` is armed against the *thread* that ran `fork`, and the
Go runtime recycles that thread; when any later goroutine locks that thread and exits without
unlocking, the runtime kills the thread and the kernel SIGKILLs the API child — mid-test, while
the supervisor is alive. This is not hypothetical: reproduced below with the current shape
(`Start` from an unlocked goroutine; child SIGKILLed in 5 of 6 rounds of 3000 locking-then-exiting
goroutines), and never with the locked-holder shape (0 of 6). The rate is scheduler-dependent — one
run of a variant that also had the unlocked `Wait` goroutine did not reproduce — which is what makes
it a CI flake rather than a deterministic failure. Today nothing inside `scripts/testserver` or its
Linux stdlib usage locks a thread and exits while locked, so the bug is latent: one dependency or
refactor away from a confusing "child exited before ready"/502. Fix: run `Start` **and** `Wait` in
one long-lived goroutine that is locked to its OS thread (exact code below). Alternative if the team
prefers the simpler code: delete `Pdeathsig` and rely on the RR18-001 child-side watcher, accepting
≤1 s detection and no kill of a wedged child.

## What the code does today

- `scripts/testserver/child_linux.go:12-14` — `childProcAttr()` returns
  `{Setpgid: true, Pdeathsig: syscall.SIGKILL}`.
- `scripts/testserver/main.go:337-356` — `startChild` calls `cmd.Start()` **synchronously** on
  whichever goroutine happens to be running it, with no `runtime.LockOSThread` anywhere in the
  package (`grep -rn LockOSThread scripts/ internal/` → no hits), then reaps from a separate
  unlocked goroutine:
  ```go
  cmd.SysProcAttr = childProcAttr()
  if err := cmd.Start(); err != nil { ... }
  c := &apiChild{cmd: cmd, pid: cmd.Process.Pid, exited: make(chan struct{})}
  go func() { c.exitErr = cmd.Wait(); close(c.exited) }()
  ```
- Which goroutines reach `startChild`: the first child is started from `start()` — the `main`
  goroutine in the built binary, the test goroutine of `TestSmushTestserverSupervisorEntry` /
  `TestFixture` under `go test` (`scripts/testserver/main_test.go:20,392`); restarts come from a
  `net/http` handler goroutine serving `POST /__testserver/restart` (`main.go:301`). None of them
  is locked to a thread.
- Concurrent work in the tree: another worker (RR18-001) is moving the child-side parent watch to
  the top of `runChild` and making it cross-platform, with the supervisor PID passed in
  `SMUSH_TESTSERVER_PARENT_PID` (`scripts/testserver/child.go:78-106`, `main.go:316-321`). That
  change is orthogonal to this one and closes the macOS startup window (see *macOS* below); it does
  not remove the Linux thread hazard, because `Pdeathsig` is still armed by the supervisor.

## Linux: what actually fires the signal

`prctl(PR_SET_PDEATHSIG)` — Linux man-pages 6.19, page dated 2026-02-08, fetched 2026-12-04,
<https://man7.org/linux/man-pages/man2/PR_SET_PDEATHSIG.2const.html>:

- CAVEATS: *"The 'parent' in this case is considered to be the **thread** that created this
  process … the signal will be sent when that thread terminates (via, for example,
  `pthread_exit(3)`), rather than after all of the threads in the parent process terminate."*
- The signal is also sent on termination of each **subreaper** (`PR_SET_CHILD_SUBREAPER`) the
  caller is later reparented to; and *"If the parent thread and all ancestor subreapers have
  already terminated by the time of the `PR_SET_PDEATHSIG` operation, then no parent-death signal
  is sent"* — Go covers exactly that race itself (below).
- The setting is cleared for the child of `fork(2)`, cleared on setuid/setgid binaries and on any
  change of euid/egid/fsuid/fsgid (`execve(2)` otherwise preserves it). Neither applies here:
  `childProcAttr` sets no `Credential` and the API child forks no grandchildren.

Go's own implementation: `syscall/exec_linux.go` records the forking **process** PID
(`rawSyscall(SYS_GETPID,…)`, lines 280-282 of Go 1.27's tree), arms `PR_SET_PDEATHSIG` in the child
(line 555) and then self-delivers the signal if `getppid() != recorded` (lines 561-569, with the
`SYS_KILL` at 566) — the
"parent already dead" race from the man page. Note that `syscall` does **not** call
`runtime.LockOSThread` around the fork: `runtime_BeforeFork`/`runtime_AfterFork`
(`runtime/proc.go:5204-5233`) only block signals and poison the stack guard. `os/exec` docs for
`Cmd.Start`/`Cmd.Run` mention `LockOSThread` only for inheriting thread-local state
(`os/exec/exec.go:635-638`), never for `Pdeathsig`.

Go documents the trap on the field itself (`syscall/exec_linux.go:92-96` in Go 1.27.4, same text
as <https://pkg.go.dev/syscall#SysProcAttr>, fetched 2026-12-04):

> `Pdeathsig`, if non-zero, is a signal that the kernel will send to the child process when the
> creating thread dies. Note that the signal is sent on thread termination, which may happen
> before process termination. There are more details at https://go.dev/issue/27505.

Issue references (all fetched 2026-12-04):

- <https://go.dev/issue/27505> — *"syscall: misleading documentation for linux
  SysProcAttr.Pdeathsig"* (opened 2018-09-05, **closed as completed 2026-08-12** after the doc
  wording above landed). The thread that matters for us:
  - ianlancetaylor, 2022-06-14 (<issuecomment-1155815535>): locking only around `Start` is **not**
    enough — *"the thread can then later, before the child process exits, pick up another
    goroutine, that goroutine can call LockOSThread, and then that goroutine can exit. That will
    cause the thread to exit, and cause a signal to be sent to the child process, although the
    parent process overall is still running."*
  - Tasssadar, 2022-06-15 (<issuecomment-1156227704>) and 2025-09-18
    (<issuecomment-3306615274>): the requirement is *"OS thread must live as long as the exec'd
    process lives"*, i.e. `LockOSThread` before `Start`, `UnlockOSThread` **after** the child has
    finished; the goroutine may be the same one that calls `Wait`, and a separate goroutine is only
    needed so the caller can keep working.
  - virtuald, 2020-10-21 (<issuecomment-713706104>) and 2025-09-18
    (<issuecomment-3307344940>): *"When using Pdeathsig you should always call
    runtime.LockOSThread before calling cmd.Start, then you're safe even if the golang internals
    change, or if someone refactors your code later into a different goroutine."*
- <https://go.dev/issue/20395> — *"runtime: terminate locked OS thread if its goroutine exits"*
  (accepted, shipped in **Go 1.10**, closed 2017-10-11). Before that change Go genuinely never
  killed threads, which is why dominikh's 2018 comment on #27505
  (<issuecomment-418595659>, "the current implementation of Go never kills threads") is now
  obsolete — since Go 1.10 the runtime does kill threads, and the docs say so:
  `runtime.LockOSThread` — *"If the calling goroutine exits without unlocking the thread, the
  thread will be terminated"* (`runtime/proc.go:5658-5671` in Go 1.27.4; same text on
  <https://pkg.go.dev/runtime#LockOSThread>). The kill happens in `exit2`: a goroutine that is
  locked when it returns makes the M `gogo` back to `mstart` and exit the thread instead of
  returning it to the idle pool (`runtime/proc.go:4561-4580`).
- <https://go.dev/issue/9263> — the PID-1/subreaper variant of the self-kill race (not our case:
  the testserver is never PID 1; it is started by a workflow step or a test harness).
- <https://go.dev/issue/9686> — `Pdeathsig` cleared by `Credential` setuid (fixed; not our case).
- PR <https://go.dev/cl/412114> / <https://github.com/golang/go/pull/53365> — the documentation
  change for #27505.
- The brief cited `golang/go#49279`; that issue is *"cmd/go2go: cannot infer generic types when
  functions have no parameter"* and is unrelated. A GitHub title search for `Pdeathsig` in
  golang/go returns only #27505, #46258 (FreeBSD port, accepted), #9263, #9686 and PR #53365
  (checked 2026-12-04), so #49279 looks like a typo in the task brief.

### Can the runtime retire the thread that ran `fork`/`exec`?

Two distinct mechanisms, and the answer differs:

1. **Ordinary (unlocked) threads are not retired.** An idle M is parked (`stopm` → `mPark`) and
   later **reused**, not destroyed; the only documented/implemented thread-kill path in a pure-Go
   program is a locked goroutine exiting while locked (`exit2`, above). I found no
   `uncacheM`/`extraMCount`-style cgo thread recycling in the Go 1.27.4 runtime
   (`grep -n extraMCount $GOROOT/src/runtime/*.go` → nothing), and the shipped binaries are
   `CGO_ENABLED=0` (`Makefile:8`), so cgo callback threads are not in play
   for the testserver binary. Consequence: the current code is *not* killed by the mere fact that
   the starting goroutine returns — my run of that shape confirms the thread survives (tid still
   present in `/proc/self/task`, child alive).
2. **The forking thread goes back into the pool and gets reused** — including by goroutines that
   lock it. Any such goroutine that returns while locked destroys that thread, and the kernel then
   sends `SIGKILL` to the child even though the supervisor keeps running. That is the failure mode,
   and it is the exact scenario ianlancetaylor described on #27505.

## Measurement (Linux, go1.27.4)

Standalone repro (throwaway module in `/tmp`, no repo files touched, `CGO_ENABLED=0 go build`).
The child re-execs this binary and sleeps 60 s; the parent starts it with exactly
`childProcAttr()`'s attributes, then runs "hostile" goroutines that mimic perfectly ordinary Go
thread-pinning code (`runtime.LockOSThread()` and return without unlocking, which the runtime
documents as killing the thread), then reports the child's wait status. The program below is the
harness as reconstructed for this document (same shapes, same checks, same measurements); the
transcript under it is verbatim from the run.

```go
package main

import (
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"syscall"
	"time"
)

func mk() *exec.Cmd { // same attributes as scripts/testserver/child_linux.go
	exe, _ := os.Executable()
	c := exec.Command(exe, "child")
	c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pdeathsig: syscall.SIGKILL}
	return c
}

func hostile(n int) { // ordinary pinning code: locks a thread and returns without unlocking
	for i := 0; i < n; i++ {
		ch := make(chan struct{})
		go func() { runtime.LockOSThread(); close(ch) }()
		<-ch
	}
}

func reapSig(pid int) string {
	var ws syscall.WaitStatus
	for i := 0; i < 20; i++ {
		n, err := syscall.Wait4(pid, &ws, syscall.WNOHANG, nil)
		if err != nil {
			return "ECHILD"
		}
		if n == pid {
			if ws.Signaled() {
				return fmt.Sprintf("signaled=%d(SIGKILL=%v)", ws.Signal(), ws.Signal() == 9)
			}
			return fmt.Sprintf("exited=%d", ws.ExitStatus())
		}
		time.Sleep(100 * time.Millisecond)
	}
	return "still-running"
}

// shape A (repo today): Start from an unlocked goroutine. The final comparison omits the
// separate unlocked Wait goroutine to keep the wait status observable; an earlier variant with
// one did not reproduce in a single run (see Supporting observations).
func shapeA(n int) string {
	cmd := mk()
	started := make(chan int, 1)
	go func() {
		if err := cmd.Start(); err != nil {
			panic(err)
		}
		started <- cmd.Process.Pid
	}()
	pid := <-started
	time.Sleep(300 * time.Millisecond)
	hostile(n)
	time.Sleep(1500 * time.Millisecond)
	return reapSig(pid)
}

// shape B (the fix below): one goroutine locks its thread, starts and waits for the child,
// and unlocks only after the child is reaped.
func shapeB(n int) string {
	cmd := mk()
	started := make(chan int, 1)
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		if err := cmd.Start(); err != nil {
			panic(err)
		}
		started <- cmd.Process.Pid
		_ = cmd.Wait()
	}()
	pid := <-started
	time.Sleep(300 * time.Millisecond)
	hostile(n)
	time.Sleep(1500 * time.Millisecond)
	if s := reapSig(pid); s != "ECHILD" {
		return s
	}
	return "reaped-by-holder" // normal: shape B's Wait reaps it
}

func main() {
	if len(os.Args) > 1 && os.Args[1] == "child" {
		fmt.Println("child", os.Getpid(), "ppid", os.Getppid())
		time.Sleep(60 * time.Second)
		return
	}
	rounds, n := 6, 3000
	ak, bk := 0, 0
	for i := 1; i <= rounds; i++ {
		a, b := shapeA(n), shapeB(n)
		if a != "still-running" && a != "exited=0" {
			ak++
		}
		if b == "signaled=9(SIGKILL=true)" {
			bk++
		}
		fmt.Printf("round %d: A(unlocked Start)=%-26s B(locked holder)=%s\n", i, a, b)
	}
	fmt.Printf("summary over %d rounds, %d hostile locked goroutines each: A unexpectedly killed %d, B unexpectedly killed %d\n", rounds, n, ak, bk)
}
```

Literal result of `./pdeath` (= 6 rounds × 3000 hostile goroutines):

```
round 1: A(unlocked Start)=still-running              B(locked holder)=still-running
round 2: A(unlocked Start)=signaled=9(SIGKILL=true)   B(locked holder)=still-running
round 3: A(unlocked Start)=signaled=9(SIGKILL=true)   B(locked holder)=still-running
round 4: A(unlocked Start)=signaled=9(SIGKILL=true)   B(locked holder)=still-running
round 5: A(unlocked Start)=signaled=9(SIGKILL=true)   B(locked holder)=still-running
round 6: A(unlocked Start)=signaled=9(SIGKILL=true)   B(locked holder)=still-running
summary over 6 rounds, 3000 hostile locked goroutines each: A unexpectedly killed 5, B unexpectedly killed 0
```

Supporting observations from the same harness:

- With **plain** (never-locked) goroutine churn instead of hostile goroutines the child always
  stayed alive, at the default `GOMAXPROCS`, at `GOMAXPROCS=1` and `=2` — so the kill is not thread
  pressure, it is specifically locked-goroutine exit.
- 500 hostile goroutines were not enough in one run; 3000 killed the child in 3 of 4 runs of the
  no-`Wait` variant and 5 of 6 in the final comparison; 20000 always did, even at `GOMAXPROCS=1`.
  One extra variant (unlocked `Start` plus an unlocked `Wait` goroutine) survived 500 and 3000 in
  its single run — the reap goroutine perturbs which M gets picked up next. All of which is to say:
  the failure is likely-but-scheduler-dependent, i.e. an intermittent CI flake, not a deterministic
  one.
- Control: exiting the supervisor process normally also killed the child, i.e. `Pdeathsig` was
  genuinely armed in every shape (`PDEATHSIG` also fires at process exit, because the creating
  thread exits with the process).
- A locked goroutine that stayed alive for the child's life also survived 60 hostile goroutines
  while holding the lock — the holder shape is robust whether it is *the* thread or not.

Symptom if it ever happens in CI: `startChild` logs `child %d exited before ready` (restart path:
`restart` succeeds but the new child dies during warm-up), or a mid-run `502` from the reverse
proxy against a child nobody signalled — and `testserver.log` ends with no SIGTERM line.

## What Go recommends

Straight from the #27505 thread and the field docs (both above): if you use `Pdeathsig`, make the
goroutine that starts the child **own a thread for the child's entire life**:

- `runtime.LockOSThread()` before `cmd.Start()`, `runtime.UnlockOSThread()` only **after** the
  child has been reaped — not merely after `Start` returned.
- Holding the lock "for free" is fine: the goroutine that calls `cmd.Wait()` is exactly the one
  that should hold it, and `defer UnlockOSThread` runs at goroutine exit *after* the unlock count
  drops, so the thread is returned to the pool alive instead of being killed.
- If that is inconvenient, don't use `Pdeathsig` at all; use an explicit parent-death channel
  (below), which behaves identically on Linux and macOS.

### Recommended code for `scripts/testserver/main.go` (`startChild`, current lines 348-356)

```go
	c := &apiChild{cmd: cmd, exited: make(chan struct{})}
	type startedResult struct {
		pid int
		err error
	}
	started := make(chan startedResult, 1)
	go func() {
		// Pdeathsig is armed against the thread that forks, and the Go runtime reuses
		// that thread: a later goroutine that locks it and exits while locked makes the
		// runtime kill the thread, and the kernel SIGKILLs the child although the
		// supervisor is alive (go.dev/issue/27505, go.dev/issue/20395). So one goroutine
		// owns this child's OS thread from Start until the child is reaped; the deferred
		// UnlockOSThread runs after Wait, so the thread goes back to the pool alive.
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		if err := cmd.Start(); err != nil {
			started <- startedResult{err: err}
			return
		}
		started <- startedResult{pid: cmd.Process.Pid}
		c.exitErr = cmd.Wait()
		close(c.exited)
	}()
	res := <-started
	if res.err != nil {
		return nil, "", fmt.Errorf("start child: %w", res.err)
	}
	c.pid = res.pid
```

Notes for the patch: `apiChild.pid` must be assigned after `Start` (the struct is built before
`cmd.Process` exists); `runtime` is already imported by `main.go`; every consumer of `c.exited`
(`apiChild.stop`, `main.go:199-211`) keeps working because the holder goroutine still closes it,
and `restart()` already waits for the old child's exit before starting the next one, so at most one
locked thread per supervisor exists at a time. Keep the change unconditional (also on macOS/other
`!linux` builds) so the code cannot regress when `childProcAttr` grows a `Pdeathsig` elsewhere;
cost is one OS thread per live child. `child_linux.go`'s comment should name the constraint, e.g.
add: *"Pdeathsig is per parent **thread**: `startChild` starts and reaps the child from one
goroutine locked to its OS thread (`go.dev/issue/27505`)."*

Cheap fallback (one-line, weaker): drop `Pdeathsig` from `child_linux.go` and rely purely on the
child-side watcher (`child.go`, RR18-001). You lose the immediate, scheduler-independent kill: a
child whose runtime is wedged (disk stall, panic-in-runtime) then survives its supervisor, still
holding the single-writer instance lock, for as long as its poll goroutine fails to run.

## macOS: how reliable is the `os.Getppid()` poll?

There is no `Pdeathsig` equivalent on Darwin (no `PR_SET_PDEATHSIG`; `procctl(PROC_PDEATHSIG_CTL)`
is FreeBSD — see golang/go#46258 for the FreeBSD field that Go does support there), so polling is
the only stdlib-only option. Facts that make the check sound:

- Orphans are re-parented to **launchd** (PID 1) by XNU inside the parent's exit path:
  `proc_exit()` marks each child `P_LIST_DEADPARENT` and calls `proc_reparentlocked(q, initproc, …)`
  (`bsd/kern/kern_exit.c`, apple-oss-distributions/xnu `main`, fetched 2026-12-04,
  <https://raw.githubusercontent.com/apple-oss-distributions/xnu/main/bsd/kern/kern_exit.c>; the
  same file's `REAP_REPARENTED_TO_INIT` flag and `proc_reparentlocked` comment "make process
  'parent' the new parent of process 'child'" state it directly). XNU has no
  `PR_SET_CHILD_SUBREAPER`, so PID 1 is always the new parent — no intermediate ancestor can
  silently adopt the child the way a systemd/launchd-style subreaper does on Linux.
- Re-parenting happens **at the parent's exit**, before the parent's PID can be recycled (a PID is
  freed only when the zombie is reaped), so the child cannot be fooled into thinking its dead
  supervisor is still its parent — there is no ABA problem here. Once reparented, `getppid()`
  returns 1 forever and the comparison `os.Getppid() != parentPID` fires.
- `getppid()` is a cheap vDSO-less but trivial syscall; a 1 s ticker is well inside the
  `childStopGrace` budget and is not on any request path.

Real limitations of the poll (all also true of any userspace watchdog):

1. **The window before the reference PID is captured.** The pre-RR18 code captured
   `originalPPID := os.Getppid()` *after* `warmBackendLogged` (`warmBudget` = 2 min,
   `scripts/testserver/warm.go:34`), `api.New`, `Bootstrap` and `Listen`; a supervisor that died in
   that window left a child whose recorded parent was already launchd, i.e. a permanent orphan
   holding the DB single-writer lock and the fixture dir. The RR18-001 work in the tree fixes this
   properly (the supervisor passes its own PID via `SMUSH_TESTSERVER_PARENT_PID`, the child compares
   `os.Getppid()` against it **first thing** and exits if it no longer matches
   — `child.go:94-96`), which is exactly the right shape; a PID-1 supervisor would still defeat it,
   but the testserver is always launched by a harness, never as PID 1.
2. **Latency**: up to one tick (1 s) versus instant `SIGKILL` on Linux. Only matters for how long
   an orphan keeps the lock/dir, not for correctness of the tests.
3. **It detects death, not wedged-ness**: a `SIGSTOP`ped or hung supervisor keeps the child alive
   (identical to Linux `Pdeathsig`, which also only fires on thread exit).
4. **It needs the child's own runtime to be schedulable**: a child stuck in a non-returning
   cgo/wasm call never polls; `Pdeathsig` would still kill it. This is the argument for keeping
   `Pdeathsig` on Linux rather than unifying on the watcher.

More robust alternatives if we ever want one mechanism for both platforms:

- **Keepalive pipe** (fully synchronous, no thread semantics, no poll interval): create a pipe,
  pass the read end as `cmd.ExtraFiles[0]`, have the child `read()` it and treat EOF/`EPIPE` as
  "supervisor gone". The kernel closes the write end when the supervisor dies by any means, so this
  is race-free in the startup window too (the fd exists at `exec` time). `cmd/go` considered the
  same idea for its own cancellation channel: <https://go.dev/issue/56163> (fetched 2026-12-04).
- **kqueue `EVFILT_PROC`/`NOTE_EXIT` on the parent PID** (macOS only, event-driven, `ESRCH` tells
  you the parent is already gone) — needs `golang.org/x/sys/unix`, which is not an approved
  dependency for this repo, so not recommended here.
- **`SysProcAttr.PidFD`** (Linux ≥ 5.3) gives the supervisor a pollable handle on the child; it does
  not help the orphan direction, so it is not a `Pdeathsig` replacement.

## Follow-ups

1. Apply the `startChild` locking patch (owner: whoever holds `scripts/testserver/main.go` next);
   it needs no protocol/fixture regeneration and no new test, though a `go test -run
   TestRestartEndpoint` on Linux is the smoke test.
2. Optional regression guard for the patch: a test that starts a child, then runs ~5000
   `LockOSThread`-and-return goroutines, then asserts `pidAlive(childPid)` — the repro above shows
   it fails for the unlocked shape and passes for the locked one.
3. When RR18-001 lands, re-check this doc's macOS notes against it and update
   `docs/ARCHITECTURE.md`/`STATUS.md` wording if it claims `Pdeathsig` "kills the child when the
   supervisor process dies"; strictly it is the supervisor *thread*, which is why the locking in
   `startChild` is required.

## Sources

- Linux man-pages 6.19, `PR_SET_PDEATHSIG(2const)` (page dated 2026-02-08), man7.org, fetched
  2026-12-04 — <https://man7.org/linux/man-pages/man2/PR_SET_PDEATHSIG.2const.html>
- Linux man-pages 6.19, `prctl(2)` index/caveats, fetched 2026-12-04
  — <https://man7.org/linux/man-pages/man2/prctl.2.html>
- Go 1.27.4 local tree (`go env GOROOT`): `syscall/exec_linux.go:92-96,280-282,553-570`,
  `runtime/proc.go:4561-4580,5204-5233,5658-5671`, `os/exec/exec.go:635-638`,
  `syscall/exec_pdeathsig_test.go` (upstream regression tests for this field); `go doc
  syscall.SysProcAttr` matches the pkg.go.dev text.
- golang/go#27505 (incl. comments 418595659, 713706104, 1155815535, 1156227704, 1156927520,
  3306516272, 3306615274, 3307344940), #20395, #9263, #9686, #46258, #56163, PR #53365 / CL 412114
  — all via <https://go.dev/issue/NNNN> / GitHub REST API, fetched 2026-12-04.
- XNU `bsd/kern/kern_exit.c` (orphan re-parenting to `initproc`/launchd, `proc_reparentlocked`,
  `REAP_REPARENTED_TO_INIT`), apple-oss-distributions mirror, fetched 2026-12-04
  — <https://raw.githubusercontent.com/apple-oss-distributions/xnu/main/bsd/kern/kern_exit.c>
- Repo: `scripts/testserver/{main.go,child.go,child_linux.go,child_other.go,warm.go,main_test.go}`
  (current worktree, 2026-12-04), `Makefile:8`,
  `.github/workflows/{android.yml,apple-simulator.yml}`.
