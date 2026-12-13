package policy

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// ResponseToken identifies a JWT issued by a managed HTTPS endpoint.
type ResponseToken struct {
	Method string     `yaml:"method"`
	Path   string     `yaml:"path"`
	Port   uint16     `yaml:"port,omitempty"`
	Field  string     `yaml:"field"`
	Claims []string   `yaml:"claims,omitempty"`
	Use    []TokenUse `yaml:"use"`
}

// TokenUse binds a temporary credential to one protocol position on the same origin.
type TokenUse struct {
	Method string `yaml:"method"`
	Path   string `yaml:"path"`
	Bearer bool   `yaml:"bearer,omitempty"`
	Field  string `yaml:"field,omitempty"`
	Part   string `yaml:"part,omitempty"`
}

var (
	tokenSegment   = regexp.MustCompile(`^[a-zA-Z0-9._~-]+$`)
	tokenName      = regexp.MustCompile(`^[a-zA-Z0-9_-]+$`)
	tokenFieldPath = regexp.MustCompile(`^[a-zA-Z0-9_-]+(\.[a-zA-Z0-9_-]+)*$`)
)

func validEndpoint(method, path string) bool {
	switch method {
	case "GET", "POST", "PUT", "PATCH", "DELETE":
	default:
		return false
	}
	rest, ok := strings.CutPrefix(path, "/")
	if !ok {
		return false
	}
	for seg := range strings.SplitSeq(rest, "/") {
		if seg == "." || seg == ".." || (seg != "*" && !tokenSegment.MatchString(seg)) {
			return false
		}
	}
	return true
}

// HTTPSPort defaults to the standard HTTPS port.
func (t ResponseToken) HTTPSPort() uint16 {
	if t.Port == 0 {
		return 443
	}
	return t.Port
}

// MatchesTokenPath accepts literal routes with exactly one segment per wildcard.
func MatchesTokenPath(pattern, path string) bool {
	for {
		a, moreA, hasA := strings.Cut(pattern, "/")
		b, moreB, hasB := strings.Cut(path, "/")
		if hasA != hasB || b == "." || b == ".." {
			return false
		}
		if a == "*" {
			if !tokenSegment.MatchString(b) {
				return false
			}
		} else if a != b {
			return false
		}
		if !hasA {
			return true
		}
		pattern, path = moreA, moreB
	}
}

func validateTokenRule(rule ProxyRule, tunnels []TunnelRule) error {
	if len(rule.ResponseTokens) == 0 {
		return nil
	}
	port := rule.ResponseTokens[0].HTTPSPort()
	for _, host := range rule.MatchHosts {
		canonical, err := CanonicalDestinationHost(host)
		if err != nil || canonical != host {
			return errors.New("expected a canonical host without a port")
		}
		for _, t := range tunnels {
			if t.Host == host && t.Port == port {
				return errors.New("cannot protect a tunneled origin")
			}
		}
	}
	inside := func(path string) bool {
		for _, prefix := range rule.MatchPathPrefixes {
			if strings.HasPrefix(path, prefix) {
				return true
			}
		}
		return len(rule.MatchPathPrefixes) == 0
	}
	for i, token := range rule.ResponseTokens {
		if err := token.Validate(); err != nil {
			return fmt.Errorf("[%d]: %w", i, err)
		}
		if !inside(token.Path) || token.HTTPSPort() != port {
			return errors.New("issuers must share one port and match the parent rule")
		}
		for _, use := range token.Use {
			if !inside(use.Path) {
				return errors.New("token use must match the parent rule")
			}
		}
	}
	return nil
}

// Validate requires explicit issuance and redemption routes. Only non-identity
// claims selected by policy may be exposed to a client.
func (t ResponseToken) Validate() error {
	if !validEndpoint(t.Method, t.Path) || !tokenFieldPath.MatchString(t.Field) || len(t.Use) == 0 {
		return errors.New("expected method, absolute path, JSON field and at least one use")
	}
	for _, name := range t.Claims {
		switch name {
		case "exp", "iss", "aud", "sub", "iat", "jti", "nbf":
			return fmt.Errorf("reserved claim %q", name)
		}
		if !tokenName.MatchString(name) {
			return errors.New("invalid claim name")
		}
	}
	for i, u := range t.Use {
		if !validEndpoint(u.Method, u.Path) || u.Bearer == (u.Field != "") ||
			(u.Field != "" && !tokenFieldPath.MatchString(u.Field)) ||
			(u.Part != "" && (u.Bearer || !tokenName.MatchString(u.Part))) {
			return fmt.Errorf(
				"use[%d] requires method, absolute path and either bearer or a JSON field",
				i,
			)
		}
	}
	return nil
}
