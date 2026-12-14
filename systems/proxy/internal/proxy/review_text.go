package proxy

import (
	"bytes"
	"encoding/base64"
	"regexp"
	"strings"
)

var (
	privateKeyBlock = regexp.MustCompile(`-----BEGIN [A-Z ]*PRIVATE KEY(?: BLOCK)?-----`)
	compactParts    = regexp.MustCompile(`ey[\w+/-]{10,}\.ey[\w+/-]{10,}\.`)
	jwtLabel        = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9]{1,15}_`)
	urlPassword     = regexp.MustCompile(`(?i)\b[a-z][a-z0-9+.-]*://[^/\s]+:[^/\s]+@`)
	bearerAuth      = regexp.MustCompile(`(?i)\bbearer\s+[A-Za-z0-9._~+/-]+`)
	basicAuth       = regexp.MustCompile(`(?i)\bbasic\s+([A-Za-z0-9+/]+)`)
	assignment      = regexp.MustCompile(`\b([A-Za-z0-9_-]+)["']?\s*[:=]\s*`)
	redactedAuth    = regexp.MustCompile(
		`(?i)^(?:\+|\s)*(?:(?:bearer|basic)[+\s]+)?\[redacted\][ \t]*(?:\r?\n|$)`,
	)
)

// Inspect the start of the JOSE header even if the remaining token is malformed.
// Only an exact, authorized local placeholder can qualify for reuse.
func containsCompactToken(text []byte) bool {
	if bytes.Contains(text, []byte(".ey")) && compactParts.Match(text) {
		return true
	}
	for {
		before, rest, ok := bytes.Cut(text, []byte("."))
		if !ok {
			return false
		}
		text = rest
		start := len(before)
		for start > 0 && isBase64Byte(before[start-1]) && before[start-1] != '/' && before[start-1] != '+' {
			start--
		}
		header := before[start:]
		if len(header) < 6 {
			continue
		}
		if compactHeader(header) {
			return true
		}
		if label := jwtLabel.Find(header); label != nil && compactHeader(header[len(label):]) {
			return true
		}
	}
}

func compactHeader(header []byte) bool {
	const encodedPrefix = 64
	var prefix [encodedPrefix / 4 * 3]byte
	n, _ := base64.RawURLEncoding.Decode(prefix[:], header[:min(len(header), encodedPrefix)])
	object, ok := bytes.CutPrefix(bytes.TrimSpace(prefix[:n]), []byte("{"))
	return ok && bytes.HasPrefix(bytes.TrimSpace(object), []byte{'"'})
}

func containsBasicAuth(text []byte) bool {
	for {
		match := basicAuth.FindSubmatchIndex(text)
		if match == nil {
			return false
		}
		encoded := text[match[2]:match[3]]
		if len(encoded) > maxTokenSize {
			return true
		}
		decoded, _ := base64.RawStdEncoding.DecodeString(string(encoded))
		if bytes.IndexByte(decoded, ':') >= 0 {
			return true
		}
		text = text[match[1]:]
	}
}

// Pasted logs can contain key=value pairs or fragments of a JSON document.
// Apply the same field policy used for parsed headers, forms and JSON.
func containsCredentialAssignment(text []byte) bool {
	for {
		match := assignment.FindSubmatchIndex(text)
		if match == nil {
			return false
		}
		name := string(text[match[2]:match[3]])
		text = text[match[1]:]
		if !credentialField(name) || len(text) == 0 {
			continue
		}
		if bytes.HasPrefix(text, []byte(`""`)) || bytes.HasPrefix(text, []byte("''")) {
			continue
		}
		if bytes.HasPrefix(text, []byte(`"`+returnedCredential+`"`)) {
			continue
		}
		if strings.EqualFold(name, "Authorization") && redactedAuth.Match(text) {
			continue
		}
		return true
	}
}

func containsCredential(text []byte) bool {
	return bytes.Contains(text, []byte("__Q15_PROXY_ENV_")) ||
		containsCompactToken(text) ||
		(bytes.ContainsAny(text, ":=") && containsCredentialAssignment(text)) ||
		(bytes.Contains(text, []byte("-----BEGIN")) && privateKeyBlock.Match(text)) ||
		(bytes.Contains(text, []byte("://")) && urlPassword.Match(text)) ||
		bearerAuth.Match(text) || containsBasicAuth(text)
}
