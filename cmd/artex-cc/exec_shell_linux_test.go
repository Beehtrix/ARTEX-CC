package main

import (
	"os"
	"os/exec"
	"strings"
	"testing"
)

// TestExecShellNoNewPrivs runs exec-shell --no-new-privs in a child of the
// test binary and checks the command runs under no_new_privs and without
// NMAP_PRIVILEGED.
func TestExecShellNoNewPrivs(t *testing.T) {
	if os.Getenv("ARTEX_TEST_EXEC_SHELL") == "1" {
		cmdExecShell([]string{"--no-new-privs", "grep NoNewPrivs /proc/self/status; echo nmap=$NMAP_PRIVILEGED"})
	}
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("exec-shell needs bash")
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestExecShellNoNewPrivs$")
	cmd.Env = append(os.Environ(), "ARTEX_TEST_EXEC_SHELL=1", "NMAP_PRIVILEGED=1")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("exec-shell: %v\n%s", err, out)
	}
	if got := strings.Join(strings.Fields(string(out)), " "); got != "NoNewPrivs: 1 nmap=" {
		t.Errorf("exec-shell output = %q", got)
	}
}
