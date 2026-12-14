package proxy

import (
	"mime"
	"net"
	"net/http"
	"net/textproto"
	"strconv"
	"strings"

	"github.com/q15co/q15/libs/proxy-contract/policy"
)

func (s *Server) enforcesReview() bool {
	return s.egress.Decision != nil && s.egress.Decision.Mode == policy.DecisionEnforce
}

func (s *Server) matchingRules(req *http.Request) []compiledRule {
	var matches []compiledRule
	for _, rule := range s.compiledRules {
		if rule.matchesRequest(req) {
			matches = append(matches, rule)
		}
	}
	return matches
}

func (s *Server) reviewMetadataProblem(
	req *http.Request,
	target destination,
	rules []compiledRule,
) string {
	switch decisionMethod(req.Method) {
	case "other", http.MethodTrace:
		return "unsupported_method"
	}

	defaultPort := uint16(80)
	if req.URL.Scheme == "https" {
		defaultPort = 443
	}
	host, hostErr := parseDestination(req.Host, defaultPort)
	authority, authorityErr := parseDestination(req.URL.Host, defaultPort)
	if hostErr != nil || authorityErr != nil || host != target || authority != target ||
		req.URL.User != nil || req.URL.Opaque != "" {
		return "invalid_authority"
	}
	if len(req.Trailer) != 0 || requestsProtocolUpgrade(req.Header) {
		return "unsupported_transport"
	}
	for _, rule := range rules {
		for name := range rule.setHeader {
			if reviewStructuralHeader(name) {
				return "unsupported_header_rule"
			}
		}
		for _, replacement := range rule.replacePlaceholder {
			if reviewStructuralHeader(replacement.headerName) {
				return "unsupported_header_rule"
			}
		}
	}
	options := connectionOptions(req.Header)
	for name := range options {
		if reviewStructuralHeader(name) && !reviewTransportOwnedHeader(name) {
			return "unsupported_transport"
		}
	}
	for name, values := range req.Header {
		if reviewDropsHeader(name, options) {
			continue
		}
		if reviewStructuralHeader(name) && !reviewValidStructuralHeader(req, name, values) {
			return "unsupported_header"
		}
		if requiresCredentialRule(name, s.compiledRules) &&
			!reviewManagedHeader(name, values, rules) {
			return "unsupported_header"
		}
	}
	return ""
}

func reviewStructuralHeader(name string) bool {
	switch name {
	case "Host", "Content-Type", "Content-Encoding", "Content-Transfer-Encoding", "Content-Length",
		"Transfer-Encoding", "Trailer", "Connection", "Upgrade", "Te", "Expect", "Max-Forwards":
		return true
	default:
		return false
	}
}

func reviewManagedHeader(name string, values []string, rules []compiledRule) bool {
	if reviewStructuralHeader(name) {
		return false
	}
	for _, rule := range rules {
		if _, set := rule.setHeader[name]; set ||
			(name == "Authorization" && rule.setBasicAuthHeader != "") {
			return true
		}
		for _, replacement := range rule.replacePlaceholder {
			if replacement.matchesHeader(name, values) {
				return true
			}
		}
	}
	return false
}

func credentialHeader(name string) bool {
	switch name {
	case "Authorization", "Cookie", "Api-Key", "X-Api-Key", "X-Auth-Token":
		return true
	}
	return false
}

func requiresCredentialRule(name string, rules []compiledRule) bool {
	// A browser can supply cookies unless policy reserves the header for a credential.
	if name != "Cookie" && credentialHeader(name) {
		return true
	}
	for _, rule := range rules {
		if h, set := rule.setHeader[name]; set && (len(h.secrets) != 0 || credentialHeader(name)) {
			return true
		}
		for _, replacement := range rule.replacePlaceholder {
			if replacement.headerName == name {
				return true
			}
		}
	}
	return false
}

func connectionOptions(headers http.Header) map[string]struct{} {
	lines := headers.Values("Connection")
	if len(lines) == 0 {
		return nil
	}
	options := make(map[string]struct{})
	for _, line := range lines {
		for token := range strings.SplitSeq(line, ",") {
			name := textproto.CanonicalMIMEHeaderKey(strings.TrimSpace(token))
			if name != "" {
				options[name] = struct{}{}
			}
		}
	}
	return options
}

func reviewDropsHeader(name string, options map[string]struct{}) bool {
	_, connectionNamed := options[name]
	return connectionNamed || reviewTransportOwnedHeader(name)
}

func reviewTransportOwnedHeader(name string) bool {
	switch name {
	case "Accept-Encoding", "Connection", "Keep-Alive", "Proxy-Connection", "Proxy-Authenticate",
		"Proxy-Authorization", "Te":
		return true
	default:
		return false
	}
}

func reviewValidStructuralHeader(req *http.Request, name string, values []string) bool {
	if len(values) != 1 {
		return false
	}
	value := values[0]
	switch name {
	case "Content-Type":
		if len(value) > maxDecisionContentTypeBytes {
			return false
		}
		_, _, err := mime.ParseMediaType(value)
		return err == nil
	case "Content-Length":
		return value == strconv.FormatInt(req.ContentLength, 10)
	case "Content-Encoding":
		if len(value) > 32 {
			return false
		}
		count := 0
		for coding := range strings.SplitSeq(value, ",") {
			switch strings.ToLower(strings.TrimSpace(coding)) {
			case "identity", "gzip", "deflate", "br":
				count++
			default:
				return false
			}
		}
		return count <= maxDecodeLayers
	case "Expect":
		return strings.EqualFold(value, "100-continue")
	}
	return false
}

func prepareReviewedMetadata(req *http.Request, target destination) {
	// Copy the reviewed authority to the wire and remove metadata that the transport owns.
	authority := connectAuthority(req.Host, target)
	if _, _, err := net.SplitHostPort(req.Host); err != nil {
		authority = strings.TrimSuffix(authority, ":"+strconv.Itoa(int(target.port)))
	}
	req.Host = authority
	options := connectionOptions(req.Header)
	for name := range req.Header {
		if reviewDropsHeader(name, options) {
			req.Header.Del(name)
		}
	}
	if contentType := req.Header.Get("Content-Type"); contentType != "" {
		mediaType, params, _ := mime.ParseMediaType(contentType)
		req.Header.Set("Content-Type", mime.FormatMediaType(mediaType, params))
	}
}
