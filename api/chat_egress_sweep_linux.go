//go:build linux

package api

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

const (
	sweepPasses   = 20
	sweepPause    = 50 * time.Millisecond
	sweepTimeout  = 15 * time.Second
	helperTimeout = 2 * time.Second

	// killHelperName is the argv[0] that makes a binary linking this
	// package send SIGKILL to every process its uid may signal and exit.
	killHelperName = "artex-cc-kill-executor"
)

var (
	killHelperPath = os.Executable
	killFallback   = []string{"/bin/sh", "-c", "kill -9 -1"}
)

func init() {
	if os.Args[0] == killHelperName && len(os.Args) == 1 {
		if os.Getuid() == 0 || os.Geteuid() == 0 {
			os.Exit(2)
		}
		_ = syscall.Kill(-1, syscall.SIGKILL)
		os.Exit(0)
	}
}

// ExecutorsLeftError is KillExecutors' error when executor processes still
// run after its bound.
type ExecutorsLeftError struct {
	UIDs  []int
	Count int
	Err   error
}

func (e *ExecutorsLeftError) Error() string {
	msg := fmt.Sprintf("%d executor processes still running as uids %v", e.Count, e.UIDs)
	if e.Err != nil {
		msg += ": " + e.Err.Error()
	}
	return msg
}

// killUIDRange kills every process whose real, effective or saved uid is
// from from to to. Each pass sends SIGKILL from root to every such process
// it finds, which an executor cannot block or delay, then, for processes
// forked meanwhile, runs a helper as each of their uids, with no
// supplementary groups, an empty environment and a deadline of
// helperTimeout, that calls kill(-1, SIGKILL): the kernel then kills
// everything the uid may signal, in namespaces the executor created too,
// and never root. That relies on the uids being this serve's alone on the
// host. It stops when a scan finds none, or after sweepPasses passes or
// sweepTimeout, and returns how many processes it found, with an
// *ExecutorsLeftError when some still run.
func killUIDRange(from, to int) (int, error) {
	deadline := time.Now().Add(sweepTimeout)
	seen := map[int]bool{}
	var helperErr error
	for range sweepPasses {
		procs, err := executorProcesses(from, to)
		if err != nil {
			return len(seen), err
		}
		if len(procs) == 0 {
			return len(seen), nil
		}
		uids := procUIDs(procs)
		for pid := range procs {
			seen[pid] = true
			killExecutor(pid, from, to)
		}
		for _, uid := range uids {
			left := time.Until(deadline)
			if left <= 0 {
				break
			}
			if err := killAsUID(uid, min(helperTimeout, left)); err != nil {
				helperErr = fmt.Errorf("the kill helper as uid %d: %w", uid, err)
			}
		}
		if time.Until(deadline) <= sweepPause {
			break
		}
		time.Sleep(sweepPause)
	}
	time.Sleep(sweepPause)
	procs, err := executorProcesses(from, to)
	if err != nil {
		return len(seen), err
	}
	if len(procs) > 0 {
		return len(seen), &ExecutorsLeftError{UIDs: procUIDs(procs), Count: len(procs), Err: helperErr}
	}
	return len(seen), nil
}

func procUIDs(procs map[int][]int) []int {
	var uids []int
	for _, ids := range procs {
		for _, uid := range ids {
			if !slices.Contains(uids, uid) {
				uids = append(uids, uid)
			}
		}
	}
	slices.Sort(uids)
	return uids
}

// executorProcesses maps each live process with a real, effective or saved
// uid from from to to onto those of its uids that are.
func executorProcesses(from, to int) (map[int][]int, error) {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil, err
	}
	procs := map[int][]int{}
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		if uids := executorUIDs(pid, from, to); len(uids) > 0 {
			procs[pid] = uids
		}
	}
	return procs, nil
}

func executorUIDs(pid, from, to int) []int {
	status, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/status")
	if err != nil {
		return nil
	}
	var uids []int
	for line := range strings.SplitSeq(string(status), "\n") {
		key, val, _ := strings.Cut(line, ":")
		f := strings.Fields(val)
		switch key {
		case "State":
			if len(f) > 0 && (f[0] == "Z" || f[0] == "X") {
				return nil
			}
		case "Uid":
			for _, s := range f[:min(3, len(f))] {
				if uid, err := strconv.Atoi(s); err == nil && uid >= from && uid <= to && !slices.Contains(uids, uid) {
					uids = append(uids, uid)
				}
			}
		}
	}
	return uids
}

// killExecutor sends SIGKILL to pid through a pidfd, checking once the
// pidfd holds the process that it still runs as an executor uid, so a pid
// reused in between is never signaled. Where pidfds are unavailable or
// refused, it falls back to kill after the same check.
func killExecutor(pid, from, to int) {
	fd, err := unix.PidfdOpen(pid, 0)
	if errors.Is(err, unix.ESRCH) {
		return
	}
	if err == nil {
		defer unix.Close(fd)
	}
	if len(executorUIDs(pid, from, to)) == 0 {
		return
	}
	if err == nil {
		err = unix.PidfdSendSignal(fd, unix.SIGKILL, nil, 0)
		if err == nil || !errors.Is(err, unix.ENOSYS) && !errors.Is(err, unix.EPERM) {
			return
		}
	}
	_ = unix.Kill(pid, unix.SIGKILL)
}

// killAsUID runs this binary as uid, and the same gid, as the kill helper,
// or killFallback when the executor may not run this binary. Processes of
// that uid can stop the helper, even between fork and exec, where
// exec.Cmd.Start waits on it, so once timeout passes every process of the
// uid, the helper included, is killed from root.
func killAsUID(uid int, timeout time.Duration) error {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- runKillHelper(ctx, uid) }()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
	}
	procs, _ := executorProcesses(uid, uid)
	for pid := range procs {
		killExecutor(pid, uid, uid)
	}
	select {
	case err := <-done:
		return err
	case <-time.After(time.Second):
		return errors.New("the kill helper did not exit")
	}
}

func runKillHelper(ctx context.Context, uid int) error {
	run := func(path string, argv ...string) error {
		cmd := exec.CommandContext(ctx, path)
		cmd.Args, cmd.Env, cmd.Dir = argv, []string{}, "/"
		cmd.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: uint32(uid), Gid: uint32(uid), Groups: []uint32{}}} //nolint:gosec // executor uids are below 2^32
		return cmd.Run()
	}
	self, err := killHelperPath()
	if err == nil {
		if err = run(self, killHelperName); err == nil {
			return nil
		}
	}
	if ctx.Err() != nil {
		return err
	}
	if ferr := run(killFallback[0], killFallback...); ferr != nil {
		return fmt.Errorf("%w; %s: %w", err, strings.Join(killFallback, " "), ferr)
	}
	return nil
}
