package proxy

import (
	"net/http"
	"strings"
)

func (s *Server) readAllowRule(req *http.Request, target destination, body []byte) string {
	if req.URL.Scheme != "https" || target.port != 443 ||
		(req.Method != http.MethodGet && req.Method != http.MethodHead) || req.URL.User != nil ||
		req.URL.ForceQuery || req.URL.RawQuery != "" || len(body) != 0 || req.ContentLength != 0 ||
		len(req.TransferEncoding) != 0 || len(req.Trailer) != 0 {
		return ""
	}
	host, err := parseDestination(req.Host, 443)
	if err != nil || host != target {
		return ""
	}
	for key, values := range req.Header {
		switch key {
		case "User-Agent":
			// Bypassed requests forward a proxy-generated user agent.
		case "Accept":
			if len(values) != 1 || (values[0] != "*/*" && values[0] != "application/octet-stream") {
				return ""
			}
		case "Accept-Encoding":
			if len(values) != 1 || !readAllowAcceptEncoding(values[0]) {
				return ""
			}
		case "Connection":
			if len(values) != 1 || (values[0] != "close" && values[0] != "keep-alive") {
				return ""
			}
		default:
			return ""
		}
	}
	for _, rule := range s.compiledRules {
		if rule.matchesRequest(req) {
			return ""
		}
	}
	path := req.URL.EscapedPath()
	if len(path) > maxDecisionURLBytes {
		return ""
	}
	for _, rule := range s.egress.AllowReads {
		if rule.Host == target.host && rule.MatchesPath(path) {
			return rule.Name
		}
	}
	return ""
}

func readAllowAcceptEncoding(value string) bool {
	for coding := range strings.SplitSeq(value, ",") {
		switch strings.TrimSpace(coding) {
		case "identity", "gzip", "deflate", "br", "zstd":
		default:
			return false
		}
	}
	return len(value) <= 64
}
