package proxy

import (
	"mime"
	"net"
	"net/http"
	"strconv"
	"strings"

	"github.com/q15co/q15/libs/proxy-contract/policy"
)

// An empty default drops the unmanaged header before forwarding.
var reviewClientHeaderDefaults = map[string]string{
	"Time-Zone":  "",
	"User-Agent": "q15-proxy",
}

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

func reviewMetadataProblem(req *http.Request, target destination, rules []compiledRule) string {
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
	for name, values := range req.Header {
		if !reviewTransportHeader(req, name, values) && !reviewManagedHeader(name, values, rules) {
			return "unsupported_header"
		}
	}
	return ""
}

func reviewStructuralHeader(name string) bool {
	switch name {
	case "Host", "Content-Type", "Content-Encoding", "Content-Transfer-Encoding", "Content-Length",
		"Transfer-Encoding", "Trailer", "Connection", "Upgrade", "Te":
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

func reviewTransportHeader(req *http.Request, name string, values []string) bool {
	if _, replacesClientValue := reviewClientHeaderDefaults[name]; replacesClientValue {
		return true
	}
	switch name {
	case "Accept-Encoding", "Connection", "Proxy-Connection", "Proxy-Authenticate",
		"Proxy-Authorization":
		return true
	}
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
	case "Accept":
		switch value {
		case "*/*", "application/json", "application/octet-stream", "application/vnd.github+json",
			"application/vnd.github.v3+json", "application/x-git-upload-pack-result",
			"application/x-git-receive-pack-result", "text/plain", "text/html", "text/event-stream":
			return true
		}
	case "Git-Protocol":
		return value == "version=1" || value == "version=2"
	case "Expect":
		return strings.EqualFold(value, "100-continue")
	case "X-Github-Api-Version":
		return value == "2022-11-28"
	}
	return false
}

func prepareReviewedMetadata(req *http.Request, target destination, rules []compiledRule) {
	// Copy the reviewed authority to the wire and remove metadata that the transport owns.
	authority := connectAuthority(req.Host, target)
	if _, _, err := net.SplitHostPort(req.Host); err != nil {
		authority = strings.TrimSuffix(authority, ":"+strconv.Itoa(int(target.port)))
	}
	req.Host = authority
	for _, name := range []string{
		"Accept-Encoding", "Connection", "Proxy-Connection", "Proxy-Authenticate", "Proxy-Authorization",
	} {
		req.Header.Del(name)
	}
	for name, value := range reviewClientHeaderDefaults {
		if reviewManagedHeader(name, req.Header.Values(name), rules) {
			continue
		}
		if value == "" {
			req.Header.Del(name)
		} else {
			req.Header.Set(name, value)
		}
	}
	if contentType := req.Header.Get("Content-Type"); contentType != "" {
		mediaType, params, _ := mime.ParseMediaType(contentType)
		req.Header.Set("Content-Type", mime.FormatMediaType(mediaType, params))
	}
}
