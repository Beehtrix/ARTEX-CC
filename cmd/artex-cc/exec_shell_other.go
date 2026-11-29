//go:build !unix

package main

import (
	"fmt"
	"os"
)

func cmdExecShell([]string) {
	fmt.Fprintln(os.Stderr, "exec-shell is only supported on Unix")
	os.Exit(126)
}
