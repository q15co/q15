package proxy

import (
	"net/http"
	"regexp"
	"strings"
)

var (
	nixCacheArtifactPath = regexp.MustCompile(
		`^/(nix-cache-info|[0-9abcdfghijklmnpqrsvwxyz]{32}\.narinfo|nar/[0-9abcdfghijklmnpqrsvwxyz]{52}\.nar(\.(xz|zst|bz2|gz))?)$`,
	)
	nixReleaseTarballPath = regexp.MustCompile(
		`^/nixpkgs/nixpkgs-[0-9]{2}\.[0-9]{2}pre[0-9]{1,10}\.[0-9a-f]{12}/nixexprs\.tar\.zst$`,
	)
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
	path := req.URL.EscapedPath()
	if len(path) > maxDecisionURLBytes {
		return ""
	}
	for key, values := range req.Header {
		switch key {
		case "User-Agent", "If-None-Match":
			// Bypassed requests replace the user agent and drop the client-supplied validator.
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
	if name := nixBootstrapReadRule(target.host, path); name != "" {
		return name
	}
	for _, rule := range s.egress.AllowReads {
		if rule.Host == target.host && rule.MatchesPath(path) {
			return rule.Name
		}
	}
	return ""
}

func nixBootstrapReadRule(host, path string) string {
	switch host {
	case "cache.nixos.org":
		if nixCacheArtifactPath.MatchString(path) {
			return "nix_cache_read"
		}
	case "channels.nixos.org":
		switch path {
		case "/flake-registry.json":
			return "nix_registry_read"
		case "/nixpkgs-unstable/nixexprs.tar.zst":
			return "nix_channel_tarball_read"
		}
	case "releases.nixos.org":
		if nixReleaseTarballPath.MatchString(path) {
			return "nix_release_tarball_read"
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
