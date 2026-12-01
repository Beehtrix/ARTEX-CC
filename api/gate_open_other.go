//go:build !linux

package api

import (
	"errors"
	"os"
)

// The runner drops privileges only on Linux.
func openAsExecutor(string, int, int) (*os.File, error) {
	return nil, errors.New("opening files as the executor needs Linux")
}
