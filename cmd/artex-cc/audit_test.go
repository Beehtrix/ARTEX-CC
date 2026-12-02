package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestOpenAuditDirPrecedence(t *testing.T) {
	data := t.TempDir()
	env := filepath.Join(t.TempDir(), "env-audit")
	flagDir := filepath.Join(t.TempDir(), "flag-audit")
	cases := []struct {
		name, flag, env, want string
	}{
		{"default", "", "", filepath.Join(data, "audit")},
		{"env", "", env, env},
		{"flag wins", flagDir, env, flagDir},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("ARTEX_AUDIT_DIR", tc.env)
			l, err := openAudit(tc.flag, data, 3)
			if err != nil {
				t.Fatal(err)
			}
			defer l.Close()
			if l.Dir() != tc.want {
				t.Errorf("dir %s, want %s", l.Dir(), tc.want)
			}
			for _, name := range []string{"target.jsonl", "agent.jsonl", "anthropic.jsonl"} {
				if _, err := os.Stat(filepath.Join(tc.want, name)); err != nil {
					t.Error(err)
				}
			}
		})
	}
}

func TestOpenAuditRejectsBadHeartbeat(t *testing.T) {
	t.Setenv("ARTEX_AUDIT_HEARTBEAT", "10ms")
	if _, err := openAudit(t.TempDir(), t.TempDir(), 0); err == nil {
		t.Error("a heartbeat under 1s was accepted")
	}
}

func TestOpenAuditRejectsBadRetention(t *testing.T) {
	t.Setenv("ARTEX_AUDIT_RETENTION_TARGET", "a week")
	if _, err := openAudit(t.TempDir(), t.TempDir(), 0); err == nil {
		t.Error("an unparsable retention was accepted")
	}
}
