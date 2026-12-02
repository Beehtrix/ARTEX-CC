package config

// AuditKeyFile is the name of the key for the audit log's keyed digests
// inside the data directory. It is separate from the other keys so audit
// digests do not correlate with claim labels or identity tokens.
const AuditKeyFile = "audit-hmac.key"

// AuditKey returns the key for the audit log's HMAC digests, creating it on
// the first call.
func AuditKey(dataDir string) ([]byte, error) {
	return loadOrCreateKey(dataDir, AuditKeyFile)
}
