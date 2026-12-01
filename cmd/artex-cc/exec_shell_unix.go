//go:build unix

package main

import (
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"syscall"

	"github.com/SREsAreHumanToo/ARTEX-CC/tools"
)

// cmdExecShell is Claude Code's shell prefix for chat agents:
// exec-shell [--drop UID GID] [--env FILE] COMMAND runs COMMAND with bash,
// keeping only the allowlisted environment plus FILE's variables, with HOME
// set to the working directory, and with --drop as UID and GID without
// supplementary groups and with only CAP_NET_RAW left in the bounding set.
func cmdExecShell(args []string) {
	uid, gid, drop, envFile := 0, 0, false, ""
	for len(args) > 1 {
		switch {
		case args[0] == "--drop" && len(args) > 3:
			var err1, err2 error
			uid, err1 = strconv.Atoi(args[1])
			gid, err2 = strconv.Atoi(args[2])
			if err1 != nil || err2 != nil || uid <= 0 || gid <= 0 {
				execShellFail(2, fmt.Errorf("--drop takes unprivileged ids"))
			}
			drop, args = true, args[3:]
		case args[0] == "--env":
			envFile, args = args[1], args[2:]
		default:
			execShellFail(2, fmt.Errorf("usage: artex-cc exec-shell [--drop UID GID] [--env FILE] COMMAND"))
		}
	}
	if len(args) != 1 {
		execShellFail(2, fmt.Errorf("usage: artex-cc exec-shell [--drop UID GID] [--env FILE] COMMAND"))
	}
	shell, err := exec.LookPath("bash")
	if err != nil {
		execShellFail(127, fmt.Errorf("bash not found: %w", err))
	}
	extra, err := readEnvFile(envFile)
	if err != nil {
		execShellFail(126, err)
	}
	env := tools.ExecEnv(os.Environ(), extra)
	if wd, err := os.Getwd(); err == nil {
		env = append(env, "HOME="+wd)
	}
	if drop {
		runtime.LockOSThread()
		if err := tools.LimitExecCaps(); err != nil {
			execShellFail(126, err)
		}
		if err := syscall.Setgroups(nil); err != nil {
			execShellFail(126, err)
		}
		if err := syscall.Setgid(gid); err != nil {
			execShellFail(126, err)
		}
		if err := syscall.Setuid(uid); err != nil {
			execShellFail(126, err)
		}
		if os.Getuid() != uid || os.Geteuid() != uid {
			execShellFail(126, fmt.Errorf("still uid %d", os.Geteuid()))
		}
		// Each conversation has its own uid, so what one writes to a shared
		// place such as /tmp stays out of the others' reach.
		syscall.Umask(0o077)
	}
	execShellFail(126, syscall.Exec(shell, []string{"bash", "-c", args[0]}, env)) //nolint:gosec // the command is the agent's Bash call
}

func execShellFail(code int, err error) {
	fmt.Fprintln(os.Stderr, "exec-shell:", err)
	os.Exit(code)
}
