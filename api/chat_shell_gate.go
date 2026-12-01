package api

import (
	"io"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"

	"github.com/google/uuid"
	"golang.org/x/net/publicsuffix"
)

// Workspace is where a Bash command runs: relative paths resolve against
// Cwd, and the gate reads scripts only below Root. The zero value resolves
// against the server's own directory and reads no scripts. With Drop, the
// gate opens files only as the conversation's executor, UID and GID, and
// opens none when it has no executor ids.
type Workspace struct {
	Root     string
	Cwd      string
	Drop     bool
	UID, GID int
}

// commandWorkspace is conversation id's workspace, with cwd, the directory
// the hook reports the command runs in, when it is inside it.
func (r *Runner) commandWorkspace(id, cwd string) Workspace {
	ws := Workspace{Drop: r.shell.Drop}
	if u, err := uuid.Parse(id); err != nil || u.String() != id {
		return ws
	}
	if ws.Drop {
		ws.UID, ws.GID = r.execIDsOf(id)
	}
	root, err := filepath.EvalSymlinks(filepath.Join(r.dataDir, chatWorkspacesDir, id))
	if err != nil {
		return ws
	}
	ws.Root, ws.Cwd = root, root
	if cwd != "" {
		if c, err := filepath.EvalSymlinks(cwd); err == nil && within(c, root) {
			ws.Cwd = c
		}
	}
	return ws
}

func (ws Workspace) path(p string) string {
	if filepath.IsAbs(p) || ws.Cwd == "" {
		return p
	}
	return filepath.Join(ws.Cwd, p)
}

func within(p, root string) bool {
	return p == root || strings.HasPrefix(p, root+string(filepath.Separator))
}

// shellSegments splits cmd into the words of its simple commands. It
// understands quotes, backslashes and the separators ; & | ( ) ` $( and
// newlines, which is enough to find each command's name and arguments; it
// expands nothing.
func shellSegments(cmd string) [][]string {
	var segs [][]string
	var words []string
	var cur strings.Builder
	inWord := false
	endWord := func() {
		if inWord {
			words = append(words, cur.String())
			cur.Reset()
			inWord = false
		}
	}
	endSeg := func() {
		endWord()
		if len(words) > 0 {
			segs = append(segs, words)
			words = nil
		}
	}
	for i := 0; i < len(cmd); i++ {
		c := cmd[i]
		switch {
		case c == '\'':
			inWord = true
			j := strings.IndexByte(cmd[i+1:], '\'')
			if j < 0 {
				j = len(cmd) - i - 1
			}
			cur.WriteString(cmd[i+1 : i+1+j])
			i += j + 1
		case c == '"':
			inWord = true
			for i++; i < len(cmd) && cmd[i] != '"'; i++ {
				if cmd[i] == '\\' && i+1 < len(cmd) {
					i++
				}
				cur.WriteByte(cmd[i])
			}
		case c == '\\' && i+1 < len(cmd):
			i++
			if cmd[i] != '\n' {
				cur.WriteByte(cmd[i])
				inWord = true
			}
		case c == ' ' || c == '\t' || c == '\r':
			endWord()
		case strings.IndexByte(";&|()`\n", c) >= 0:
			endSeg()
		case c == '$' && i+1 < len(cmd) && cmd[i+1] == '(':
			endSeg()
			i++
		default:
			cur.WriteByte(c)
			inWord = true
		}
	}
	endSeg()
	return segs
}

var (
	assignWord   = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*=`)
	redirectWord = regexp.MustCompile(`^[0-9]*(>>?|<<?<?|>&|<&)`)
)

// commandWrappers run the command after their own options, as do the shell
// reserved words that can start a segment; wrapperValues are those options
// that take a value.
var (
	commandWrappers = []string{"sudo", "env", "nohup", "exec", "time", "command", "nice", "timeout", "stdbuf", "proxychains", "proxychains4", "if", "elif", "then", "else", "while", "until", "do", "{", "!"}
	wrapperValues   = []string{"-u", "-g", "-n", "-f", "-s", "-k", "-C", "-h", "-p", "-U", "-D"}
)

// simpleCommand is the program a segment runs, as written, and its
// arguments, past variable assignments, redirections and wrappers such as
// sudo, env and timeout.
func simpleCommand(words []string) (string, []string) {
	var ws []string
	for i := 0; i < len(words); i++ {
		w := words[i]
		if m := redirectWord.FindString(w); m != "" {
			if m == w {
				i++
			}
			continue
		}
		ws = append(ws, w)
	}
	for len(ws) > 0 {
		for len(ws) > 0 && assignWord.MatchString(ws[0]) {
			ws = ws[1:]
		}
		if len(ws) == 0 {
			return "", nil
		}
		prog := ws[0]
		name := filepath.Base(prog)
		if !slices.Contains(commandWrappers, name) {
			return prog, ws[1:]
		}
		ws = ws[1:]
	opts:
		for len(ws) > 0 {
			switch {
			case slices.Contains(wrapperValues, ws[0]) && len(ws) > 1:
				ws = ws[2:]
			case strings.HasPrefix(ws[0], "-") || assignWord.MatchString(ws[0]):
				ws = ws[1:]
			default:
				break opts
			}
		}
		if name == "timeout" && len(ws) > 0 {
			ws = ws[1:]
		}
	}
	return "", nil
}

// hostTool describes a network tool whose arguments name hosts: hostFlags
// take a host, valueFlags take something else (a port, a file, a count) that
// must not be read as one. Without positional, only hostFlags name hosts;
// with firstOnly, only the first positional argument does, as for ssh, where
// the rest is the remote command. With bundled, short options combine getopt
// style, as in -vp 22 or -p22. With sshOptions, -o takes an ssh_config
// option, whose hosts are read too.
type hostTool struct {
	hostFlags  []string
	valueFlags []string
	positional bool
	firstOnly  bool
	bundled    bool
	sshOptions bool
}

var (
	pingTool  = hostTool{positional: true, bundled: true, valueFlags: []string{"-c", "-i", "-I", "-s", "-t", "-W", "-w", "-l", "-p", "-Q", "-M", "-m"}}
	traceTool = hostTool{positional: true, bundled: true, valueFlags: []string{"-f", "-m", "-p", "-q", "-w", "-s", "-i", "-z", "-N", "-t", "-g", "-c", "-l", "-P", "-o"}}
	mtrTool   = hostTool{positional: true, bundled: true, valueFlags: []string{"-F", "-I", "-a", "-f", "-m", "-U", "-P", "-L", "-s", "-B", "-i", "-G", "-Q", "-Z", "-M", "-c", "-o", "-y"}}
	ncTool    = hostTool{positional: true, bundled: true, hostFlags: []string{"-x", "--proxy"}, valueFlags: []string{"-p", "-s", "-w", "-i", "-q", "-X", "-e", "-c", "-o", "-O", "-T", "-V", "--sh-exec", "--lua-exec", "--exec", "--output", "--append-output", "--hex-dump", "--proxy-type", "--proxy-auth", "--source", "--source-port", "--wait", "--idle-timeout", "--max-conns", "--allow", "--allowfile", "--deny", "--denyfile"}}
)

var hostTools = map[string]hostTool{
	"nmap": {positional: true, valueFlags: []string{
		"-p", "-oN", "-oX", "-oG", "-oA", "-oS", "-oM", "-iL", "-iR", "-e", "-g", "-D", "-S", "-sI",
		"--source-port", "--script", "--script-args", "--script-args-file", "--exclude", "--excludefile",
		"--top-ports", "--port-ratio", "--min-rate", "--max-rate", "--max-retries", "--host-timeout",
		"--scan-delay", "--max-scan-delay", "--min-hostgroup", "--max-hostgroup", "--min-parallelism",
		"--max-parallelism", "--min-rtt-timeout", "--max-rtt-timeout", "--initial-rtt-timeout",
		"--data-length", "--data", "--data-string", "--ttl", "--datadir", "--stylesheet", "--resume",
		"--version-intensity", "--dns-servers", "--spoof-mac", "--mtu", "--proxies",
	}},
	"dig":        {positional: true, hostFlags: []string{"-q"}, valueFlags: []string{"-b", "-c", "-f", "-k", "-p", "-t", "-x", "-y"}},
	"host":       {positional: true, bundled: true, valueFlags: []string{"-c", "-N", "-R", "-t", "-W", "-m"}},
	"nslookup":   {positional: true},
	"nc":         ncTool,
	"ncat":       ncTool,
	"netcat":     ncTool,
	"ssh":        {positional: true, firstOnly: true, bundled: true, sshOptions: true, hostFlags: []string{"-J"}, valueFlags: []string{"-B", "-b", "-c", "-D", "-E", "-e", "-F", "-I", "-i", "-L", "-l", "-m", "-O", "-o", "-P", "-p", "-Q", "-R", "-S", "-W", "-w"}},
	"ping":       pingTool,
	"ping6":      pingTool,
	"traceroute": traceTool,
	"tracepath":  traceTool,
	"mtr":        mtrTool,
	"whois":      {positional: true, bundled: true, hostFlags: []string{"-h"}, valueFlags: []string{"-p", "-s", "-T", "-i", "-g"}},
	"nuclei":     {hostFlags: []string{"-u", "-target", "--target"}},
	"ffuf":       {hostFlags: []string{"-u"}},
}

// labTLDs are names outside the public suffix list that labs and internal
// networks use for hosts.
var labTLDs = []string{"test", "example", "invalid", "localhost", "local", "localdomain", "internal", "intranet", "lan", "corp", "home", "private", "htb", "thm"}

var (
	hostName = regexp.MustCompile(`(?i)^(?:[a-z0-9_](?:[a-z0-9_-]*[a-z0-9])?\.)+[a-z](?:[a-z0-9-]*[a-z0-9])?$`)
	sshToken = regexp.MustCompile(`%.`)
)

// hostWordTargets calls add for the bare host names the network tools in
// cmd are given as arguments.
func hostWordTargets(cmd string, add func(string)) {
	for _, seg := range shellSegments(cmd) {
		prog, args := simpleCommand(seg)
		tool, ok := hostTools[filepath.Base(prog)]
		if !ok {
			continue
		}
		for i := 0; i < len(args); i++ {
			a := args[i]
			if strings.HasPrefix(a, "-") {
				flag, val, hasVal := strings.Cut(a, "=")
				if tool.bundled && !strings.HasPrefix(a, "--") {
					flag, val, hasVal = shortFlag(a, tool.hostFlags, tool.valueFlags)
				}
				switch {
				case tool.sshOptions && flag == "-o":
					if !hasVal && i+1 < len(args) {
						i++
						val = args[i]
					}
					sshOption(val, add)
				case slices.Contains(tool.hostFlags, flag):
					if !hasVal && i+1 < len(args) {
						i++
						val, hasVal = args[i], true
					}
					if hasVal {
						for _, h := range strings.Split(val, ",") {
							hostWord(h, add)
						}
					}
				case !hasVal && slices.Contains(tool.valueFlags, flag):
					i++
				}
				continue
			}
			if !tool.positional || strings.HasPrefix(a, "+") {
				continue
			}
			hostWord(strings.TrimPrefix(a, "@"), add)
			if tool.firstOnly {
				break
			}
		}
	}
}

// sshOption calls add for the hosts an ssh_config option, given as
// "Key value" or "Key=value", connects to: HostName, each ProxyJump hop, and
// the host words of the ProxyCommand and LocalCommand commands, where the
// %h and %p tokens name no host. A token is read as a label, so
// %h.evil.com still names a host below evil.com.
func sshOption(opt string, add func(string)) {
	opt = strings.TrimSpace(sshToken.ReplaceAllString(opt, "x"))
	i := strings.IndexAny(opt, "= \t")
	if i < 0 {
		return
	}
	val := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(opt[i:]), "="))
	switch strings.ToLower(opt[:i]) {
	case "hostname":
		hostWord(strings.Trim(val, `"'`), add)
	case "proxyjump":
		for _, h := range strings.Split(strings.Trim(val, `"'`), ",") {
			hostWord(strings.TrimSpace(h), add)
		}
	case "proxycommand", "localcommand":
		hostWordTargets(val, add)
	}
}

// shortFlag splits a bundle of short options, such as -vp or -p2222, at the
// first one in flags: that option, and the rest of the word as its value.
// Without one, it returns a whole and no value.
func shortFlag(a string, flags ...[]string) (string, string, bool) {
	for j := 1; j < len(a); j++ {
		f := a[:1] + a[j:j+1]
		for _, fs := range flags {
			if slices.Contains(fs, f) {
				return f, a[j+1:], j+1 < len(a)
			}
		}
	}
	return a, "", false
}

// hostWord adds w, minus a user@ prefix and a :port suffix, when it is an IP
// address or a name that ends in a public suffix or a lab TLD.
func hostWord(w string, add func(string)) {
	if strings.Contains(w, "://") {
		return
	}
	if i := strings.LastIndexByte(w, '@'); i >= 0 {
		w = w[i+1:]
	}
	if a, err := netip.ParseAddr(strings.Trim(w, "[]")); err == nil {
		add(a.String())
		return
	}
	if ap, err := netip.ParseAddrPort(w); err == nil {
		add(ap.Addr().String())
		return
	}
	if h, _, ok := strings.Cut(w, ":"); ok {
		w = h
	}
	h := strings.ToLower(strings.TrimSuffix(w, "."))
	if !hostName.MatchString(h) {
		return
	}
	suffix, icann := publicsuffix.PublicSuffix(h)
	if !icann && !strings.Contains(suffix, ".") && !slices.Contains(labTLDs, h[strings.LastIndexByte(h, '.')+1:]) {
		return
	}
	add(h)
}

// readGateFile reads a regular file of at most maxConfigFileSize for the
// gate, which runs as the server's user: never a device, FIFO or symlink,
// with ws.Drop only one the executor could open itself, by a path free of
// symlinks, since a /proc/self link would let the server's thread past a
// directory the executor cannot search, and with confine, only a file below
// ws.Root, both checked again on the opened file so a path swapped after
// the check is not read.
func readGateFile(path string, ws Workspace, confine bool) ([]byte, bool) {
	root := ""
	if confine {
		if ws.Root == "" {
			return nil, false
		}
		root = ws.Root
	}
	if ws.Drop && (ws.UID <= 0 || ws.GID <= 0) {
		return nil, false
	}
	if root != "" || ws.Drop {
		real, err := filepath.EvalSymlinks(path)
		if err != nil || root != "" && !within(real, root) {
			return nil, false
		}
		path = real
	}
	fi, err := os.Lstat(path)
	if err != nil || !fi.Mode().IsRegular() || fi.Size() > maxConfigFileSize {
		return nil, false
	}
	var f *os.File
	if ws.Drop {
		f, err = openAsExecutor(path, ws.UID, ws.GID)
	} else {
		f, err = os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0) //nolint:gosec // checked above, and again on the open file
	}
	if err != nil {
		return nil, false
	}
	defer f.Close()
	if st, err := f.Stat(); err != nil || !os.SameFile(fi, st) {
		return nil, false
	}
	if root != "" || ws.Drop {
		p, err := os.Readlink("/proc/self/fd/" + strconv.Itoa(int(f.Fd())))
		if err == nil && root != "" && !within(p, root) || ws.Drop && (err != nil || p != path) {
			return nil, false
		}
	}
	data, err := io.ReadAll(io.LimitReader(f, maxConfigFileSize+1))
	if err != nil || len(data) > maxConfigFileSize {
		return nil, false
	}
	return data, true
}

// readFile reads path with readGateFile, counting the attempt whatever its
// outcome; past maxGateReads it reads nothing and sets tooManyReads, which
// blocks the command.
func (c *shellCommand) readFile(path string, confine bool) ([]byte, bool) {
	if c.reads == maxGateReads {
		c.tooManyReads = true
		return nil, false
	}
	c.reads++
	return readGateFile(path, c.ws, confine)
}

// interpreter describes how a script interpreter takes its script: a short
// option with a letter in inline, or a long option in inlineLong, means the
// code is on the command line or a module runs, so no script file follows;
// valueFlags take a value that is not the script, attached, after = or as
// the next argument, and of those, preload take a file the interpreter runs
// before the script; attached letters take the rest of their word, if any,
// and never the next argument. Short options combine getopt style, so in
// -I/lib or -Wignore the value's letters are not options.
type interpreter struct {
	inline     string
	inlineLong []string
	valueFlags []string
	preload    []string
	attached   string
}

// shortOptions reads a bundle of short options, such as -lne or -I/lib: it
// reports whether one of them takes inline code, or else the one that takes
// a value, with the rest of the word as that value.
func (in interpreter) shortOptions(a string) (inline bool, flag, val string) {
	for j := 1; j < len(a); j++ {
		c := a[j]
		switch {
		case a[0] == '-' && strings.IndexByte(in.inline, c) >= 0:
			return true, "", ""
		case slices.Contains(in.valueFlags, a[:1]+string(c)):
			return false, a[:1] + string(c), a[j+1:]
		case strings.IndexByte(in.attached, c) >= 0:
			return false, "", ""
		}
	}
	return false, "", ""
}

var (
	shellInterpreter = interpreter{
		inline:     "c",
		valueFlags: []string{"-o", "-O", "+o", "+O", "--rcfile", "--init-file"},
		preload:    []string{"--rcfile", "--init-file"},
	}
	pythonInterpreter = interpreter{inline: "cm", valueFlags: []string{"-W", "-X", "-Q", "--check-hash-based-pycs"}}
	nodeInterpreter   = interpreter{
		inline:     "ep",
		inlineLong: []string{"--eval", "--print", "--run"},
		valueFlags: []string{
			"-r", "--require", "--import", "--loader", "--experimental-loader", "-C", "--conditions",
			"--allow-fs-read", "--allow-fs-write", "--build-snapshot-config", "--cpu-prof-dir",
			"--cpu-prof-interval", "--cpu-prof-name", "--diagnostic-dir", "--disable-proto", "--disable-warning",
			"--dns-result-order", "--env-file", "--env-file-if-exists", "--experimental-config-file",
			"--experimental-default-type", "--experimental-sea-config", "--experimental-test-isolation",
			"--heap-prof-dir", "--heap-prof-interval", "--heap-prof-name", "--heapsnapshot-near-heap-limit",
			"--heapsnapshot-signal", "--icu-data-dir", "--input-type", "--debug-port", "--inspect-port",
			"--inspect-publish-uid", "--localstorage-file", "--max-http-header-size",
			"--max-old-space-size-percentage", "--network-family-autoselection-attempt-timeout",
			"--openssl-config", "--redirect-warnings", "--report-directory", "--report-dir", "--report-filename",
			"--report-signal", "--secure-heap", "--secure-heap-min", "--snapshot-blob", "--test-concurrency",
			"--test-coverage-branches", "--test-coverage-exclude", "--test-coverage-functions",
			"--test-coverage-include", "--test-coverage-lines", "--test-name-pattern", "--test-reporter",
			"--test-reporter-destination", "--test-shard", "--test-skip-pattern", "--test-timeout", "--title",
			"--tls-cipher-list", "--tls-keylog", "--trace-event-categories", "--trace-event-file-pattern",
			"--trace-require-module", "--unhandled-rejections", "--use-largepages", "--v8-pool-size",
			"--watch-kill-signal", "--watch-path",
		},
		preload: []string{"-r", "--require", "--import", "--loader", "--experimental-loader"},
	}
	rubyInterpreter = interpreter{
		inline: "e",
		valueFlags: []string{
			"-I", "-r", "-C", "-E", "--encoding", "--external-encoding", "--internal-encoding", "--dump",
			"--enable", "--disable", "--parser", "--backtrace-limit", "--crash-report",
		},
		preload:  []string{"-r"},
		attached: "iFKWx",
	}
	pythonName = regexp.MustCompile(`^(python|pypy)[0-9.]*$`)
)

var interpreters = map[string]interpreter{
	"bash":   shellInterpreter,
	"sh":     shellInterpreter,
	"zsh":    shellInterpreter,
	"dash":   shellInterpreter,
	"ksh":    shellInterpreter,
	"ash":    shellInterpreter,
	"source": {},
	".":      {},
	"perl":   {inline: "eE", valueFlags: []string{"-I", "-M", "-m"}, attached: "iCdDFVx"},
	"ruby":   rubyInterpreter,
	"node":   nodeInterpreter,
	"nodejs": nodeInterpreter,
	"php":    {inline: "rR", valueFlags: []string{"-c", "-d", "-z"}},
}

// maxGateReads bounds how many files, scripts and config files alike, one
// command's check tries to read: at most 16 MiB, and with executor ids 16
// short-lived threads, per hook call, well above what a real command names.
const maxGateReads = 16

type gateScript struct {
	name string
	text string
}

// executedScripts reads the scripts cmd runs, by path (./x.sh, tools/scan)
// or through an interpreter (bash x.sh, python3 x.py, source env.sh), and
// the files an interpreter preloads (node -r a.js), with comment lines left
// out. Only text files below the workspace's Root are read.
func (c *shellCommand) executedScripts() []gateScript {
	if c.ws.Root == "" {
		return nil
	}
	var out []gateScript
	seen := map[string]bool{}
	for _, seg := range shellSegments(c.cmd) {
		for _, script := range scriptArgs(simpleCommand(seg)) {
			path := c.ws.path(script)
			if seen[path] {
				continue
			}
			seen[path] = true
			data, ok := c.readFile(path, true)
			if !ok || slices.Contains(data, 0) {
				continue
			}
			out = append(out, gateScript{name: script, text: scriptText(data)})
		}
	}
	return out
}

// scriptArgs lists the files that prog, run with args, executes: the files
// its interpreter options preload, then the script.
func scriptArgs(prog string, args []string) []string {
	name := filepath.Base(prog)
	in, ok := interpreters[name]
	if !ok && pythonName.MatchString(name) {
		in, ok = pythonInterpreter, true
	}
	if !ok {
		if strings.Contains(prog, "/") {
			return []string{prog}
		}
		return nil
	}
	var files []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		flag, val, hasVal := strings.Cut(a, "=")
		switch {
		// A shell takes - as --; other interpreters then read stdin, and
		// the next argument is read too, to be safe.
		case a == "--", a == "-":
			if i+1 < len(args) {
				files = append(files, args[i+1])
			}
			return files
		case slices.Contains(in.inlineLong, flag):
			return files
		case slices.Contains(in.valueFlags, flag):
		case strings.HasPrefix(a, "--"):
			continue
		case len(a) > 1 && (a[0] == '-' || a[0] == '+'):
			var inline bool
			inline, flag, val = in.shortOptions(a)
			if inline {
				return files
			}
			if flag == "" {
				continue
			}
			hasVal = val != ""
		default:
			return append(files, a)
		}
		if !hasVal && i+1 < len(args) {
			i++
			val = args[i]
		}
		if slices.Contains(in.preload, flag) && val != "" {
			files = append(files, val)
		}
	}
	return files
}

func scriptText(data []byte) string {
	var b strings.Builder
	for line := range strings.SplitSeq(string(data), "\n") {
		if t := strings.TrimSpace(line); strings.HasPrefix(t, "#") || strings.HasPrefix(t, "//") {
			continue
		}
		b.WriteString(line)
		b.WriteByte('\n')
	}
	return b.String()
}

// risk scores the command with ShellRisk, and the workspace scripts it runs
// too, keeping the highest score and naming each script's reasons after it.
func (c shellCommand) risk() RiskReport {
	r := ShellRisk(c.cmd)
	for _, s := range c.scripts {
		sr := ShellRisk(s.text)
		if sr.Score > r.Score {
			r.Score, r.Level = sr.Score, sr.Level
		}
		for _, reason := range sr.Reasons {
			r.Reasons = append(r.Reasons, s.name+": "+reason)
		}
	}
	return r
}
