// Package secret recognizes credential formats in outbound review evidence.
package secret

import (
	"bytes"
	"math/bits"
	"regexp"
	"strings"
)

// Pasted config and commands may use Go, shell, XML or JSON syntax.
const (
	fieldHint   = `(?:[a-z]Key|(?i:token|secret(?:string)?|credentials?|creds|api[._-]?key|password|passwd|passphrase|access[._-]?(?:id|key)|client[._-]?id))`
	fieldSuffix = `(?:[._-][\w-]{1,20}|[0-9]{1,3})?\b(?:[ \t]+string)?["']?[ \t]*`
	operator    = `(?:[:.?]{0,3}=>?|:|>|,|\|\|)[\s\x60"']*`
	opaqueValue = `([a-zA-Z0-9_+./~:|=-]{10,})`
	serviceHint = `(?i)\b(?:artifactory|cloudflare|sourcegraph|sonar[_.-]login)\b`
)

var (
	fieldName      = regexp.MustCompile(fieldHint + fieldSuffix + "$")
	serviceName    = regexp.MustCompile(serviceHint + "$")
	assignment     = regexp.MustCompile(fieldHint + fieldSuffix + operator + opaqueValue)
	serviceSetting = regexp.MustCompile(
		serviceHint + `["']?\s*[:=,?]+[\s"']*([a-z0-9_-]{32,})`,
	)
	curlUser = regexp.MustCompile(
		`(?:^|\s)(?:-u|--user)[ =]+["']?(?:[^:\s'"]*["']?:["']?[^\s'"/$<\[]{7,}|[^:\s'"$<]{8,}:["'\s])`,
	)
	webhook   = regexp.MustCompile(`/webhooks?\w*/[a-zA-Z0-9_@./-]{28,}`)
	slackPath = regexp.MustCompile(`^\w+/[a-zA-Z0-9_@./-]{28,}`)
	pairedKey = regexp.MustCompile(
		`\b(?:[0-9]{7,16}:[\w-]{30,}|[0-9]{12,18}\|[\w-]{20,}|[a-f0-9]{8}:[a-f0-9]{8})\b`,
	)
)

// Assignment checks a decoded field without reconstructing the wire syntax.
func Assignment(name, value string) bool {
	if len(name) < 4 || len(value) < 10 {
		return false
	}
	return (fieldName.MatchString(name) || len(value) >= 32 && serviceName.MatchString(name)) &&
		varied([]byte(value))
}

// Contains checks for self-identifying keys and credentials in pasted config.
// An opaque ID on its own is insufficient evidence.
func Contains(text []byte) bool {
	if len(text) < 10 {
		return false
	}
	if bytes.Contains(text, []byte("curl")) && curlUser.Match(text) {
		return true
	}
	if bytes.Contains(text, []byte("hook")) && (webhook.Match(text) || containsSlackWebhook(text)) {
		return true
	}
	var run, longest int
	for rest := text; len(rest) > 0; {
		end := 0
		for end < len(rest) && tokenByte(rest[end]) {
			end++
		}
		if end >= 4 && providerKey(rest, end) {
			return true
		}
		// Track possible values while scanning. Most JSON fields and prose
		// never reach the minimum length for a credential assignment.
		run += end
		if end < len(rest) && strings.IndexByte("+/:|=", rest[end]) >= 0 {
			run++
		} else {
			longest = max(longest, run)
			run = 0
		}
		rest = rest[min(len(rest), end+1):]
	}
	if max(longest, run) < 10 || !bytes.ContainsAny(text, "=:>,|") {
		return false
	}
	return hasAssignment(text, assignment) || hasAssignment(text, serviceSetting) ||
		bytes.ContainsAny(text, ":|") && pairedKey.Match(text)
}

// Scan pasted text for an entire host followed by a credential-bearing path.
func containsSlackWebhook(text []byte) bool {
	for {
		before, path, found := bytes.Cut(text, []byte("hooks.slack.com/"))
		if !found {
			return false
		}
		if (len(before) == 0 || !tokenByte(before[len(before)-1])) && slackPath.Match(path) {
			return true
		}
		text = path
	}
}

func tokenByte(b byte) bool {
	return '0' <= b && b <= '9' || 'A' <= b && b <= 'Z' || 'a' <= b && b <= 'z' ||
		b == '_' || b == '-' || b == '.' || b == '~'
}

func hasAssignment(text []byte, pattern *regexp.Regexp) bool {
	for len(text) > 0 {
		m := pattern.FindSubmatchIndex(text)
		if m == nil {
			return false
		}
		if varied(text[m[2]:m[3]]) {
			return true
		}
		text = text[m[1]:]
	}
	return false
}

// A bounded character set check discards repeated placeholders and ordinary words.
func varied(value []byte) bool {
	var upper, lower, digit bool
	var seen [2]uint64
	for _, c := range value[:min(len(value), 64)] {
		if c >= 128 {
			return false
		}
		seen[c>>6] |= 1 << (c & 63)
		switch {
		case c >= 'A' && c <= 'Z':
			upper = true
		case c >= 'a' && c <= 'z':
			lower = true
		case c >= '0' && c <= '9':
			digit = true
		}
	}
	return (digit || upper && lower && len(value) >= 16 || len(value) >= 24) &&
		bits.OnesCount64(seen[0])+bits.OnesCount64(seen[1]) >= 6
}
