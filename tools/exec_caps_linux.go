package tools

import (
	"bytes"
	"errors"
	"fmt"
	"os/exec"
	"runtime"

	"golang.org/x/sys/unix"
)

// LimitExecCaps drops every capability but CAP_NET_RAW from the calling
// thread's bounding set, so a process it starts after dropping root can
// never regain another one, such as CAP_NET_ADMIN, through a setuid or
// file-capability binary. CAP_NET_RAW stays for nmap's file capability.
// The caller must hold the thread with runtime.LockOSThread.
func LimitExecCaps() error {
	for c := 0; ; c++ {
		in, err := unix.PrctlRetInt(unix.PR_CAPBSET_READ, uintptr(c), 0, 0, 0)
		if errors.Is(err, unix.EINVAL) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("reading capability %d: %w", c, err)
		}
		if in == 0 || c == unix.CAP_NET_RAW {
			continue
		}
		if err := unix.Prctl(unix.PR_CAPBSET_DROP, uintptr(c), 0, 0, 0); err != nil {
			return fmt.Errorf("dropping capability %d: %w", c, err)
		}
	}
}

// runDropped runs cmd as uid and gid with the bounding set LimitExecCaps
// leaves, and returns its combined output. It starts cmd from a thread of
// its own that is never unlocked, so the runtime discards the thread and
// its reduced bounding set once the goroutine ends.
func runDropped(cmd *exec.Cmd, uid, gid int) ([]byte, error) {
	setCredential(cmd, uid, gid)
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	started := make(chan error, 1)
	go func() {
		runtime.LockOSThread()
		if err := LimitExecCaps(); err != nil {
			started <- err
			return
		}
		started <- cmd.Start()
	}()
	if err := <-started; err != nil {
		return nil, err
	}
	err := cmd.Wait()
	return out.Bytes(), err
}
