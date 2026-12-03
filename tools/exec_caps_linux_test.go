package tools

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"syscall"
	"testing"

	"golang.org/x/sys/unix"
)

// TestLimitExecCapsWithoutSetpcap checks that a process without
// CAP_SETPCAP, such as the unprivileged test itself, is reported as unable
// to limit the bounding set and that LimitExecCaps then skips the drop
// instead of failing.
func TestLimitExecCapsWithoutSetpcap(t *testing.T) {
	if holdsSetpcap() {
		t.Skip("the test holds CAP_SETPCAP")
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	caps, err := execCapsToDrop()
	if err != nil {
		t.Fatal(err)
	}
	if CanLimitExecCaps() != (len(caps) == 0) {
		t.Errorf("CanLimitExecCaps = %v with %d capabilities to drop and no CAP_SETPCAP", CanLimitExecCaps(), len(caps))
	}
	if err := LimitExecCaps(); err != nil {
		t.Errorf("LimitExecCaps without CAP_SETPCAP: %v", err)
	}
	if after, _ := execCapsToDrop(); len(after) != len(caps) {
		t.Errorf("bounding set changed from %v to %v", caps, after)
	}
}

// TestLimitExecCaps runs itself again as root in a user namespace, where
// the bounding set is full and CAP_SETPCAP is held, and checks that only
// CAP_NET_RAW (bit 13) is left.
func TestLimitExecCaps(t *testing.T) {
	if os.Getenv("ARTEX_TEST_LIMIT_CAPS") == "1" {
		runtime.LockOSThread()
		hdr := unix.CapUserHeader{Version: unix.LINUX_CAPABILITY_VERSION_3}
		var data [2]unix.CapUserData
		if err := unix.Capget(&hdr, &data[0]); err != nil || data[0].Effective&(1<<unix.CAP_SETPCAP) == 0 {
			fmt.Println("no CAP_SETPCAP in the user namespace")
			os.Exit(0)
		}
		if err := LimitExecCaps(); err != nil {
			fmt.Println("error:", err)
			os.Exit(1)
		}
		status, err := os.ReadFile("/proc/thread-self/status")
		if err != nil {
			fmt.Println("error:", err)
			os.Exit(1)
		}
		fmt.Print(string(status))
		os.Exit(0)
	}
	t.Parallel()
	cmd := exec.Command(os.Args[0], "-test.run=^TestLimitExecCaps$")
	cmd.Env = append(os.Environ(), "ARTEX_TEST_LIMIT_CAPS=1")
	cmd.SysProcAttr = &syscall.SysProcAttr{
		Cloneflags:  syscall.CLONE_NEWUSER,
		UidMappings: []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getuid(), Size: 1}},
		GidMappings: []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getgid(), Size: 1}},
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		if strings.Contains(string(out), "error:") {
			t.Fatalf("helper failed: %v\n%s", err, out)
		}
		t.Skipf("user namespaces unavailable: %v", err)
	}
	if strings.Contains(string(out), "no CAP_SETPCAP") {
		t.Skip("user namespaces grant no capabilities here, as under AppArmor's unprivileged userns restriction")
	}
	var bnd string
	for line := range strings.SplitSeq(string(out), "\n") {
		if v, ok := strings.CutPrefix(line, "CapBnd:"); ok {
			bnd = strings.TrimSpace(v)
		}
	}
	if bnd != "0000000000002000" {
		t.Fatalf("CapBnd = %q, want only CAP_NET_RAW (0000000000002000)\n%s", bnd, out)
	}
}

// TestSetNoNewPrivsReachesChildren checks that no_new_privs set on a locked
// thread holds for a program started from that thread.
func TestSetNoNewPrivsReachesChildren(t *testing.T) {
	out := make(chan string, 1)
	go func() {
		runtime.LockOSThread()
		if err := SetNoNewPrivs(); err != nil {
			out <- "error: " + err.Error()
			return
		}
		b, err := exec.Command("grep", "NoNewPrivs", "/proc/self/status").CombinedOutput()
		if err != nil {
			out <- "error: " + err.Error()
			return
		}
		out <- string(b)
	}()
	if got := <-out; strings.Join(strings.Fields(got), " ") != "NoNewPrivs: 1" {
		t.Errorf("child status = %q, want NoNewPrivs: 1", got)
	}
}

// TestRunDroppedNoNewPrivs checks that runDropped sets no_new_privs and
// drops NMAP_PRIVILEGED only when asked. Dropping to another uid needs
// root, so it skips elsewhere, as in CI.
func TestRunDroppedNoNewPrivs(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root to drop to another uid")
	}
	for _, nnp := range []bool{false, true} {
		cmd := exec.CommandContext(t.Context(), "sh", "-c", "grep NoNewPrivs /proc/self/status; echo nmap=$NMAP_PRIVILEGED")
		cmd.Env = []string{"PATH=/usr/bin:/bin", "NMAP_PRIVILEGED=1"}
		var out bytes.Buffer
		cmd.Stdout, cmd.Stderr = &out, &out
		if err := runDropped(cmd, 65534, 65534, nnp); err != nil {
			t.Fatalf("noNewPrivs %v: %v\n%s", nnp, err, out.String())
		}
		want := "NoNewPrivs: 0 nmap=1"
		if nnp {
			want = "NoNewPrivs: 1 nmap="
		}
		if got := strings.Join(strings.Fields(out.String()), " "); got != want {
			t.Errorf("noNewPrivs %v: got %q, want %q", nnp, got, want)
		}
	}
}
