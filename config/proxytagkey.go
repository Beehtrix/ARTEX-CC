package config

// ProxyTagKeyFile is the name of the key that MACs recording proxy
// attribution tags inside the data directory. It is separate from the other
// keys so a tag reveals nothing about identity tokens or audit digests.
const ProxyTagKeyFile = "proxy-tag.key"

// ProxyTagKey returns the key for proxy attribution tag MACs, creating it on
// the first call.
func ProxyTagKey(dataDir string) ([]byte, error) {
	return loadOrCreateKey(dataDir, ProxyTagKeyFile)
}
