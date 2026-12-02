package config

import (
	"bytes"
	"testing"
)

func TestAuditKeyPersistedAndSeparate(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	key, err := AuditKey(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(key) != 32 {
		t.Fatalf("key length %d, want 32", len(key))
	}
	again, err := AuditKey(dir)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(key, again) {
		t.Error("key changed across loads")
	}
	label, err := OwnerLabelKey(dir)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(key, label) {
		t.Error("audit key equals owner label key")
	}
}
