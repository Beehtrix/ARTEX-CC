//go:build unix

package tools

import (
	"os/exec"
	"syscall"
	"testing"
)

func TestSetCredential(t *testing.T) {
	t.Parallel()
	cmd := exec.Command("true")
	setCredential(cmd, 10001, 10001)

	if cmd.SysProcAttr == nil {
		t.Fatal("expected SysProcAttr to be set")
	}
	cred := cmd.SysProcAttr.Credential
	if cred == nil {
		t.Fatal("expected Credential to be set")
	}
	if cred.Uid != 10001 {
		t.Errorf("uid = %d, want 10001", cred.Uid)
	}
	if cred.Gid != 10001 {
		t.Errorf("gid = %d, want 10001", cred.Gid)
	}
	if len(cred.Groups) != 0 {
		t.Errorf("groups = %v, want empty", cred.Groups)
	}
}

func TestSetCredentialClearsSupplementaryGroups(t *testing.T) {
	t.Parallel()
	cmd := exec.Command("true")
	cmd.SysProcAttr = &syscall.SysProcAttr{
		Credential: &syscall.Credential{
			Groups: []uint32{100, 200},
		},
	}
	setCredential(cmd, 5000, 5000)

	if got := cmd.SysProcAttr.Credential.Groups; len(got) != 0 {
		t.Errorf("supplementary groups not cleared: %v", got)
	}
}
