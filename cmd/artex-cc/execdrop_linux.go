package main

import (
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"syscall"
)

// cmdExecDrop is Claude Code's shell prefix under the runner's privilege
// drop: exec-drop UID GID COMMAND runs COMMAND with bash as UID and GID,
// without supplementary groups and without the server's secrets in the
// environment.
func cmdExecDrop(args []string) {
	if len(args) != 3 {
		fmt.Fprintln(os.Stderr, "usage: artex-cc exec-drop UID GID COMMAND")
		os.Exit(2)
	}
	uid, err1 := strconv.Atoi(args[0])
	gid, err2 := strconv.Atoi(args[1])
	if err1 != nil || err2 != nil || uid <= 0 || gid <= 0 {
		fmt.Fprintln(os.Stderr, "exec-drop: UID and GID must be unprivileged ids")
		os.Exit(2)
	}
	shell, err := exec.LookPath("bash")
	if err != nil {
		fmt.Fprintln(os.Stderr, "exec-drop: bash not found:", err)
		os.Exit(127)
	}
	env := slices.DeleteFunc(dropEnv(os.Environ()), func(kv string) bool { return strings.HasPrefix(kv, "HOME=") })
	if wd, err := os.Getwd(); err == nil {
		env = append(env, "HOME="+wd)
	}
	if err := syscall.Setgroups(nil); err != nil {
		fail(err)
	}
	if err := syscall.Setgid(gid); err != nil {
		fail(err)
	}
	if err := syscall.Setuid(uid); err != nil {
		fail(err)
	}
	if os.Getuid() != uid || os.Geteuid() != uid {
		fail(fmt.Errorf("still uid %d", os.Geteuid()))
	}
	fail(syscall.Exec(shell, []string{"bash", "-c", args[2]}, env)) //nolint:gosec // the command is the agent's Bash call, run unprivileged
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, "exec-drop:", err)
	os.Exit(126)
}
