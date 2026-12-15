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
	vault     *tokenVault
	trace     string
	updates   chan<- *proxypb.Refusal
	entries   map[[32]byte]*storedToken
	redirects map[[32]byte]time.Time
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
	s.redirects = nil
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

func parseResponseJWT(value string, claims jwt.MapClaims) (*jwt.Token, []string, error) {
	parser := jwt.NewParser(jwt.WithStrictDecoding())
	parsed, parts, err := parser.ParseUnverified(value, claims)
	if err == nil || len(parts) != 3 || parsed.Claims != nil {
		return parsed, parts, err
	}

	// Some providers label credentials with a short prefix before the JWT.
	// Parse the entire suffix strictly and keep the label on the vaulted value.
	if label := jwtLabel.FindString(parts[0]); label != "" {
		return parser.ParseUnverified(value[len(label):], claims)
	}

	// Some issuers leave unused bits set in the final header character.
	// Canonicalize only the parser's copy. The vault must replay the signed bytes.
	header, decodeErr := base64.RawURLEncoding.DecodeString(parts[0])
	if decodeErr != nil {
		return parsed, parts, err
	}
	canonical := base64.RawURLEncoding.EncodeToString(header)
	if canonical == parts[0] {
		return parsed, parts, err
	}
	parts[0] = canonical
	return parser.ParseUnverified(strings.Join(parts, "."), claims)
}

// The HTTPS exchange establishes provenance. Claims never grant permissions.
func tokenAlias(value string, now time.Time) (string, time.Time, tokenRejection) {
	if len(value) > maxTokenSize {
		return "", time.Time{}, "jwt_too_large"
	}
	if strings.ContainsAny(value, "\r\n") {
		return "", time.Time{}, "jwt_line_break"
	}
	claims := jwt.MapClaims{}
	parsed, parts, err := parseResponseJWT(value, claims)
	switch {
	case errors.Is(err, jwt.ErrTokenUnverifiable):
		return "", time.Time{}, "jwt_unsupported_algorithm"
	case err != nil:
		return "", time.Time{}, malformedJWT(value, parsed, parts, err)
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

func malformedJWT(value string, parsed *jwt.Token, parts []string, err error) tokenRejection {
	if parsed == nil || len(parts) != 3 {
		switch strings.Count(value, ".") {
		case 0, 1:
			return "jwt_missing_segments"
		case 4:
			return "jwt_five_segments"
		default:
			return "jwt_extra_segments"
		}
	}

	// ParseUnverified sets Claims after decoding the header and Method after
	// decoding the claims. Never log the parser error or any part of the token.
	stage, segment := tokenRejection("jwt_header"), parts[0]
	switch {
	case parsed.Method != nil:
		stage, segment = "jwt_signature", parts[2]
	case parsed.Claims != nil:
		stage, segment = "jwt_payload", parts[1]
	}
	if _, ok := errors.AsType[base64.CorruptInputError](err); !ok {
		return stage + "_json"
	}
	switch {
	case strings.ContainsAny(segment, " \t"):
		return stage + "_whitespace"
	case strings.HasSuffix(segment, "="):
		return stage + "_padding"
	case strings.ContainsAny(segment, "+/"):
		return stage + "_non_url_alphabet"
	}
	if _, err := base64.RawURLEncoding.DecodeString(segment); err == nil {
		return stage + "_nonzero_pad_bits"
	}
	return stage + "_encoding"
}
