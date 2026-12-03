//go:build !linux

package tools

import (
	"errors"
	"os/exec"
)

// LimitExecCaps is a no-op where there are no capability bounding sets.
func LimitExecCaps() error { return nil }

// CanLimitExecCaps is true where there are no capability bounding sets.
func CanLimitExecCaps() bool { return true }

// SetNoNewPrivs fails where there is no no_new_privs flag.
func SetNoNewPrivs() error { return errors.New("no_new_privs needs Linux") }

func runDropped(cmd *exec.Cmd, uid, gid int, _ bool) error {
	setCredential(cmd, uid, gid)
	return runInGroup(cmd)
}
