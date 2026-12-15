package proxy

import (
	"crypto/sha256"
	"net/http"
	"net/url"
	"strings"
	"time"
)

func signedQueryField(name string) bool {
	switch strings.ToLower(name) {
	case "jwt", "sig", "signature", "token":
		return true
	}
	return false
}

// A signed download URL is meant for the client. Only the query values of
// a single, verified HTTPS redirect can carry a compact token.
func (g credentialGuard) downloadRedirect(req *http.Request, resp *http.Response) *url.URL {
	switch resp.StatusCode {
	case http.StatusMovedPermanently, http.StatusFound, http.StatusSeeOther,
		http.StatusTemporaryRedirect, http.StatusPermanentRedirect:
	default:
		return nil
	}
	if req == nil || req.URL.Scheme != "https" ||
		req.Method != http.MethodGet && req.Method != http.MethodHead ||
		resp.TLS == nil || len(resp.TLS.VerifiedChains) == 0 || len(resp.Header.Values("Location")) != 1 {
		return nil
	}
	location := resp.Header.Get("Location")
	u, err := url.Parse(location)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.Fragment != "" ||
		u.RawQuery == "" || len(u.RawQuery) > maxDecisionURLBytes || len(u.Path) > maxDecisionURLBytes ||
		g.containsKnown([]byte(location)) || g.containsKnown([]byte(u.Path)) ||
		containsCompactToken([]byte(u.Host+u.Path)) {
		return nil
	}
	query, err := url.ParseQuery(u.RawQuery)
	if err != nil || !validDecisionQuery(query) {
		return nil
	}
	signed := false
	for name, values := range query {
		if g.containsKnown([]byte(name)) || containsCompactToken([]byte(name)) {
			return nil
		}
		for _, value := range values {
			if g.containsKnown([]byte(value)) {
				return nil
			}
			if signedQueryField(name) && value != "" {
				signed = true
			} else if containsCompactToken([]byte(value)) {
				return nil
			}
		}
	}
	if !signed {
		return nil
	}
	return u
}

// CONNECT can add the default port. Bind the exact escaped path and raw
// query to the normalized destination without retaining the signed URL.
func redirectKey(target destination, u *url.URL) [32]byte {
	return sha256.Sum256([]byte(target.String() + u.RequestURI()))
}

func (s *tokenSession) rememberRedirect(u *url.URL) {
	if s == nil {
		return
	}
	target, err := parseDestination(u.Host, 443)
	if err != nil {
		return
	}
	key := redirectKey(target, u)
	s.vault.mu.Lock()
	defer s.vault.mu.Unlock()
	if s.entries == nil {
		return
	}
	if s.redirects == nil {
		s.redirects = make(map[[32]byte]time.Time)
	}
	now := time.Now()
	for k, until := range s.redirects {
		if !now.Before(until) {
			delete(s.redirects, k)
		}
	}
	if len(s.redirects) < tokenLimit {
		s.redirects[key] = now.Add(time.Minute)
	}
}

func (s *tokenSession) matchesRedirect(req *http.Request, target destination) bool {
	if s == nil || req.URL.Scheme != "https" ||
		req.Method != http.MethodGet && req.Method != http.MethodHead {
		return false
	}
	key := redirectKey(target, req.URL)
	s.vault.mu.Lock()
	defer s.vault.mu.Unlock()
	return time.Now().Before(s.redirects[key])
}
