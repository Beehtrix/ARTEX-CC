package main

import (
	"flag"
	"fmt"
	"io"
	"net"
	"net/url"
	"strings"

	"github.com/SREsAreHumanToo/ARTEX-CC/config"
	"github.com/SREsAreHumanToo/ARTEX-CC/identity"
	"github.com/SREsAreHumanToo/ARTEX-CC/traffic"
)

func identityProxyTag(args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("identity proxy-tag", flag.ContinueOnError)
	dataDir := fs.String("data", ".", "data directory holding proxy-tag.key")
	proxy := fs.String("proxy", "127.0.0.1:8788", "host:port clients reach the recording proxy at")
	fs.Usage = func() {
		fmt.Fprintln(stderr, "usage: artex-cc identity proxy-tag [flags] LABEL")
		fmt.Fprintln(stderr, "")
		fmt.Fprintln(stderr, "Prints a proxy URL whose credentials tag the client's traffic with LABEL.")
		fmt.Fprintln(stderr, "The tag is a claimed label: the client can strip, change or replay it.")
		fs.PrintDefaults()
	}
	if code, ok := parseFlags(fs, args, stderr); !ok {
		return code
	}
	if fs.NArg() != 1 {
		fs.Usage()
		return 2
	}
	label := fs.Arg(0)
	if err := identity.ValidateName(label); err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	if identity.Reserved(label) || strings.HasPrefix(label, "artex/") {
		fmt.Fprintf(stderr, "label %q uses a prefix reserved for built-in clients (chat/, eval/, artex/)\n", label)
		return 1
	}
	host, port, err := net.SplitHostPort(*proxy)
	if err != nil {
		fmt.Fprintf(stderr, "--proxy %q: %v\n", *proxy, err)
		return 1
	}
	if err := requireDataDir(*dataDir); err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	key, err := config.ProxyTagKey(*dataDir)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	mac, err := traffic.MintProxyTag(key, label)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	if ip := net.ParseIP(host); host != "localhost" && (ip == nil || !ip.IsLoopback()) {
		_, pass, ok := strings.Cut(getenv("ARTEX_PROXY_AUTH"), ":")
		if !ok || pass == "" {
			fmt.Fprintln(stderr, "a proxy beyond loopback also needs the ARTEX_PROXY_AUTH password: set ARTEX_PROXY_AUTH=user:password")
			return 1
		}
		mac += "." + pass
	}
	u := url.URL{Scheme: "http", User: url.UserPassword(label, mac), Host: net.JoinHostPort(host, port)}
	fmt.Fprintln(stdout, u.String())
	return 0
}
