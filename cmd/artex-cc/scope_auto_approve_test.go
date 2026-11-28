package main

import (
	"strings"
	"testing"
)

func TestAgentScopeAutoApproveSetting(t *testing.T) {
	for _, tt := range []struct {
		name       string
		engagement bool
		env        string
		want       bool
		wantErr    bool
	}{
		{name: "default off"},
		{name: "engagement", engagement: true, want: true},
		{name: "env on", env: " true ", want: true},
		{name: "env off overrides engagement", engagement: true, env: "0"},
		{name: "env typo", env: "yes", wantErr: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, err := agentScopeAutoApprove(tt.engagement, tt.env)
			if tt.wantErr {
				if err == nil || !strings.Contains(err.Error(), "not a boolean") {
					t.Fatalf("err = %v, want a not a boolean error", err)
				}
				return
			}
			if err != nil || got != tt.want {
				t.Fatalf("= %v, %v, want %v", got, err, tt.want)
			}
		})
	}
}
