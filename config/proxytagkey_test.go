package config

import (
	"bytes"
	"testing"
)

func TestProxyTagKeyPersistedAndSeparate(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	key, err := ProxyTagKey(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(key) != 32 {
		t.Fatalf("key length %d, want 32", len(key))
	}
	again, err := ProxyTagKey(dir)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(key, again) {
		t.Error("key changed across loads")
	}
	audit, err := AuditKey(dir)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(key, audit) {
		t.Error("proxy tag key equals audit key")
	}
}
