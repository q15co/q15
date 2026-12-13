package proxy

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"math"
	"strings"
	"sync"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/q15co/q15/libs/proxy-contract/policy"
	"github.com/q15co/q15/libs/proxy-contract/proxytrace"
)

const (
	tokenResponseLimit = 64 << 10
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
	key     [32]byte
	entries map[[32]byte]*storedToken
}

type tokenBinding struct {
	origin   destination
	issuer   *policy.ResponseToken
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
func (s *Server) OpenTokenSession(trace string) func() {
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
	session := &tokenSession{vault: v, trace: trace, entries: make(map[[32]byte]*storedToken)}
	_, _ = rand.Read(session.key[:])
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

func (s *tokenSession) issue(binding tokenBinding, value string) (string, bool) {
	alias, until, ok := s.alias(value, binding.issuer.Claims, time.Now())
	if !ok {
		return "", false
	}
	key := sha256.Sum256([]byte(alias))
	v := s.vault
	v.mu.Lock()
	defer v.mu.Unlock()
	if s.entries == nil || v.count >= tokenLimit || !time.Now().Before(until) {
		return "", false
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
	return alias, true
}

// The issuer is authenticated by the configured HTTPS exchange. Unverified
// JWT claims may only shorten the lifetime or supply selected client settings.
func (s *tokenSession) alias(
	value string,
	names []string,
	now time.Time,
) (string, time.Time, bool) {
	if len(value) > maxTokenSize || strings.ContainsAny(value, "\r\n") {
		return "", time.Time{}, false
	}
	claims := jwt.MapClaims{}
	parsed, _, err := jwt.NewParser(jwt.WithStrictDecoding()).ParseUnverified(value, claims)
	if err != nil || parsed.Method == jwt.SigningMethodNone || len(parsed.Signature) == 0 {
		return "", time.Time{}, false
	}
	validator := jwt.NewValidator(
		jwt.WithIssuedAt(),
		jwt.WithTimeFunc(func() time.Time { return now }),
	)
	expiry, err := claims.GetExpirationTime()
	if err != nil || expiry == nil || validator.Validate(claims) != nil {
		return "", time.Time{}, false
	}
	until := time.Unix(min(expiry.Unix(), now.Add(tokenLifetime).Unix()), 0)
	out := jwt.MapClaims{"iss": "q15-proxy", "jti": rand.Text(), "exp": until.Unix()}
	for _, name := range names {
		switch v := claims[name].(type) {
		case nil:
			continue
		case bool:
			out[name] = v
		case float64:
			if v != math.Trunc(v) || v < math.MinInt32 || v > math.MaxInt32 {
				return "", time.Time{}, false
			}
			out[name] = int32(v)
		default:
			return "", time.Time{}, false
		}
	}
	token := jwt.NewWithClaims(jwt.SigningMethodHS256, out)
	token.Header["typ"] = "q15+jwt"
	alias, err := token.SignedString(s.key[:])
	return alias, until, err == nil && len(alias) <= maxTokenSize &&
		strings.HasPrefix(alias, aliasPrefix)
}
