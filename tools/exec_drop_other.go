//go:build !unix

package tools

import "os/exec"

func setCredential(_ *exec.Cmd, _, _ int) {}
