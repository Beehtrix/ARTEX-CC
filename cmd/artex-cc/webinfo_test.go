package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPrintWebInfo(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "proxy-auth"), []byte("artex:x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	printWebInfo(&buf, webInfo{URL: "http://localhost:9400", AuthRequired: true, SetupToken: "abc123", DataDir: dir, ProxyAddr: "localhost:8788", InDocker: true})
	out := buf.String()
	for _, want := range []string{
		"Open:         http://localhost:9400\n",
		"http://localhost:9400/setup#token=abc123",
		"Setup token:  abc123",
		"http://localhost:9400/mcp",
		filepath.Join(dir, "mcp-config.json"),
		"Proxy:        localhost:8788  (credentials in " + filepath.Join(dir, "proxy-auth") + ")",
		"docker compose exec artex artex-cc web-info --data " + dir,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}

	buf.Reset()
	printWebInfo(&buf, webInfo{URL: "http://localhost:9400", AuthRequired: true, PasswordSet: true, DataDir: dir})
	out = buf.String()
	if strings.Contains(out, "Setup token") || !strings.Contains(out, "password chosen at first login") || !strings.Contains(out, filepath.Join(dir, "auth.json")) {
		t.Errorf("password set:\n%s", out)
	}
	if strings.Contains(out, "Proxy:") || strings.Contains(out, "docker compose") {
		t.Errorf("unexpected proxy or docker hint:\n%s", out)
	}
}

func TestPublicURL(t *testing.T) {
	t.Setenv("ARTEX_PUBLIC_URL", "")
	if got := publicURL(":9400"); got != "http://localhost:9400" {
		t.Errorf("publicURL(:9400) = %q", got)
	}
	t.Setenv("ARTEX_PUBLIC_URL", "http://localhost:19400/")
	if got := publicURL(":9400"); got != "http://localhost:19400" {
		t.Errorf("publicURL with override = %q", got)
	}
}
