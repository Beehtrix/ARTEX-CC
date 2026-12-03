package tools

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// waitGone waits for pid to end. A zombie counts as gone, since an orphan
// may never be reaped where the test runs as pid 1's child.
func waitGone(t *testing.T, pid int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		status, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/status")
		if err != nil {
			return
		}
		if !parseProcStatus(status).live {
			return
		}
		if time.Now().After(deadline) {
			_ = syscall.Kill(pid, syscall.SIGKILL)
			t.Fatalf("background child %d outlived the capture", pid)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func readPid(t *testing.T, path string) int {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil {
		t.Fatal(err)
	}
	return pid
}

func TestCaptureCommandOutputKillsGroupOnTimeout(t *testing.T) {
	setCaptureLimits(t, 300*time.Millisecond, 1000)
	pidFile := filepath.Join(t.TempDir(), "pid")
	res, _ := runCapture(t, ExecConfig{}, "sleep 30 >/dev/null 2>&1 & echo $! > "+pidFile+"; sleep 10")
	if !res.TimedOut {
		t.Fatalf("want a timeout, got %+v", res)
	}
	waitGone(t, readPid(t, pidFile))
}

func TestCaptureCommandOutputKillsGroupOnExit(t *testing.T) {
	setCaptureLimits(t, 20*time.Second, 1000)
	pidFile := filepath.Join(t.TempDir(), "pid")
	res, _ := runCapture(t, ExecConfig{}, "sleep 30 >/dev/null 2>&1 & echo $! > "+pidFile)
	if res.ExitCode != 0 || res.TimedOut {
		t.Fatalf("want a clean exit, got %+v", res)
	}
	waitGone(t, readPid(t, pidFile))
}
