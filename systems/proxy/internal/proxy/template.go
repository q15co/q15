package proxy

import (
	"fmt"
	"regexp"
	"strings"
)

var secretTemplateRE = regexp.MustCompile(`\{\{\s*secret\.([a-z0-9_-]+)\s*\}\}`)

type compiledHeader struct {
	aliases []string
	value   string
	secrets []string
}

func compileHeader(raw string, secretValues map[string]string) (compiledHeader, error) {
	matches := secretTemplateRE.FindAllStringSubmatchIndex(raw, -1)
	if len(matches) == 0 {
		return compiledHeader{value: raw}, nil
	}

	var value strings.Builder
	var secrets, aliases []string
	start := 0
	for _, match := range matches {
		alias := raw[match[2]:match[3]]
		secret := strings.TrimSpace(secretValues[alias])
		if secret == "" {
			return compiledHeader{}, fmt.Errorf("missing secret value for alias %q", alias)
		}
		value.WriteString(raw[start:match[0]])
		value.WriteString(secret)
		aliases = append(aliases, alias)
		secrets = append(secrets, secret)
		start = match[1]
	}
	value.WriteString(raw[start:])
	return compiledHeader{value: value.String(), secrets: secrets, aliases: aliases}, nil
}
