//go:build !linux

package main

import (
	"fmt"
	"os"
)

func cmdExecDrop([]string) {
	fmt.Fprintln(os.Stderr, "exec-drop is only supported on Linux")
	os.Exit(126)
}
