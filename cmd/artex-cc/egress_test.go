package main

import (
	"context"
	"strings"
	"testing"

	"github.com/SREsAreHumanToo/ARTEX-CC/tools"
)

func TestSetupExecEgressRefusesWhatItCannotConfine(t *testing.T) {
	noScope := func(context.Context) ([]tools.ScopeRule, error) { return nil, nil }
	dropped := tools.ExecConfig{Drop: true, UID: 10001, GID: 10001}
	for _, tc := range []struct {
		mode  string
		pin   string
		ec    tools.ExecConfig
		proxy string
		want  string
	}{
		{"", "", tools.ExecConfig{}, "", ""},
		{"off", "bogus", tools.ExecConfig{}, "", ""},
		{"bogus", "", dropped, "127.0.0.1:8788", "must be off, proxy or scope"},
		{"scope", "bogus", dropped, "127.0.0.1:8788", "ARTEX_EXEC_EGRESS_PIN"},
		{"scope", "", tools.ExecConfig{}, "127.0.0.1:8788", "executor uids"},
		{"proxy", "", dropped, "", "--proxy"},
	} {
		t.Run(tc.mode+"/"+tc.pin, func(t *testing.T) {
			t.Setenv("ARTEX_EXEC_EGRESS", tc.mode)
			t.Setenv("ARTEX_EXEC_EGRESS_PIN", tc.pin)
			remove, err := setupExecEgress(context.Background(), tc.ec, tc.proxy, noScope, nil)
			if remove != nil {
				t.Fatal("expected no firewall")
			}
			if tc.want == "" {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want it to mention %q", err, tc.want)
			}
		})
	}
}

func TestSetupExecEgressWithoutSetpcap(t *testing.T) {
	noScope := func(context.Context) ([]tools.ScopeRule, error) { return nil, nil }
	dropped := tools.ExecConfig{Drop: true, UID: 10001, GID: 10001}
	orig := canLimitExecCaps
	canLimitExecCaps = func() bool { return false }
	t.Cleanup(func() { canLimitExecCaps = orig })

	t.Setenv("ARTEX_EXEC_EGRESS", "off")
	if remove, err := setupExecEgress(context.Background(), dropped, "127.0.0.1:8788", noScope, nil); remove != nil || err != nil {
		t.Fatalf("mode off without CAP_SETPCAP: %v", err)
	}
	for _, mode := range []string{"proxy", "scope"} {
		t.Setenv("ARTEX_EXEC_EGRESS", mode)
		remove, err := setupExecEgress(context.Background(), dropped, "127.0.0.1:8788", noScope, nil)
		if remove != nil || err == nil || !strings.Contains(err.Error(), "CAP_SETPCAP") {
			t.Errorf("%s without CAP_SETPCAP: err = %v", mode, err)
		}
	}
}
