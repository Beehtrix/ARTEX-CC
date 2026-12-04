package main

import (
	"bytes"
	"net/url"
	"strings"
	"testing"

	"github.com/SREsAreHumanToo/ARTEX-CC/config"
	"github.com/SREsAreHumanToo/ARTEX-CC/traffic"
)

func runProxyTag(env map[string]string, args ...string) (stdout, stderr string, code int) {
	var out, errOut bytes.Buffer
	code = identityProxyTag(args, func(k string) string { return env[k] }, &out, &errOut)
	return out.String(), errOut.String(), code
}

func TestIdentityProxyTag(t *testing.T) {
	dir := t.TempDir()
	out, errOut, code := runProxyTag(nil, "--data", dir, "--proxy", "127.0.0.1:9000", "ops/alice")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	key, err := config.ProxyTagKey(dir)
	if err != nil {
		t.Fatal(err)
	}
	mac, _ := traffic.MintProxyTag(key, "ops/alice")
	u, err := url.Parse(strings.TrimSpace(out))
	if err != nil {
		t.Fatal(err)
	}
	if pass, _ := u.User.Password(); u.Host != "127.0.0.1:9000" || u.User.Username() != "ops/alice" || pass != mac {
		t.Errorf("URL %q, want ops/alice:%s@127.0.0.1:9000", out, mac)
	}

	out, errOut, code = runProxyTag(map[string]string{"ARTEX_PROXY_AUTH": "artex:s3cret"}, "--data", dir, "--proxy", "proxy.example:8788", "ops/alice")
	u, _ = url.Parse(strings.TrimSpace(out))
	if pass, _ := u.User.Password(); code != 0 || pass != mac+".s3cret" {
		t.Errorf("remote proxy: exit %d, URL %q (%s), want the password after the MAC", code, out, errOut)
	}

	for _, tc := range []struct {
		env  map[string]string
		args []string
	}{
		{nil, []string{"--data", dir, "chat/1"}},
		{nil, []string{"--data", dir, "artex/exec"}},
		{nil, []string{"--data", dir, "Not Valid"}},
		{nil, []string{"--data", dir}},
		{nil, []string{"--data", dir, "--proxy", "proxy.example:8788", "ops/bob"}},
	} {
		if _, _, code := runProxyTag(tc.env, tc.args...); code == 0 {
			t.Errorf("%v: exit 0, want a refusal", tc.args)
		}
	}
}

func TestProxyRequireTag(t *testing.T) {
	for env, want := range map[string]bool{"": false, "1": true, " true ": true, "0": false} {
		if got, err := proxyRequireTag(env); err != nil || got != want {
			t.Errorf("proxyRequireTag(%q) = %v, %v; want %v", env, got, err, want)
		}
	}
	if _, err := proxyRequireTag("yes"); err == nil {
		t.Error("typo accepted")
	}
}

func TestAgentProxyEnv(t *testing.T) {
	for env, want := range map[string]bool{"": true, "1": true, "0": false, "false": false} {
		if got, err := boolEnv("ARTEX_AGENT_PROXY", env, true); err != nil || got != want {
			t.Errorf("ARTEX_AGENT_PROXY=%q = %v, %v; want %v", env, got, err, want)
		}
	}
	if _, err := boolEnv("ARTEX_AGENT_PROXY", "off", true); err == nil {
		t.Error("typo accepted")
	}
}
