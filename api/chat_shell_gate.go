package api

import (
	"io"
	"net/netip"
	"os"
	"os/user"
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
// understands quotes, $'...' escapes, backslashes and the separators ; & |
// ( ) and newlines, which is enough to find each command's name and
// arguments; it expands nothing. A $( or ` command substitution is a
// segment of its own, and the command it sits in goes on after it.
func shellSegments(cmd string) [][]string {
	var segs [][]string
	var words []string
	cur := &strings.Builder{}
	inWord := false
	// open holds the double quotes, substitutions and subshells in a
	// substitution still open, innermost last: " for a quote, $ for $(, `
	// for a backtick and ( for a subshell. outer holds the command each
	// open substitution sits in.
	var open []byte
	type frame struct {
		words  []string
		cur    *strings.Builder
		inWord bool
	}
	var outer []frame
	inner := func() byte {
		if len(open) == 0 {
			return 0
		}
		return open[len(open)-1]
	}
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
	openSub := func(c byte) {
		outer = append(outer, frame{words, cur, inWord})
		words, inWord = nil, false
		cur = &strings.Builder{}
		open = append(open, c)
	}
	closeSub := func() {
		endSeg()
		f := outer[len(outer)-1]
		outer = outer[:len(outer)-1]
		open = open[:len(open)-1]
		words, inWord = f.words, f.inWord
		cur = f.cur
	}
	for i := 0; i < len(cmd); i++ {
		c := cmd[i]
		if inner() == '"' {
			switch {
			case c == '"':
				open = open[:len(open)-1]
				inWord = true
			case c == '\\' && i+1 < len(cmd) && strings.IndexByte("$`\"\\\n", cmd[i+1]) >= 0:
				i++
				if cmd[i] != '\n' {
					cur.WriteByte(cmd[i])
					inWord = true
				}
			case c == '$' && i+1 < len(cmd) && cmd[i+1] == '(':
				openSub('$')
				i++
			case c == '`':
				openSub('`')
			default:
				cur.WriteByte(c)
				inWord = true
			}
			continue
		}
		switch {
		case c == '\'':
			inWord = true
			j := strings.IndexByte(cmd[i+1:], '\'')
			if j < 0 {
				j = len(cmd) - i - 1
			}
			cur.WriteString(cmd[i+1 : i+1+j])
			i += j + 1
		case c == '$' && i+1 < len(cmd) && cmd[i+1] == '\'':
			inWord = true
			i = ansiCString(cmd, i+2, cur)
		case c == '"', c == '$' && i+1 < len(cmd) && cmd[i+1] == '"':
			inWord = true
			if c == '$' {
				i++
			}
			open = append(open, '"')
		case c == ')' && inner() == '$', c == '`' && inner() == '`':
			closeSub()
		case c == ')' && inner() == '(':
			endSeg()
			open = open[:len(open)-1]
		case c == '`':
			openSub('`')
		case c == '$' && i+1 < len(cmd) && cmd[i+1] == '(':
			openSub('$')
			i++
		case c == '(' && len(open) > 0:
			endSeg()
			open = append(open, '(')
		case c == '\\' && i+1 < len(cmd):
			i++
			if cmd[i] != '\n' {
				cur.WriteByte(cmd[i])
				inWord = true
			}
		case c == ' ' || c == '\t' || c == '\r':
			endWord()
		case strings.IndexByte(";&|()\n", c) >= 0:
			endSeg()
		default:
			cur.WriteByte(c)
			inWord = true
		}
	}
	for len(outer) > 0 {
		for inner() != '$' && inner() != '`' {
			open = open[:len(open)-1]
		}
		closeSub()
	}
	endSeg()
	return segs
}

// ansiCString writes the text of a $'...' string whose body starts at
// cmd[i] to b, with its backslash escapes decoded as bash does, and returns
// the index of its closing quote.
func ansiCString(cmd string, i int, b *strings.Builder) int {
	for ; i < len(cmd) && cmd[i] != '\''; i++ {
		if cmd[i] != '\\' || i+1 == len(cmd) {
			b.WriteByte(cmd[i])
			continue
		}
		i++
		c := cmd[i]
		if j := strings.IndexByte(`abefnrtvE`, c); j >= 0 {
			b.WriteByte("\a\b\x1b\f\n\r\t\v\x1b"[j])
			continue
		}
		base, digits, set := 16, 0, "0123456789abcdefABCDEF"
		switch c {
		case 'x':
			digits = 2
		case 'u':
			digits = 4
		case 'U':
			digits = 8
		case '0', '1', '2', '3', '4', '5', '6', '7':
			base, digits, set = 8, 3, "01234567"
			i--
		case 'c':
			if i+1 < len(cmd) {
				i++
				b.WriteByte(cmd[i] & 0x1f)
			}
			continue
		case '\\', '\'', '"', '?':
			b.WriteByte(c)
			continue
		default:
			b.WriteByte('\\')
			b.WriteByte(c)
			continue
		}
		j := i + 1
		for j < len(cmd) && j-i <= digits && strings.IndexByte(set, cmd[j]) >= 0 {
			j++
		}
		if j == i+1 {
			b.WriteByte('\\')
			b.WriteByte(c)
			continue
		}
		v, _ := strconv.ParseUint(cmd[i+1:j], base, 32)
		if c == 'u' || c == 'U' {
			b.WriteRune(rune(v))
		} else {
			b.WriteByte(byte(v))
		}
		i = j - 1
	}
	return i
}

var (
	assignWord   = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*=`)
	redirectWord = regexp.MustCompile(`^[0-9]*(>>?|<<?<?|>&|<&)`)
)

// commandWrappers run the command after their own options, as do the shell
// reserved words that can start a segment; wrapperValues are those options
// that take a value, and xargsValues xargs's, which combine getopt style.
var (
	commandWrappers = []string{"sudo", "env", "nohup", "exec", "time", "command", "nice", "timeout", "stdbuf", "proxychains", "proxychains4", "xargs", "if", "elif", "then", "else", "while", "until", "do", "{", "!"}
	wrapperValues   = []string{"-u", "-g", "-n", "-f", "-s", "-k", "-C", "-h", "-p", "-U", "-D"}
	xargsValues     = []string{"-a", "-d", "-E", "-I", "-L", "-n", "-P", "-s", "--arg-file", "--delimiter", "--max-args", "--max-procs", "--max-chars", "--process-slot-var"}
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
		values := wrapperValues
		if name == "xargs" {
			values = xargsValues
		}
	opts:
		for len(ws) > 0 {
			flag := ws[0]
			if name == "xargs" && !strings.HasPrefix(flag, "--") {
				if f, _, attached := shortFlag(flag, values); !attached {
					flag = f
				}
			}
			switch {
			case slices.Contains(values, flag) && len(ws) > 1:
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

// shells take a command line as the argument to -c.
var shells = []string{"bash", "sh", "dash", "zsh", "ash", "ksh"}

// inlineCommand is the command line prog, run with args, takes as an
// argument and runs: a shell's -c string, or the words eval joins.
func inlineCommand(prog string, args []string) (string, bool) {
	name := filepath.Base(prog)
	if name == "eval" {
		return strings.Join(args, " "), len(args) > 0
	}
	if !slices.Contains(shells, name) {
		return "", false
	}
	inline := false
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--", a == "-":
			if inline && i+1 < len(args) {
				return args[i+1], true
			}
			return "", false
		case a == "--rcfile", a == "--init-file":
			i++
		case strings.HasPrefix(a, "--"):
		case len(a) > 1 && (a[0] == '-' || a[0] == '+'):
			inline = inline || a[0] == '-' && strings.IndexByte(a, 'c') > 0
			// As in bash, each o or O in a bundle takes the next argument.
			i += strings.Count(a, "o") + strings.Count(a, "O")
		case inline:
			return a, true
		default:
			return "", false
		}
	}
	return "", false
}

// hostTool describes a network tool whose arguments name hosts: hostFlags
// take a host, valueFlags take something else (a port, a file, a count) that
// must not be read as one, and shellFlags take a command line, such as
// rsync's remote shell, whose hosts are read. Without positional, only flags
// name hosts; with firstOnly, only the first positional argument does, as
// for ssh, where the rest is the remote command. With remotePaths,
// positional arguments are scp and rsync operands, which name a host only
// when remote, as host:path, unless firstOnly, as for sftp, whose bare
// destination is a host. With bundled, short options combine getopt style,
// as in -vp 22 or -p22. With sshOptions, -o takes an ssh_config option and
// -F an ssh_config file, whose hosts are read too. With sshConfig, the tool
// connects over ssh, which reads the default user and system config unless
// -F is given. programFlags take a local program the tool runs in place of
// ssh, which is read like a script.
type hostTool struct {
	hostFlags    []string
	valueFlags   []string
	shellFlags   []string
	programFlags []string
	positional   bool
	firstOnly    bool
	remotePaths  bool
	bundled      bool
	sshOptions   bool
	sshConfig    bool
}

var (
	pingTool  = hostTool{positional: true, bundled: true, valueFlags: []string{"-c", "-i", "-I", "-s", "-t", "-W", "-w", "-l", "-p", "-Q", "-M", "-m"}}
	traceTool = hostTool{positional: true, bundled: true, valueFlags: []string{"-f", "-m", "-p", "-q", "-w", "-s", "-i", "-z", "-N", "-t", "-g", "-c", "-l", "-P", "-o"}}
	mtrTool   = hostTool{positional: true, bundled: true, valueFlags: []string{"-F", "-I", "-a", "-f", "-m", "-U", "-P", "-L", "-s", "-B", "-i", "-G", "-Q", "-Z", "-M", "-c", "-o", "-y"}}
	ncTool    = hostTool{positional: true, bundled: true, hostFlags: []string{"-x", "--proxy"}, valueFlags: []string{"-p", "-s", "-w", "-i", "-q", "-X", "-e", "-c", "-o", "-O", "-T", "-V", "--sh-exec", "--lua-exec", "--exec", "--output", "--append-output", "--hex-dump", "--proxy-type", "--proxy-auth", "--source", "--source-port", "--wait", "--idle-timeout", "--max-conns", "--allow", "--allowfile", "--deny", "--denyfile"}}
	// scp's and sftp's options are OpenSSH 9.9's.
	scpTool  = hostTool{positional: true, remotePaths: true, bundled: true, sshOptions: true, sshConfig: true, hostFlags: []string{"-J"}, shellFlags: []string{"-D"}, programFlags: []string{"-S"}, valueFlags: []string{"-c", "-F", "-i", "-l", "-o", "-P", "-S", "-X"}}
	sftpTool = hostTool{positional: true, firstOnly: true, remotePaths: true, bundled: true, sshOptions: true, sshConfig: true, hostFlags: []string{"-J"}, shellFlags: []string{"-D"}, programFlags: []string{"-S"}, valueFlags: []string{"-B", "-b", "-c", "-F", "-i", "-l", "-o", "-P", "-R", "-S", "-s", "-X"}}
	// rsync's options are rsync 3.x's, with the aliases its manual lists.
	rsyncTool = hostTool{positional: true, remotePaths: true, bundled: true, sshConfig: true, shellFlags: []string{"-e", "--rsh"}, valueFlags: []string{
		"-B", "-f", "-T", "-M", "-@",
		"--info", "--debug", "--stderr", "--backup-dir", "--suffix", "--confine-root", "--chmod", "--checksum-choice", "--cc",
		"--block-size", "--rsync-path", "--max-delete", "--max-size", "--min-size", "--max-alloc", "--partial-dir",
		"--usermap", "--groupmap", "--chown", "--timeout", "--contimeout", "--modify-window", "--temp-dir",
		"--compare-dest", "--copy-dest", "--link-dest", "--compress-choice", "--zc", "--compress-level", "--zl",
		"--compress-threads", "--zt", "--skip-compress", "--filter", "--exclude", "--exclude-from", "--include",
		"--include-from", "--files-from", "--copy-as", "--address", "--port", "--sockopts", "--outbuf",
		"--remote-option", "--out-format", "--log-format", "--log-file", "--log-file-format", "--password-file",
		"--early-input", "--bwlimit", "--stop-after", "--time-limit", "--stop-at", "--write-batch",
		"--only-write-batch", "--read-batch", "--protocol", "--iconv", "--checksum-seed",
	}}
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
	"ssh":        {positional: true, firstOnly: true, bundled: true, sshOptions: true, sshConfig: true, hostFlags: []string{"-J"}, valueFlags: []string{"-B", "-b", "-c", "-D", "-E", "-e", "-F", "-I", "-i", "-L", "-l", "-m", "-O", "-o", "-P", "-p", "-Q", "-R", "-S", "-W", "-w"}},
	"scp":        scpTool,
	"sftp":       sftpTool,
	"rsync":      rsyncTool,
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
	hostName   = regexp.MustCompile(`(?i)^(?:[a-z0-9_](?:[a-z0-9_-]*[a-z0-9])?\.)+[a-z](?:[a-z0-9-]*[a-z0-9])?$`)
	hostLabels = regexp.MustCompile(`(?i)^[a-z0-9_](?:[a-z0-9_-]*[a-z0-9])?(?:\.[a-z0-9_](?:[a-z0-9_-]*[a-z0-9])?)*$`)
	sshToken   = regexp.MustCompile(`%.`)
)

// sshSystemConfig is the system-wide config ssh reads after the user's.
var sshSystemConfig = "/etc/ssh/ssh_config"

// maxSSHConfigFiles bounds how many ssh config files one command's check
// opens and how many Include patterns it expands, maxSSHIncludeDepth how
// deep Include lines are followed, maxHostScanNesting how deep it reads
// command lines inside command lines, such as a ProxyCommand in rsync -e,
// and maxCanonicalDomains how many distinct CanonicalDomains it takes, the
// most ssh accepts on one line.
const (
	maxSSHConfigFiles   = 8
	maxSSHIncludeDepth  = 4
	maxHostScanNesting  = 8
	maxCanonicalDomains = 32
)

// rshEnv are the variables whose value rsync runs as a command line to reach
// the remote host.
var rshEnv = []string{"RSYNC_RSH=", "RSYNC_CONNECT_PROG="}

// hostScan finds the bare host names the network tools in commands are
// given, calling add for each, and reads the ssh config files they load with
// read, which reads a file for the gate, at most maxSSHConfigFiles of them.
// A relative path is below ws.Cwd. limited is set when it leaves out config
// or a command line past one of its bounds. system is set while it reads
// the system config, defaults once it has read the default configs, and
// canonicalize, domains and dests collect what canonicalHosts needs.
type hostScan struct {
	ws           Workspace
	add          func(string)
	read         func(path string) ([]byte, bool)
	files        int
	includes     int
	nesting      int
	seen         map[string]bool
	limited      bool
	system       bool
	defaults     bool
	canonicalize bool
	domains      []string
	dests        []string
}

// command calls add for the hosts the network tools in cmd name.
func (s *hostScan) command(cmd string) {
	if s.nesting == maxHostScanNesting {
		s.limited = true
		return
	}
	s.nesting++
	defer func() { s.nesting-- }()
	for _, seg := range shellSegments(cmd) {
		for _, w := range seg {
			if v, ok := strings.CutPrefix(w, "SSH_CONFIG="); ok {
				s.cmdConfig(v)
			}
			for _, env := range rshEnv {
				if v, ok := strings.CutPrefix(w, env); ok {
					s.command(v)
				}
			}
		}
		prog, args := simpleCommand(seg)
		if inner, ok := inlineCommand(prog, args); ok {
			s.command(inner)
		}
		tool, ok := hostTools[filepath.Base(prog)]
		if !ok {
			continue
		}
		defaults, connects := tool.sshConfig, false
		for i := 0; i < len(args); i++ {
			a := args[i]
			if strings.HasPrefix(a, "-") {
				flag, val, hasVal := strings.Cut(a, "=")
				if tool.bundled && !strings.HasPrefix(a, "--") {
					flag, val, hasVal = shortFlag(a, tool.hostFlags, tool.valueFlags, tool.shellFlags)
				}
				ssh := tool.sshOptions && (flag == "-o" || flag == "-F")
				host := slices.Contains(tool.hostFlags, flag)
				shell := slices.Contains(tool.shellFlags, flag)
				if !ssh && !host && !shell && !slices.Contains(tool.valueFlags, flag) {
					continue
				}
				if ssh && flag == "-F" {
					defaults = false
				}
				if !hasVal {
					if i+1 == len(args) {
						continue
					}
					i++
					val = args[i]
				}
				switch {
				case ssh && flag == "-o":
					s.sshOption(val, 0)
				case ssh && val != "none":
					s.cmdConfig(val)
				case host && tool.sshConfig:
					for _, h := range strings.Split(val, ",") {
						s.dest(h)
					}
				case host:
					for _, h := range strings.Split(val, ",") {
						hostWord(h, s.add)
					}
				case shell:
					s.command(val)
				}
				continue
			}
			if !tool.positional || strings.HasPrefix(a, "+") {
				continue
			}
			if tool.remotePaths {
				if h, ok := remoteHost(a); ok {
					a = h
				} else if !tool.firstOnly {
					continue
				}
			}
			if tool.sshConfig {
				connects = true
				s.dest(strings.TrimPrefix(a, "@"))
			} else {
				hostWord(strings.TrimPrefix(a, "@"), s.add)
			}
			if tool.firstOnly {
				break
			}
		}
		if defaults && connects {
			s.defaultConfigs()
		}
	}
}

// dest calls add for an ssh destination or HostName, which ssh
// canonicalizes too, as hostWord does, and keeps its
// name, minus a user@ prefix and a :port suffix, for canonicalHosts: up to
// one more than maxScopeTargets distinct names, since that many with a
// valid CanonicalDomains entry already name more targets than the gate
// checks.
func (s *hostScan) dest(w string) {
	hostWord(w, s.add)
	if strings.Contains(w, "://") || strings.Contains(w, "[") {
		return
	}
	if i := strings.LastIndexByte(w, '@'); i >= 0 {
		w = w[i+1:]
	}
	w, _, _ = strings.Cut(w, ":")
	w = strings.ToLower(w)
	if _, err := netip.ParseAddr(w); err == nil || !hostLabels.MatchString(w) || slices.Contains(s.dests, w) || len(s.dests) > maxScopeTargets {
		return
	}
	s.dests = append(s.dests, w)
}

// defaultConfigs reads, once per scan, the configs ssh loads when no -F is
// given: the user config, ~/.ssh/config, then the system config. ssh takes ~
// from the passwd entry, the workspace for an executor account, else the
// server user's home, while HOME is the directory the command starts in,
// so below Cwd and Root are both read. A default that does not exist does
// not count against the read caps, so it denies no ordinary command; each
// costs one lstat of a fixed path.
func (s *hostScan) defaultConfigs() {
	if s.defaults {
		return
	}
	s.defaults = true
	var homes []string
	if !s.ws.Drop {
		if h, err := os.UserHomeDir(); err == nil {
			homes = append(homes, h)
		}
	}
	for _, h := range append(homes, s.ws.Cwd, s.ws.Root) {
		if h == "" {
			continue
		}
		if p := filepath.Join(h, ".ssh", "config"); exists(p) {
			s.config(p, 0)
		}
	}
	if exists(sshSystemConfig) {
		s.system = true
		s.config(sshSystemConfig, 0)
		s.system = false
	}
}

func exists(p string) bool {
	_, err := os.Lstat(p)
	return err == nil
}

// canonicalHosts calls add for the names ssh canonicalizes a destination
// to, <host>.<domain> for each CanonicalDomains entry, when an option or
// config file the scan read sets CanonicalizeHostname yes or always.
func (s *hostScan) canonicalHosts() {
	if !s.canonicalize {
		return
	}
	for _, h := range s.dests {
		for _, d := range s.domains {
			hostWord(h+"."+d, s.add)
		}
	}
}

// cmdConfig reads the ssh config file a command names, as the shell expands
// its path: a relative path or a leading ~+/ is below Cwd, a leading ~/ is
// below the command's HOME, the directory it starts in, so both Cwd and
// Root are read, and ~user/ is below that account's home.
func (s *hostScan) cmdConfig(p string) {
	if rest, ok := strings.CutPrefix(p, "~/"); ok {
		s.config(s.ws.path(rest), 0)
		if s.ws.Root != "" {
			s.config(filepath.Join(s.ws.Root, rest), 0)
		}
		return
	}
	if rest, ok := strings.CutPrefix(p, "~+/"); ok {
		p = rest
	}
	s.config(s.ws.path(userHome(p)), 0)
}

// userHome expands a leading ~user/ to that account's home directory, as
// the shell and ssh do.
func userHome(p string) string {
	if !strings.HasPrefix(p, "~") {
		return p
	}
	name, rest, _ := strings.Cut(p[1:], "/")
	if name == "" || name == "+" || name == "-" {
		return p
	}
	u, err := user.Lookup(name)
	if err != nil {
		return p
	}
	return filepath.Join(u.HomeDir, rest)
}

// sshOption calls add for the hosts an ssh_config option, given as
// "Key value" or "Key=value", connects to: HostName, each ProxyJump hop, and
// the host words of the commands ProxyCommand, LocalCommand,
// KnownHostsCommand and Match exec run, where the %h and %p tokens name no
// host. A token is read as a label, so %h.evil.com still names a host below
// evil.com. Include reads the files it names, at depth, the levels of
// Include that led to the option.
func (s *hostScan) sshOption(opt string, depth int) {
	opt = strings.TrimSpace(opt)
	i := strings.IndexAny(opt, "= \t")
	if i < 0 {
		return
	}
	raw := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(opt[i:]), "="))
	val := sshToken.ReplaceAllString(raw, "x")
	switch strings.ToLower(opt[:i]) {
	case "hostname":
		s.dest(strings.Trim(val, `"'`))
	case "proxyjump":
		for _, h := range strings.Split(strings.Trim(val, `"'`), ",") {
			s.dest(strings.TrimSpace(h))
		}
	case "canonicalizehostname":
		if v := strings.ToLower(strings.Trim(raw, `"'`)); v == "yes" || v == "always" {
			s.canonicalize = true
		}
	case "canonicaldomains":
		for _, d := range strings.Fields(strings.Trim(raw, `"'`)) {
			d = strings.ToLower(strings.Trim(d, "."))
			if slices.Contains(s.domains, d) {
				continue
			}
			if len(s.domains) == maxCanonicalDomains {
				s.limited = true
				return
			}
			s.domains = append(s.domains, d)
		}
	case "proxycommand", "localcommand", "knownhostscommand":
		s.command(val)
	case "match":
		for _, seg := range shellSegments(val) {
			for j := 0; j+1 < len(seg); j++ {
				if strings.EqualFold(strings.TrimPrefix(seg[j], "!"), "exec") {
					s.command(seg[j+1])
				}
			}
		}
	case "include":
		if depth >= maxSSHIncludeDepth {
			s.limited = true
			return
		}
		for _, seg := range shellSegments(raw) {
			for _, pattern := range seg {
				s.include(pattern, depth+1)
			}
		}
	}
}

// include reads the files an Include pattern matches, in lexical order. As
// ssh does in a user config, which -F and -o are, a relative pattern is
// below ~/.ssh, where ~ is the home directory ssh looks up: the workspace,
// the executor account's home, under Drop, else the server user's, and
// ~user/ is that account's home. In the system config and the files it
// includes, a relative pattern is beside it, and ssh refuses a ~ one. Only
// the last path element may hold a wildcard, so expanding one is a single
// directory read.
func (s *hostScan) include(pattern string, depth int) {
	if s.files >= maxSSHConfigFiles || s.includes >= maxSSHConfigFiles {
		s.limited = true
		return
	}
	s.includes++
	if s.system {
		if strings.HasPrefix(pattern, "~") {
			return
		}
		if !filepath.IsAbs(pattern) {
			pattern = filepath.Join(filepath.Dir(sshSystemConfig), pattern)
		}
	}
	home := s.ws.Root
	if !s.ws.Drop {
		home, _ = os.UserHomeDir()
	}
	pattern = userHome(pattern)
	if !filepath.IsAbs(pattern) {
		if home == "" {
			return
		}
		if rest, ok := strings.CutPrefix(pattern, "~/"); ok {
			pattern = filepath.Join(home, rest)
		} else {
			pattern = filepath.Join(home, ".ssh", pattern)
		}
	}
	if strings.ContainsAny(filepath.Dir(pattern), `*?[\`) {
		s.limited = true
		return
	}
	matches, err := filepath.Glob(pattern)
	if err != nil {
		return
	}
	for _, m := range matches {
		s.config(m, depth)
	}
}

// config reads an ssh config file, calling add for the targets its lines
// name, as on a command line, and for the hosts its options connect to.
func (s *hostScan) config(path string, depth int) {
	if s.seen[path] {
		return
	}
	if s.files >= maxSSHConfigFiles {
		s.limited = true
		return
	}
	if s.seen == nil {
		s.seen = map[string]bool{}
	}
	s.seen[path] = true
	s.files++
	data, ok := s.read(path)
	if !ok {
		return
	}
	for line := range strings.SplitSeq(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || line[0] == '#' {
			continue
		}
		extractTargets(line, s.add)
		s.sshOption(line, depth)
	}
}

// remoteHost is the [user@]host part of an scp or rsync operand, such as
// user@host:path, [v6]:path or host::module, and false for a local path:
// as scp and rsync read it, an operand is remote when a colon comes before
// any slash.
func remoteHost(w string) (string, bool) {
	bracket := strings.HasPrefix(w, "[")
	for i := 0; i < len(w); i++ {
		switch {
		case w[i] == '@' && strings.HasPrefix(w[i+1:], "["):
			bracket = true
		case w[i] == ']' && bracket && strings.HasPrefix(w[i+1:], ":"):
			return w[:i+1], true
		case w[i] == ':' && !bracket:
			return w[:i], i > 0
		case w[i] == '/':
			return "", false
		}
	}
	return "", false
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
	if v6, _, ok := strings.Cut(w, "]"); ok && strings.HasPrefix(v6, "[") {
		w = v6[1:]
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

// executedScripts reads the scripts cmd and the command lines nested in it
// run, by path (./x.sh, tools/scan) or through an interpreter (bash x.sh,
// python3 x.py, source env.sh), and the files an interpreter preloads
// (node -r a.js), with comment lines left out. Only text files below the
// workspace's Root are read.
func (c *shellCommand) executedScripts() []gateScript {
	if c.ws.Root == "" {
		return nil
	}
	var out []gateScript
	seen := map[string]bool{}
	for _, line := range c.lines {
		for _, seg := range shellSegments(line) {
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
	}
	return out
}

// commandLines lists cmd and the command lines nested in it, such as a
// shell's -c string, at most maxHostScanNesting deep, as hostScan reads
// them; past that it sets hostsLimited.
func (c *shellCommand) commandLines() []string {
	lines := []string{c.cmd}
	next := lines
	for depth := 1; len(next) > 0; depth++ {
		var inner []string
		for _, line := range next {
			for _, seg := range shellSegments(line) {
				if l, ok := inlineCommand(simpleCommand(seg)); ok {
					inner = append(inner, l)
				}
			}
		}
		if depth == maxHostScanNesting && len(inner) > 0 {
			c.hostsLimited = true
			break
		}
		lines = append(lines, inner...)
		next = inner
	}
	return lines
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
		var files []string
		if strings.Contains(prog, "/") {
			files = append(files, prog)
		}
		if tool := hostTools[name]; tool.programFlags != nil {
			files = append(files, tool.programs(args)...)
		}
		return files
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

// programs lists the local programs args give the tool's programFlags, such
// as scp -S prog, by path: a bare name is looked up in PATH, as for a
// command.
func (t hostTool) programs(args []string) []string {
	var out []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			break
		}
		if !strings.HasPrefix(a, "-") {
			continue
		}
		flag, val, hasVal := shortFlag(a, t.hostFlags, t.valueFlags, t.shellFlags)
		if !slices.Contains(t.hostFlags, flag) && !slices.Contains(t.valueFlags, flag) && !slices.Contains(t.shellFlags, flag) {
			continue
		}
		if !hasVal && i+1 < len(args) {
			i++
			val = args[i]
		}
		if slices.Contains(t.programFlags, flag) && strings.Contains(val, "/") {
			out = append(out, val)
		}
	}
	return out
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

// risk scores the command, with the command lines nested in it, with
// ShellRisk, and the workspace scripts it runs too, keeping the highest score
// and naming each script's reasons after it.
func (c shellCommand) risk() RiskReport {
	r := ShellRisk(c.lines...)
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
