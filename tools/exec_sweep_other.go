//go:build !linux

package tools

func holdDroppedRun(int) func() { return func() {} }

// KillUIDRange does nothing where commands never run as executor uids.
func KillUIDRange(int, int) (int, error) { return 0, nil }

// ClaimExecUID has nothing to claim where commands never drop privileges.
func ClaimExecUID(int) error { return nil }
