package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/SREsAreHumanToo/ARTEX-CC/api"
)

// webInfo is what a first-time user needs to reach a --web server: printed by
// serve at every start and again on demand by the web-info command.
type webInfo struct {
	URL          string
	AuthRequired bool
	PasswordSet  bool
	SetupToken   string
	DataDir      string
	ProxyAddr    string
	InDocker     bool
	Egress       string
}

// publicURL is where a browser reaches the server: ARTEX_PUBLIC_URL when set
// (the Docker image sets it to the published host port), else the listen address.
func publicURL(listen string) string {
	if v := strings.TrimRight(os.Getenv("ARTEX_PUBLIC_URL"), "/"); v != "" {
		return v
	}
	return strings.TrimSuffix(setupURL(listen), "/setup")
}

func publicProxy(addr string) string {
	if v := os.Getenv("ARTEX_PUBLIC_PROXY"); v != "" {
		return v
	}
	return addr
}

// containerMarkers are files whose presence means this process is inside a
// container. Docker creates /.dockerenv; Podman creates /run/.containerenv.
var containerMarkers = []string{"/.dockerenv", "/run/.containerenv"}

func inDocker() bool {
	return hasContainerMarker(os.Stat, containerMarkers...)
}

func hasContainerMarker(stat func(string) (os.FileInfo, error), markers ...string) bool {
	for _, path := range markers {
		if _, err := stat(path); err == nil {
			return true
		}
	}
	return false
}

func printWebInfo(w io.Writer, i webInfo) {
	const rule = "------------------------------------------------------------------------"
	data := i.DataDir
	if abs, err := filepath.Abs(data); err == nil {
		data = abs
	}
	fmt.Fprintln(w)
	fmt.Fprintln(w, rule)
	fmt.Fprintln(w, "  ARTEX-CC web UI")
	fmt.Fprintln(w)
	fmt.Fprintf(w, "  Open:         %s\n", i.URL)
	switch {
	case i.SetupToken != "":
		fmt.Fprintf(w, "  First login:  %s/setup#token=%s\n", i.URL, i.SetupToken)
		fmt.Fprintf(w, "  Setup token:  %s  (one time, then choose a password)\n", i.SetupToken)
	case i.PasswordSet:
		fmt.Fprintln(w, "  Log in:       with the password chosen at first login")
		fmt.Fprintf(w, "  Forgot it:    delete %s and restart for a new setup token\n", filepath.Join(data, "auth.json"))
	case !i.AuthRequired:
		fmt.Fprintln(w, "  Log in:       not required on this loopback listener")
	default:
		fmt.Fprintln(w, "  Log in:       no password or setup token (login off, or server not started)")
	}
	fmt.Fprintf(w, "  MCP:          %s/mcp  (bearer in %s)\n", i.URL, filepath.Join(data, "mcp-config.json"))
	if i.ProxyAddr != "" {
		creds := ""
		stored, err := os.ReadFile(filepath.Join(i.DataDir, "proxy-auth")) //nolint:gosec // DataDir is the operator's --data directory
		env := os.Getenv("ARTEX_PROXY_AUTH")
		// The Docker entrypoint uses proxy-auth only while ARTEX_PROXY_AUTH is
		// unset, so a file left from an earlier start may be stale.
		switch {
		case err == nil && (env == "" || env == strings.TrimSpace(string(stored))):
			creds = fmt.Sprintf("  (credentials in %s)", filepath.Join(data, "proxy-auth"))
		case env != "":
			creds = "  (credentials from ARTEX_PROXY_AUTH)"
		}
		fmt.Fprintf(w, "  Proxy:        %s%s\n", i.ProxyAddr, creds)
	}
	switch i.Egress {
	case api.EgressScope:
		fmt.Fprintln(w, "  Egress:       scope (chat agents' commands reach only the proxy, DNS and in-scope addresses)")
	case api.EgressProxy:
		fmt.Fprintln(w, "  Egress:       proxy (chat agents' commands reach only the proxy and DNS)")
	case api.EgressOff:
		fmt.Fprintln(w, "  Egress:       off (chat agents' commands can connect anywhere)")
	}
	again := "artex-cc web-info --data " + data
	if i.InDocker {
		again = "docker compose exec artex " + again
	}
	fmt.Fprintf(w, "  Show again:   %s\n", again)
	fmt.Fprintln(w, rule)
	fmt.Fprintln(w)
}

// mcpConfigURL returns the /mcp URL serve last wrote to mcp-config.json.
func mcpConfigURL(dataDir string) string {
	var cfg struct {
		MCPServers map[string]struct {
			URL string `json:"url"`
		} `json:"mcpServers"`
	}
	data, err := os.ReadFile(filepath.Join(dataDir, "mcp-config.json")) //nolint:gosec // dataDir is the operator's --data directory
	if err != nil || json.Unmarshal(data, &cfg) != nil {
		return ""
	}
	for _, s := range cfg.MCPServers {
		return s.URL
	}
	return ""
}

func cmdWebInfo(args []string) {
	fs := flag.NewFlagSet("web-info", flag.ExitOnError)
	dataDir := fs.String("data", ".", "data directory of the running server")
	fs.Parse(args)

	listen := "localhost:9400"
	if u, err := url.Parse(mcpConfigURL(*dataDir)); err == nil && u.Port() != "" {
		listen = net.JoinHostPort("localhost", u.Port())
	} else if _, err := os.Stat(filepath.Join(*dataDir, ".artex.json")); err != nil {
		fmt.Fprintf(os.Stderr, "error: %s holds no engagement; pass --data with the directory serve uses\n", *dataDir)
		os.Exit(1)
	}
	passwordSet, token := api.LoginState(*dataDir)
	// Only inside the container does this process share serve's environment.
	egress := ""
	if inDocker() {
		egress, _ = api.ResolveEgress(os.Getenv)
	}
	printWebInfo(os.Stdout, webInfo{
		URL:          publicURL(listen),
		AuthRequired: true,
		PasswordSet:  passwordSet,
		SetupToken:   token,
		DataDir:      *dataDir,
		ProxyAddr:    os.Getenv("ARTEX_PUBLIC_PROXY"),
		InDocker:     inDocker(),
		Egress:       egress,
	})
}
