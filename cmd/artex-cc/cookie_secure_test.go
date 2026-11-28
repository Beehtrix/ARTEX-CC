package main

import (
	"strconv"
	"strings"
	"testing"
)

func TestCookieSecureSetting(t *testing.T) {
	for _, tt := range []struct {
		env     string
		want    string
		wantErr bool
	}{
		{env: "", want: "unset"},
		{env: "  ", want: "unset"},
		{env: "true", want: "true"},
		{env: " 1 ", want: "true"},
		{env: "false", want: "false"},
		{env: "0", want: "false"},
		{env: "yes", wantErr: true},
	} {
		got, err := cookieSecure(tt.env)
		if tt.wantErr {
			if err == nil || !strings.Contains(err.Error(), "ARTEX_COOKIE_SECURE") {
				t.Errorf("%q: err = %v, want an ARTEX_COOKIE_SECURE error", tt.env, err)
			}
			continue
		}
		s := "unset"
		if got != nil {
			s = strconv.FormatBool(*got)
		}
		if err != nil || s != tt.want {
			t.Errorf("%q: = %s, %v, want %s", tt.env, s, err, tt.want)
		}
	}
}
