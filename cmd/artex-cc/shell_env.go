package main

import (
	"bufio"
	"errors"
	"io/fs"
	"os"
	"strings"
)

// readEnvFile reads NAME=VALUE lines, as the runner writes them; a missing
// file is empty.
func readEnvFile(path string) ([]string, error) {
	if path == "" {
		return nil, nil
	}
	f, err := os.Open(path) //nolint:gosec // the runner names its own env file
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []string
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		if line := strings.TrimSpace(sc.Text()); line != "" && strings.Contains(line, "=") {
			out = append(out, line)
		}
	}
	return out, sc.Err()
}
