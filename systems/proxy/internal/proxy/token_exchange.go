package proxy

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"maps"
	"net/http"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/q15co/q15/libs/proxy-contract/approval"
)

// A pending request retains only the local alias. Redemption happens after
// review, including any time spent waiting for a human decision.
type tokenExchange struct {
	session  *tokenSession
	binding  tokenBinding
	alias    string
	bearer   bool
	slot     tokenSlot
	flow     *boundFlow
	rules    *tokenRules
	approved bool
	guard    credentialGuard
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
	if !s.enforcesReview() || req.URL.Scheme != "https" {
		return nil, !bearer && !inBody
	}
	identity, managed := managedIdentity(req, rules)
	if !managed && !bearer && !inBody {
		return nil, true
	}
	x := &tokenExchange{
		session: s.tokens.session(trace), rules: s.tokenRules, bearer: bearer,
		binding: tokenBinding{origin: target, identity: identity},
	}
	guard := credentialGuard{known: s.reviewSecrets}
	x.guard = guard
	endpoint := approval.TokenEndpoint{
		Host:   target.String(),
		Method: req.Method,
		Path:   req.URL.Path,
	}
	if endpoint.Path == "" {
		endpoint.Path = "/"
	}
	if safeTokenRoute(req, endpoint, guard, rules) {
		x.binding.source = endpoint
	}
	if !bearer && !inBody {
		return x, true
	}
	if x.session == nil || x.binding.source.Host == "" || (bearer && managed) {
		return nil, false
	}
	if bearer {
		x.alias = strings.TrimPrefix(auth, "Bearer ")
	} else {
		slot, ok := requestTokenSlot(body, req.Header)
		if !ok || guard.sensitive([]byte(slot.field)) || guard.sensitive([]byte(slot.part)) {
			return nil, false
		}
		x.slot, x.alias = slot, slot.value
		endpoint.Part, endpoint.Field = slot.part, slot.field
	}
	entry, ok := x.session.lookup(x.alias)
	if !ok || !relatedOrigins(entry.origin, target) || managed && identity != entry.identity {
		return nil, false
	}
	x.binding.identity = entry.identity
	x.flow = &boundFlow{
		Flow: approval.TokenFlow{
			Source:         entry.source,
			Destination:    endpoint,
			WithCredential: managed,
		},
		Binding: hex.EncodeToString(entry.identity[:]),
	}
	return x, true
}

var tokenPath = regexp.MustCompile(`^/[A-Za-z0-9._~/-]*$`)

func safeTokenRoute(
	req *http.Request,
	endpoint approval.TokenEndpoint,
	guard credentialGuard,
	rules []compiledRule,
) bool {
	if req.URL.EscapedPath() != req.URL.Path || len(endpoint.Path) > maxDecisionURLBytes ||
		!tokenPath.MatchString(endpoint.Path) || path.Clean(endpoint.Path) != endpoint.Path ||
		req.Header.Get("Range") != "" || guard.sensitive([]byte(endpoint.Path)) ||
		guard.sensitive([]byte(endpoint.Host)) {
		return false
	}
	for _, rule := range rules {
		for _, repl := range rule.replacePlaceholder {
			if repl.inQuery || repl.inPath {
				return false
			}
		}
	}
	return true
}

// Bind grants to the configured header and secret aliases actually used.
// Neither credential values nor a digest of those values belong on disk.
func managedIdentity(req *http.Request, rules []compiledRule) ([32]byte, bool) {
	hash := sha256.New()
	managed := false
	for _, rule := range rules {
		identity, ok := rule.managedIdentity(req)
		if ok {
			managed = true
			_, _ = hash.Write(identity[:])
		}
	}
	return [32]byte(hash.Sum(nil)), managed
}

func (r compiledRule) managedIdentity(req *http.Request) ([32]byte, bool) {
	hash := sha256.New()
	bound := false
	add := func(name, value string) {
		bound = true
		_, _ = io.WriteString(hash, r.name+"\x00"+name+"\x00"+value+"\x00")
	}
	options := connectionOptions(req.Header)
	if r.setBasicAuthHeader != "" {
		add("Authorization", "basic:"+r.basicAlias)
	}
	for _, name := range slices.Sorted(maps.Keys(r.setHeader)) {
		h := r.setHeader[name]
		if len(h.secrets) > 0 || requiresCredentialRule(name, nil) {
			add(name, "set:"+strings.Join(h.aliases, ","))
		}
	}
	for _, repl := range r.replacePlaceholder {
		name := repl.headerName
		if name == "" {
			name = "Authorization"
		}
		if !reviewDropsHeader(name, options) && repl.matchesHeader(name, req.Header.Values(name)) {
			add(name, "env:"+repl.secretAlias)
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
		return true
	}
	if !x.approved && !x.rules.permits(*x.flow) {
		return false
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
	if x == nil || x.alias == "" {
		return body, true
	}
	if !x.approved && !x.rules.permits(*x.flow) {
		return nil, false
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
