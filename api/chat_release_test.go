package api

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/SREsAreHumanToo/ARTEX-CC/identity"
)

func TestRunnerReleasesClaimsWhenClaudeExits(t *testing.T) {
	dataDir := t.TempDir()
	base, err := WriteMCPConfig(dataDir, "localhost:9400", "tok")
	if err != nil {
		t.Fatal(err)
	}
	signer, err := identity.NewSigner(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	store := newTestChatStore(t)
	r := NewRunner(writeFakeClaude(t, "exit 1\n"), base, dataDir, 2)
	r.SetIdentitySigner(signer)
	r.Bind(store, NewHub())
	var mu sync.Mutex
	var released []string
	r.SetClaimReleaser(func(_ context.Context, holder string) (int64, error) {
		mu.Lock()
		defer mu.Unlock()
		released = append(released, holder)
		return 1, nil
	})

	conv, err := store.Create(CreateConversationRequest{Title: "dies"})
	if err != nil {
		t.Fatal(err)
	}
	if err := r.Start(context.Background(), conv.ID, "", "", ""); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return !r.Running(conv.ID) })
	waitFor(t, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(released) == 1
	})
	mu.Lock()
	defer mu.Unlock()
	if released[0] != "id:chat/"+conv.ID {
		t.Errorf("released %q, want the conversation's identity holder", released[0])
	}
}

func TestRunnerKeepsClaudeOutOfTheDataDir(t *testing.T) {
	dataDir := t.TempDir()
	base, err := WriteMCPConfig(dataDir, "localhost:9400", "tok")
	if err != nil {
		t.Fatal(err)
	}
	signer, err := identity.NewSigner(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	out := t.TempDir()
	bin := writeFakeClaude(t, `id=$(basename "$PWD")
pwd > `+out+`/$id.cwd
while [ $# -gt 0 ]; do
  case "$1" in
    --settings) echo "$2" > `+out+`/$id.settings ;;
    --mcp-config) echo "$2" > `+out+`/$id.mcp ;;
  esac
  shift
done
`)
	store := newTestChatStore(t)
	r := NewRunner(bin, base, dataDir, 2)
	r.workRoot = t.TempDir()
	r.SetIdentitySigner(signer)
	r.Bind(store, NewHub())

	read := func(name string) string {
		t.Helper()
		b, err := os.ReadFile(filepath.Join(out, name))
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(string(b))
	}
	cwds := map[string]bool{}
	for range 2 {
		conv, err := store.Create(CreateConversationRequest{})
		if err != nil {
			t.Fatal(err)
		}
		if err := r.Start(context.Background(), conv.ID, "", "", ""); err != nil {
			t.Fatal(err)
		}
		waitFor(t, func() bool { return !r.Running(conv.ID) })

		cwd := read(conv.ID + ".cwd")
		if want := filepath.Join(r.workRoot, conv.ID); cwd != want {
			t.Errorf("cwd = %q, want %q", cwd, want)
		}
		if rel, err := filepath.Rel(dataDir, cwd); err == nil && !strings.HasPrefix(rel, "..") {
			t.Errorf("cwd %q is inside the data dir %q", cwd, dataDir)
		}
		if mcp := read(conv.ID + ".mcp"); strings.HasPrefix(mcp, cwd+string(filepath.Separator)) {
			t.Errorf("conversation MCP config %q is inside its workspace", mcp)
		}
		cwds[cwd] = true

		var settings struct {
			Permissions struct {
				Deny []string `json:"deny"`
			} `json:"permissions"`
		}
		if err := json.Unmarshal([]byte(read(conv.ID+".settings")), &settings); err != nil {
			t.Fatal(err)
		}
		pattern := "/" + filepath.ToSlash(dataDir) + "/**"
		for _, want := range []string{"Read(" + pattern + ")", "Edit(" + pattern + ")"} {
			if !slices.Contains(settings.Permissions.Deny, want) {
				t.Errorf("deny rules %v lack %q", settings.Permissions.Deny, want)
			}
		}
	}
	if len(cwds) != 2 {
		t.Errorf("conversations shared a workspace: %v", cwds)
	}
}

func TestDataDirDenySettingsCoversSymlinkTarget(t *testing.T) {
	real := t.TempDir()
	link := filepath.Join(t.TempDir(), "data")
	if err := os.Symlink(real, link); err != nil {
		t.Skip(err)
	}
	got, err := dataDirDenySettings(link)
	if err != nil {
		t.Fatal(err)
	}
	resolved, err := filepath.EvalSymlinks(real)
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{link, resolved} {
		if want := "Read(/" + filepath.ToSlash(d) + "/**)"; !strings.Contains(got, want) {
			t.Errorf("settings %s lack %s", got, want)
		}
	}
}
