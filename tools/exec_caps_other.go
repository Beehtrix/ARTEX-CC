//go:build !linux

package tools

import "os/exec"

// LimitExecCaps is a no-op where there are no capability bounding sets.
func LimitExecCaps() error { return nil }

func runDropped(cmd *exec.Cmd, uid, gid int) ([]byte, error) {
	setCredential(cmd, uid, gid)
	return cmd.CombinedOutput()
}
