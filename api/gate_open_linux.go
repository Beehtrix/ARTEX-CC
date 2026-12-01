package api

import (
	"errors"
	"os"
	"runtime"
	"syscall"

	"golang.org/x/sys/unix"
)

// openAsExecutor opens path read-only on a thread whose filesystem uid and
// gid are uid and gid, with no supplementary groups, so the kernel decides
// whether the executor could open it: permission bits along the path, ACLs
// and the capabilities root loses with its fsuid all apply.
func openAsExecutor(path string, uid, gid int) (*os.File, error) {
	type result struct {
		f   *os.File
		err error
	}
	ch := make(chan result, 1)
	go func() {
		// Never unlocked: the thread exits with this goroutine, so no other
		// goroutine runs with its changed credentials.
		runtime.LockOSThread()
		if err := unix.Setgroups(nil); err != nil {
			ch <- result{nil, err}
			return
		}
		// setfsuid reports no failure, so the ids are read back instead.
		_, _ = unix.SetfsgidRetGid(gid)
		_, _ = unix.SetfsuidRetUid(uid)
		g, _ := unix.SetfsgidRetGid(-1)
		u, _ := unix.SetfsuidRetUid(-1)
		if g != gid || u != uid {
			ch <- result{nil, errors.New("could not take on the executor's ids")}
			return
		}
		f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0) //nolint:gosec // the caller checks what it opened
		ch <- result{f, err}
	}()
	r := <-ch
	return r.f, r.err
}
