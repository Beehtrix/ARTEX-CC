package audit

import "testing"

func TestRegisteredDomain(t *testing.T) {
	for host, want := range map[string]string{
		"App.Example.co.uk.": "example.co.uk",
		"api.example.test":   "example.test",
		"example.com":        "example.com",
		"10.0.0.1":           "",
		"::1":                "",
		"localhost":          "",
		"":                   "",
	} {
		if got := RegisteredDomain(host); got != want {
			t.Errorf("RegisteredDomain(%q) = %q, want %q", host, got, want)
		}
	}
}
