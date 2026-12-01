package main

import (
	"bufio"
	"errors"
	"io/fs"
	"os"
	"strings"
)

// shellEnvNames are the server variables a chat agent's shell command keeps.
// It is an allowlist: a credential under any name not listed here, such as
// one an operator or an image adds, never reaches the command. HOME is
// replaced by the workspace, and the proxy and CA variables come from the
// runner's env file.
var shellEnvNames = map[string]bool{
	"PATH": true, "LANG": true, "LANGUAGE": true, "TERM": true, "TZ": true, "TMPDIR": true, "SHELL": true,
	"LC_ALL": true, "LC_CTYPE": true, "LC_NUMERIC": true, "LC_TIME": true, "LC_COLLATE": true, "LC_MONETARY": true,
	"LC_MESSAGES": true, "LC_PAPER": true, "LC_NAME": true, "LC_ADDRESS": true, "LC_TELEPHONE": true,
	"LC_MEASUREMENT": true, "LC_IDENTIFICATION": true,
	"PAGER": true, "GIT_PAGER": true, "NMAP_PRIVILEGED": true,
	"CLAUDECODE": true, "CLAUDE_CODE_ENTRYPOINT": true,
}

// pythonSafeEnv is added to every chat shell command unconditionally.
// PYTHONDONTWRITEBYTECODE stops the interpreter from writing .pyc files,
// reducing the surface for bytecode-shadowing attacks where a trojaned .pyc
// in __pycache__/ is accepted because its header carries the clean .py's
// hash. PYTHONSAFEPATH (3.11+) removes the current directory and the script
// directory from sys.path at startup, preventing the simplest form of the
// attack where stdlib names in an extracted archive shadow real modules.
var pythonSafeEnv = []string{
	"PYTHONDONTWRITEBYTECODE=1",
	"PYTHONSAFEPATH=1",
}

func shellEnv(env []string) []string {
	out := make([]string, 0, len(env))
	for _, kv := range env {
		if name, _, ok := strings.Cut(kv, "="); ok && shellEnvNames[name] {
			out = append(out, kv)
		}
	}
	return out
}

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
