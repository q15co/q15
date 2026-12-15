package proxy

import (
	"bytes"
	"encoding/base64"
	"net/http"
	"net/url"
	"strings"

	"github.com/q15co/q15/systems/proxy/internal/secret"
)

const (
	withheldCredential = "[credential withheld]"
	returnedCredential = "[managed temporary credential]"
)

func tokenField(name string) bool {
	switch strings.ToLower(name) {
	case "jwt",
		"token",
		"access_token",
		"access-token",
		"accesstoken",
		"id_token",
		"id-token",
		"idtoken":
		return true
	}
	return false
}

func credentialField(name string) bool {
	if tokenField(name) {
		return true
	}
	name = strings.ToLower(name)
	switch name {
	case "authorization",
		"cookie",
		"set-cookie",
		"password",
		"passwd",
		"secret",
		"key",
		"apikey",
		"privatekey",
		"clientsecret",
		"refreshtoken",
		"signature",
		"sig",
		"session",
		"sessionid":
		return true
	}
	if i := strings.LastIndexAny(name, "-_"); i >= 0 {
		switch name[i+1:] {
		case "token", "secret", "key", "password", "signature", "authorization", "session", "auth":
			return true
		}
	}
	return false
}

type credentialGuard struct {
	known [][]byte
	alias string
}

func reviewSecrets(values map[string]string, rules []compiledRule) [][]byte {
	seen := make(map[string]bool)
	var known [][]byte
	add := func(v string) {
		if v == "" || seen[v] {
			return
		}
		seen[v] = true
		known = append(known, []byte(v))
	}
	for _, v := range values {
		v = strings.TrimSpace(v)
		add(v)
		if len(v) >= 6 {
			add(base64.RawStdEncoding.EncodeToString([]byte(v)))
			add(base64.RawURLEncoding.EncodeToString([]byte(v)))
		}
	}
	for _, r := range rules {
		add(r.basicSecret)
		add(strings.TrimPrefix(r.setBasicAuthHeader, "Basic "))
		for name, h := range r.setHeader {
			for _, secret := range h.secrets {
				add(secret)
			}
			if credentialHeader(name) {
				add(h.value)
				if name == "Authorization" {
					_, token, _ := strings.Cut(h.value, " ")
					add(token)
				}
			}
		}
		for _, repl := range r.replacePlaceholder {
			add(repl.placeholder)
			add(repl.secretValue)
		}
	}
	return known
}

func (g credentialGuard) containsKnown(data []byte) bool {
	for _, known := range g.known {
		if bytes.Contains(data, known) {
			return true
		}
	}
	return false
}

func (g credentialGuard) sensitive(data []byte) bool {
	for depth := 0; ; depth++ {
		if g.containsKnown(data) {
			return true
		}
		// Larger bodies get format checks on the three preview windows
		// with extra context on both sides. Exact matches still cover all bytes.
		if containsCredential(data) || len(data) <= maxReviewTextBytes && secret.Contains(data) {
			return true
		}
		if depth == maxDecodeLayers {
			return false
		}
		if hasPercentEscape(data) {
			data, _ = unescapeValue(data, false)
			continue
		}
		// Also handle a Base64 string in a JSON or header value. Whole-body
		// wrappers have already been decoded by the body scanner.
		if len(data) < 16 || len(data) > 64<<10 {
			return false
		}
		decoded, ok := decodeDecisionBase64(data)
		if !ok {
			return false
		}
		data = decoded
	}
}

func (g credentialGuard) reviewCookies(input *ReviewInput) {
	lines := input.Headers.Values("Cookie")
	input.Headers.Del("Cookie")
	input.Partial = append(input.Partial, "cookies_withheld")
	for _, line := range lines {
		// Chromium replays values such as unescaped JSON that http.ParseCookie rejects.
		// Inspect each pair without rewriting the original header.
		for pair := range strings.SplitSeq(line, ";") {
			name, value, ok := strings.Cut(strings.TrimSpace(pair), "=")
			if !ok || name == "" {
				input.Omissions = append(input.Omissions, "invalid_cookie")
				return
			}
			if g.sensitive([]byte(name)) || g.sensitive([]byte(value)) ||
				secret.Assignment(name, value) {
				input.localCredential = true
				return
			}
		}
	}
}

func (g credentialGuard) metadata(input ReviewInput) bool {
	for _, value := range []string{input.Host, input.Path, input.ContentType} {
		if g.sensitive([]byte(value)) {
			return true
		}
	}
	for _, fields := range []map[string][]string{input.Query, input.Headers} {
		for name, values := range fields {
			if g.sensitive([]byte(name)) {
				return true
			}
			for _, v := range values {
				if v == managedCredential {
					continue
				}
				if credentialField(name) || g.sensitive([]byte(v)) || secret.Assignment(name, v) {
					return true
				}
			}
		}
	}
	return false
}

func (g credentialGuard) form(body []byte) bool {
	for pair := range bytes.SplitSeq(body, []byte("&")) {
		key, raw, _ := bytes.Cut(pair, []byte("="))
		name, err := url.QueryUnescape(string(key))
		if err != nil || credentialField(name) {
			return true
		}
		value, err := url.QueryUnescape(string(raw))
		if err != nil || g.sensitive([]byte(value)) || secret.Assignment(name, value) {
			return true
		}
	}
	return false
}

func jsonKey(body []byte, end int64) bool {
	tail := bytes.TrimLeft(body[end:], " \n\t\r")
	return len(tail) != 0 && tail[0] == ':'
}

func (e *bodyEvidence) credential(value string) []byte {
	if e.guard.alias != "" && value == e.guard.alias {
		e.input.ReturnedTokens++
		return []byte(returnedCredential)
	}
	e.input.localCredential = true
	return []byte(withheldCredential)
}

// The approval UI receives the same redacted evidence as the reviewer. The
// original request remains owned by the waiting HTTP handler.
func (in ReviewInput) previewHeaders() []string {
	headers := http.Header(in.Headers).Clone()
	if headers == nil {
		headers = make(http.Header)
	}
	if in.ContentType != "" {
		headers.Set("Content-Type", in.ContentType)
	}
	lines := make([]string, 0, len(headers))
	for name, values := range headers {
		for _, value := range values {
			lines = append(lines, name+": "+value)
		}
	}
	return lines
}
