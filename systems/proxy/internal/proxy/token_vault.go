package proxy

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/q15co/q15/libs/proxy-contract/approval"
	"github.com/q15co/q15/libs/proxy-contract/proxypb"
	"github.com/q15co/q15/libs/proxy-contract/proxytrace"
)

const (
	tokenResponseLimit = 4 << 20
	maxTokenSize       = 8192
	tokenLimit         = 256
	tokenLifetime      = time.Hour
)

var aliasPrefix = base64.RawURLEncoding.EncodeToString(
	[]byte(`{"alg":"HS256","typ":"q15+jwt"}`),
) + "."

type tokenVault struct {
	mu       sync.Mutex
	sessions map[string]*tokenSession
	count    int
	closed   bool
}

type tokenSession struct {
	vault   *tokenVault
	trace   string
	updates chan<- *proxypb.Refusal
	entries map[[32]byte]*storedToken
}

type tokenBinding struct {
	origin   destination
	source   approval.TokenEndpoint
	identity [32]byte
}

type storedToken struct {
	tokenBinding
	value string
	until time.Time
	timer *time.Timer
}

// OpenTokenSession registers a command before exec starts it. A trace from the
// HTTP client alone cannot create a session or resurrect a closed one.
func (s *Server) OpenTokenSession(trace string, updates chan<- *proxypb.Refusal) func() {
	v := &s.tokens
	v.mu.Lock()
	defer v.mu.Unlock()
	if !proxytrace.ValidToken(trace) || v.closed || v.sessions[trace] != nil ||
		len(v.sessions) >= tokenLimit {
		return nil
	}
	if v.sessions == nil {
		v.sessions = make(map[string]*tokenSession)
	}
	session := &tokenSession{
		vault:   v,
		trace:   trace,
		updates: updates,
		entries: make(map[[32]byte]*storedToken),
	}
	v.sessions[trace] = session
	return func() {
		v.mu.Lock()
		defer v.mu.Unlock()
		if v.sessions[trace] == session {
			v.remove(session)
		}
	}
}

func (v *tokenVault) remove(s *tokenSession) {
	delete(v.sessions, s.trace)
	v.count -= len(s.entries)
	for _, entry := range s.entries {
		entry.timer.Stop()
	}
	s.entries = nil
}

func (v *tokenVault) close() {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.closed = true
	for _, s := range v.sessions {
		v.remove(s)
	}
}

func (v *tokenVault) session(trace string) *tokenSession {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.sessions[trace]
}

// Only exact, locally issued bytes can redeem a token. The client's claims
// and signature are never inputs to the authorization decision.
func (s *tokenSession) lookup(alias string) (storedToken, bool) {
	key := sha256.Sum256([]byte(alias))
	s.vault.mu.Lock()
	defer s.vault.mu.Unlock()
	entry := s.entries[key]
	if entry == nil || !time.Now().Before(entry.until) {
		return storedToken{}, false
	}
	return *entry, true
}

func (s *tokenSession) issue(binding tokenBinding, value string) (string, tokenRejection) {
	alias, until, problem := tokenAlias(value, time.Now())
	if problem != "" {
		return "", problem
	}
	key := sha256.Sum256([]byte(alias))
	v := s.vault
	v.mu.Lock()
	defer v.mu.Unlock()
	switch {
	case s.entries == nil:
		return "", "session_closed"
	case v.count >= tokenLimit:
		return "", "vault_full"
	case !time.Now().Before(until):
		return "", "jwt_expired"
	}
	entry := &storedToken{tokenBinding: binding, value: value, until: until}
	entry.timer = time.AfterFunc(time.Until(until), func() {
		v.mu.Lock()
		defer v.mu.Unlock()
		if s.entries[key] != nil {
			delete(s.entries, key)
			v.count--
		}
	})
	s.entries[key] = entry
	v.count++
	return alias, ""
}

// The HTTPS exchange establishes provenance. Claims never grant permissions.
func tokenAlias(value string, now time.Time) (string, time.Time, tokenRejection) {
	if len(value) > maxTokenSize {
		return "", time.Time{}, "jwt_too_large"
	}
	if strings.ContainsAny(value, "\r\n") {
		return "", time.Time{}, "jwt_malformed"
	}
	claims := jwt.MapClaims{}
	parsed, parts, err := jwt.NewParser(jwt.WithStrictDecoding()).ParseUnverified(value, claims)
	switch {
	case errors.Is(err, jwt.ErrTokenUnverifiable):
		return "", time.Time{}, "jwt_unsupported_algorithm"
	case err != nil:
		return "", time.Time{}, "jwt_malformed"
	case parsed.Method == jwt.SigningMethodNone || len(parsed.Signature) == 0:
		return "", time.Time{}, "jwt_unsigned"
	}
	validator := jwt.NewValidator(
		jwt.WithIssuedAt(),
		jwt.WithTimeFunc(func() time.Time { return now }),
	)
	expiry, err := claims.GetExpirationTime()
	if err != nil {
		return "", time.Time{}, "jwt_invalid_expiry"
	}
	if err := validator.Validate(claims); err != nil {
		switch {
		case errors.Is(err, jwt.ErrTokenExpired):
			return "", time.Time{}, "jwt_expired"
		case errors.Is(err, jwt.ErrTokenNotValidYet):
			return "", time.Time{}, "jwt_not_yet_valid"
		case errors.Is(err, jwt.ErrTokenUsedBeforeIssued):
			return "", time.Time{}, "jwt_issued_in_future"
		default:
			return "", time.Time{}, "jwt_invalid_claims"
		}
	}
	until := now.Add(tokenLifetime)
	if expiry != nil && expiry.Before(until) {
		until = expiry.Time
	}
	// Preserve the original payload bytes, including large integer claims.
	// Fresh keys distinguish tokens with identical claims and different scopes.
	var key [32]byte
	_, _ = rand.Read(key[:])
	unsigned := aliasPrefix + parts[1]
	signature, err := jwt.SigningMethodHS256.Sign(unsigned, key[:])
	if err != nil {
		return "", time.Time{}, "alias_signing_failed"
	}
	alias := unsigned + "." + base64.RawURLEncoding.EncodeToString(signature)
	if len(alias) > maxTokenSize {
		return "", time.Time{}, "alias_too_large"
	}
	return alias, until, ""
}
