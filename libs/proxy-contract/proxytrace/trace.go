// Package proxytrace defines how exec sessions correlate proxy refusals.
package proxytrace

import (
	"encoding/base64"
	"encoding/hex"
	"strings"
)

const (
	// Capability advertises support for command-scoped refusal retrieval.
	Capability = "refusal_tracking"
	// TokenSessions advertises command-scoped response credentials.
	TokenSessions = "response_tokens"
	// Username identifies command proxy credentials.
	Username = "q15-exec"
	// DestinationDenied means a destination deny rule matched the request.
	DestinationDenied = "destination_denied"
	tokenLength       = 32
)

// ValidToken reports whether the value is a 128-bit hexadecimal trace token.
func ValidToken(token string) bool {
	if len(token) != tokenLength {
		return false
	}
	var decoded [tokenLength / 2]byte
	_, err := hex.Decode(decoded[:], []byte(token))
	return err == nil
}

// FromAuthorization extracts a trace token from HTTP proxy credentials.
func FromAuthorization(header string) string {
	scheme, encoded, ok := strings.Cut(header, " ")
	length := base64.StdEncoding.EncodedLen(len(Username) + 1 + tokenLength)
	if !ok || !strings.EqualFold(scheme, "basic") || len(encoded) != length {
		return ""
	}
	data, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return ""
	}
	token, ok := strings.CutPrefix(string(data), Username+":")
	if !ok || !ValidToken(token) {
		return ""
	}
	return token
}
