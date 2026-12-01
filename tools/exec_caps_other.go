//go:build !linux

package tools

import "os/exec"

// LimitExecCaps is a no-op where there are no capability bounding sets.
func LimitExecCaps() error { return nil }

// CanLimitExecCaps is true where there are no capability bounding sets.
func CanLimitExecCaps() bool { return true }

func runDropped(cmd *exec.Cmd, uid, gid int) ([]byte, error) {
	setCredential(cmd, uid, gid)
	return cmd.CombinedOutput()
}
