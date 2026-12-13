package proxy

import (
	"bytes"
	"crypto/sha256"
	"io"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/q15co/q15/libs/proxy-contract/policy"
)

// A pending request retains only the local alias. Redemption happens after
// review, including any time spent waiting for a human decision.
type tokenExchange struct {
	session *tokenSession
	binding tokenBinding
	alias   string
	bearer  bool
	slot    tokenSlot
}

func (s *Server) tokenExchange(
	req *http.Request,
	target destination,
	trace string,
	body []byte,
	rules []compiledRule,
) (*tokenExchange, bool) {
	prefix := []byte(aliasPrefix)
	if strings.Contains(req.URL.RawQuery, aliasPrefix) ||
		strings.Contains(req.URL.Path, aliasPrefix) {
		return nil, false
	}
	for name, values := range req.Header {
		for _, value := range values {
			if strings.Contains(name, aliasPrefix) ||
				strings.Contains(value, aliasPrefix) &&
					(name != "Authorization" || len(values) != 1) {
				return nil, false
			}
		}
	}
	auth := req.Header.Get("Authorization")
	bearer := strings.Contains(auth, aliasPrefix)
	inBody := bytes.Contains(body, prefix)
	if bearer &&
		(inBody || reviewDropsHeader("Authorization", connectionOptions(req.Header)) || !strings.HasPrefix(auth, "Bearer "+aliasPrefix)) {
		return nil, false
	}
	var issuer *policy.ResponseToken
	var owner *compiledRule
	for i := range rules {
		rule := &rules[i]
		for j := range rule.responseTokens {
			source := &rule.responseTokens[j]
			if req.URL.Scheme != "https" || source.HTTPSPort() != target.port {
				return nil, false
			}
			if source.Method != req.Method || !policy.MatchesTokenPath(source.Path, req.URL.Path) {
				continue
			}
			if issuer != nil {
				return nil, false
			}
			issuer, owner = source, rule
		}
	}
	if issuer == nil && !bearer && !inBody {
		return nil, true
	}
	if req.URL.Scheme != "https" || req.URL.EscapedPath() != req.URL.Path || len(req.Trailer) > 0 ||
		req.Header.Get("Range") != "" {
		return nil, false
	}
	x := &tokenExchange{
		session: s.tokens.session(trace),
		binding: tokenBinding{origin: target, issuer: issuer},
		bearer:  bearer,
	}
	if x.session == nil {
		return nil, false
	}
	if bearer || inBody {
		rule, ok := x.bindUse(req, body, rules)
		if !ok || owner != nil && owner != rule {
			return nil, false
		}
		owner = rule
	}
	// No overlapping mutations may redirect a credential or change the
	// identity of the rule that authenticated this exchange.
	for i := range rules {
		rule := &rules[i]
		if rule != owner &&
			(rule.setBasicAuthHeader != "" || len(rule.setHeader) > 0 || len(rule.replacePlaceholder) > 0) {
			return nil, false
		}
		for _, repl := range rule.replacePlaceholder {
			if repl.inQuery || repl.inPath {
				return nil, false
			}
		}
	}
	if !x.bearer {
		identity, ok := owner.managedIdentity(req)
		if !ok || x.alias != "" && identity != x.binding.identity {
			return nil, false
		}
		x.binding.identity = identity
	}
	return x, true
}

func (x *tokenExchange) bindUse(
	req *http.Request,
	body []byte,
	rules []compiledRule,
) (*compiledRule, bool) {
	for i := range rules {
		rule := &rules[i]
		for j := range rule.responseTokens {
			source := &rule.responseTokens[j]
			for _, use := range source.Use {
				if use.Method != req.Method || !policy.MatchesTokenPath(use.Path, req.URL.Path) ||
					use.Bearer != x.bearer {
					continue
				}
				if x.bearer {
					x.alias = strings.TrimPrefix(req.Header.Get("Authorization"), "Bearer ")
				} else {
					slot, ok := requestTokenSlot(body, req.Header, use)
					if !ok || !strings.HasPrefix(slot.value, aliasPrefix) {
						continue
					}
					if bytes.Count(body, []byte(aliasPrefix)) != 1 || string(body[slot.start+1:slot.end-1]) != slot.value {
						return nil, false
					}
					x.slot, x.alias = slot, slot.value
				}
				entry, ok := x.session.lookup(x.alias)
				if !ok || entry.origin != x.binding.origin {
					return nil, false
				}
				if entry.issuer != source {
					continue
				}
				x.binding.identity = entry.identity
				return rule, true
			}
		}
	}
	return nil, false
}

func (r compiledRule) managedIdentity(req *http.Request) ([32]byte, bool) {
	hash := sha256.New()
	bound := false
	add := func(name, value string) {
		bound = true
		_, _ = io.WriteString(hash, name+"\x00"+value+"\x00")
	}
	options := connectionOptions(req.Header)
	if r.setBasicAuthHeader != "" {
		add("Authorization", r.setBasicAuthHeader)
	}
	for _, name := range slices.Sorted(maps.Keys(r.setHeader)) {
		h := r.setHeader[name]
		if len(h.secrets) > 0 || requiresCredentialRule(name, nil) {
			add(name, h.value)
		}
	}
	for _, repl := range r.replacePlaceholder {
		name := repl.headerName
		if name == "" {
			name = "Authorization"
		}
		if !reviewDropsHeader(name, options) && repl.matchesHeader(name, req.Header.Values(name)) {
			add(name, repl.secretValue)
		}
	}
	return [32]byte(hash.Sum(nil)), bound
}

func (x *tokenExchange) reviewRules(rules []compiledRule) []compiledRule {
	if x == nil || !x.bearer {
		return rules
	}
	// Let the same exact-header check that protects static placeholders
	// also redact this authenticated bearer before constructing model input.
	return append(rules, compiledRule{replacePlaceholder: []compiledPlaceholderReplacement{{
		inHeader: true, headerName: "Authorization", headerValue: "Bearer " + x.alias,
	}}})
}

func (x *tokenExchange) active() bool {
	if x.alias == "" {
		return x.session.vault.session(x.session.trace) == x.session
	}
	_, ok := x.session.lookup(x.alias)
	return ok
}

func (x *tokenExchange) restore(
	req *http.Request,
	state *egressRequest,
	body []byte,
	limit int64,
) ([]byte, bool) {
	if x == nil {
		return body, true
	}
	if x.alias == "" {
		return body, x.active()
	}
	entry, ok := x.session.lookup(x.alias)
	if !ok {
		return nil, false
	}
	state.protect(entry.value)
	if x.bearer {
		req.Header.Set("Authorization", "Bearer "+entry.value)
		return body, true
	}
	body = x.slot.replace(body, entry.value)
	if int64(len(body)) > limit {
		return nil, false
	}
	req.Body = io.NopCloser(bytes.NewReader(body))
	req.ContentLength = int64(len(body))
	req.Header.Set("Content-Length", strconv.Itoa(len(body)))
	req.GetBody = nil
	return body, true
}
