package audit

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
)

const EventToolCall = "artex.tool_call"

// HMAC is the 128-bit keyed HMAC-SHA256 hex digest the audit streams carry in
// place of values they must not hold in clear, such as tool arguments.
func HMAC(key, data []byte) string {
	m := hmac.New(sha256.New, key)
	m.Write(data)
	return hex.EncodeToString(m.Sum(nil)[:16])
}
