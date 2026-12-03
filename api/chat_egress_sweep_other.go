//go:build !linux

package api

// killUIDRange does nothing where commands never run as executor uids.
func killUIDRange(int, int) (int, error) { return 0, nil }
