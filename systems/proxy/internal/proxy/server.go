package proxy

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"log"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/elazarl/goproxy"
	"github.com/q15co/q15/libs/proxy-contract/policy"
)

const defaultListenAddr = "0.0.0.0:0"

// Config configures the proxy listener, CA state, and request rules.
type Config struct {
	ListenAddr   string
	StateDir     string
	SecretValues map[string]string
	Rules        []Rule
	Egress       policy.Egress
	Reviewer     Reviewer
}

// Server owns the running MITM proxy and its persisted CA bundle.
type Server struct {
	mu       sync.Mutex
	listener net.Listener
	server   *http.Server
	errCh    chan error
	ca       *generatedCA
	stopOnce sync.Once
	stopErr  error

	compiledRules []compiledRule
	reviewSecrets [][]byte
	tokens        tokenVault
	tokenRules    *tokenRules
	mitmAction    *goproxy.ConnectAction
	egress        policy.Egress
	bodyScanner   bodyScanner
	reviewer      Reviewer
	refusals      refusalHistory
	approvals     pendingApprovals
	forwardProxy  *goproxy.ProxyHttpServer
}

// Start launches the proxy and shuts it down when ctx is canceled.
func Start(ctx context.Context, cfg Config) (*Server, error) {
	return start(ctx, cfg, nil)
}

func start(ctx context.Context, cfg Config, roots *x509.CertPool) (*Server, error) {
	listenAddr := strings.TrimSpace(cfg.ListenAddr)
	if listenAddr == "" {
		listenAddr = defaultListenAddr
	}

	egress, err := cfg.Egress.Normalize()
	if err != nil {
		return nil, fmt.Errorf("compile egress rules: %w", err)
	}
	if (egress.Decision != nil) != (cfg.Reviewer != nil) {
		return nil, errors.New("egress decision configuration requires a reviewer and vice versa")
	}
	bodyScanner, err := newBodyScanner(egress)
	if err != nil {
		return nil, err
	}
	ca, err := loadOrCreateCA(cfg.StateDir)
	if err != nil {
		return nil, fmt.Errorf("load proxy CA: %w", err)
	}
	compiledRules, err := compileRules(cfg.Rules, cfg.SecretValues)
	if err != nil {
		return nil, fmt.Errorf("compile proxy rules: %w", err)
	}

	var tokenRules tokenRules
	if err := tokenRules.load(cfg.StateDir); err != nil {
		return nil, fmt.Errorf("load credential rules: %w", err)
	}
	listener, err := net.Listen("tcp", listenAddr)
	if err != nil {
		return nil, fmt.Errorf("listen egress proxy on %q: %w", listenAddr, err)
	}

	proxy := goproxy.NewProxyHttpServer()
	proxy.Logger = log.New(io.Discard, "", 0)
	// goproxy's default upstream transport skips certificate verification.
	// Credentials and response provenance both require a verified peer.
	proxy.Tr = &http.Transport{
		DialContext:     dialUpstream,
		TLSClientConfig: &tls.Config{RootCAs: roots},
	}
	proxy.ConnectDial = nil
	proxy.ConnectionErrHandler = func(w io.Writer, ctx *goproxy.ProxyCtx, _ error) {
		_ = proxyResponse(
			ctx.Req,
			http.StatusBadGateway,
			"q15-proxy could not connect to the upstream destination\n",
		).Write(w)
	}

	httpServer := &http.Server{
		Handler:      proxy,
		ReadTimeout:  30 * time.Second,
		WriteTimeout: 30 * time.Second,
		IdleTimeout:  120 * time.Second,
		ConnContext: func(ctx context.Context, conn net.Conn) context.Context {
			return context.WithValue(ctx, clientConnKey{}, conn)
		},
	}

	s := &Server{
		listener:      listener,
		tokenRules:    &tokenRules,
		server:        httpServer,
		errCh:         make(chan error, 1),
		ca:            ca,
		compiledRules: compiledRules,
		reviewSecrets: reviewSecrets(cfg.SecretValues, compiledRules),
		egress:        egress,
		bodyScanner:   bodyScanner,
		reviewer:      limitReviews(cfg.Reviewer),
		forwardProxy:  proxy,
		mitmAction: &goproxy.ConnectAction{
			Action:    goproxy.ConnectMitm,
			TLSConfig: goproxy.TLSConfigFromCA(&ca.TLSCert),
		},
	}
	proxy.OnRequest().HandleConnectFunc(s.handleConnect)
	proxy.OnRequest().DoFunc(s.handleRequest)
	proxy.OnResponse().DoFunc(s.handleResponse)

	if egress.MarkersFile == "" {
		slog.Info("no egress marker file configured")
	} else {
		slog.Info(
			"proxy egress markers loaded",
			"markers_file",
			egress.MarkersFile,
			"marker_count",
			len(bodyScanner.markers),
		)
	}

	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = s.Stop(shutdownCtx)
	}()

	go func() {
		defer close(s.errCh)
		err := httpServer.Serve(listener)
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			select {
			case s.errCh <- err:
			default:
			}
		}
	}()

	return s, nil
}

// Stop gracefully shuts down the proxy server.
func (s *Server) Stop(ctx context.Context) error {
	if s == nil {
		return nil
	}

	s.stopOnce.Do(func() {
		s.approvals.close()
		s.tokens.close()
		s.mu.Lock()
		server := s.server
		s.mu.Unlock()

		if server != nil {
			if err := server.Shutdown(ctx); err != nil {
				s.stopErr = err
			}
		}
	})
	return s.stopErr
}

// Addr returns the listener address for the running proxy.
func (s *Server) Addr() string {
	if s == nil {
		return ""
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.listener == nil {
		return ""
	}
	return s.listener.Addr().String()
}

// Errors returns asynchronous serve errors from the proxy.
func (s *Server) Errors() <-chan error {
	if s == nil {
		return nil
	}
	return s.errCh
}

// CACertHostPath returns the host path of the exported proxy CA certificate.
func (s *Server) CACertHostPath() string {
	if s == nil {
		return ""
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ca == nil {
		return ""
	}
	return s.ca.CertHostPath
}

// CACertPEM returns the proxy CA certificate PEM bytes.
func (s *Server) CACertPEM() []byte {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ca == nil || len(s.ca.CertPEM) == 0 {
		return nil
	}
	return append([]byte(nil), s.ca.CertPEM...)
}

// ProxyURLForContainerHost builds the proxy URL reachable from the sandbox host alias.
func (s *Server) ProxyURLForContainerHost(containerHost string) (string, error) {
	if s == nil {
		return "", errors.New("egress proxy server is nil")
	}
	containerHost = strings.TrimSpace(containerHost)
	if containerHost == "" {
		return "", errors.New("container host is required")
	}

	addr := s.Addr()
	if addr == "" {
		return "", errors.New("egress proxy server is not listening")
	}
	_, port, err := net.SplitHostPort(addr)
	if err != nil {
		return "", fmt.Errorf("parse listener address %q: %w", addr, err)
	}
	return "http://" + net.JoinHostPort(containerHost, port), nil
}

func (s *Server) handleRequest(
	req *http.Request,
	ctx *goproxy.ProxyCtx,
) (*http.Request, *http.Response) {
	if req == nil {
		return nil, nil
	}
	if req.Method == http.MethodConnect {
		return req, proxyResponse(req, http.StatusBadRequest, "invalid proxy request method\n")
	}
	state := requestEgressState(ctx, req)
	if req.URL == nil || (req.URL.Scheme != "http" && req.URL.Scheme != "https") {
		return req, invalidDestination(req)
	}
	defaultPort := uint16(80)
	if req.URL.Scheme == "https" {
		defaultPort = 443
	}
	target, err := parseDestination(req.URL.Host, defaultPort)
	if err != nil {
		return req, invalidDestination(req)
	}
	if rule := s.denyRule(target); rule != "" {
		return req, s.refuse(req, state, target, rule)
	}
	body, err := s.bodyScanner.bufferBody(req)
	if err != nil {
		scan := scanResult{reason: blockUnreadable, location: "body", bodyIncomplete: true}
		if errors.Is(err, errScanOversize) {
			scan.reason = blockOversize
		}
		return req, blockScannedRequest(req, state, target, scan)
	}
	rules := s.matchingRules(req)
	exchange, ok := s.tokenExchange(req, target, state.trace, body, rules)
	if !ok {
		return req, refuseIncompleteReview(req, state, target, "invalid_response_token")
	}
	state.tokens = exchange
	var allowRead string
	if s.reviewer != nil {
		allowRead = s.readAllowRule(req, target, body)
		if allowRead != "" {
			req.Header.Del("If-None-Match")
		} else {
			// Build the model input before request rules can substitute credentials.
			rules := exchange.reviewRules(rules)
			input := ReviewInput{}
			if problem := s.reviewMetadataProblem(req, target, rules); problem != "" {
				input.Omissions = []string{problem}
			} else {
				builder := reviewBuilder{scanner: s.bodyScanner, guard: credentialGuard{known: s.reviewSecrets}}
				if len(body) == 0 && req.URL.RawQuery != "" && s.enforcesReview() {
					builder.redirect = s.tokens.session(state.trace).matchesRedirect(req, target)
				}
				if exchange != nil {
					builder.guard.alias = exchange.alias
				}
				input = builder.buildDecisionInput(req, target, body, rules)
				if exchange != nil && exchange.bearer {
					input.ReturnedTokens++
				}
			}
			if resp := s.checkReview(req, state, target, input, body); resp != nil {
				return req, resp
			}
		}
	}
	scan, resp := s.prepareUpstream(req, state, target, body)
	if resp != nil {
		state.approval.finish("blocked", 0)
		return req, resp
	}
	details := scan.logAttrs()
	if allowRead != "" {
		req.Header.Set("User-Agent", "q15-proxy")
		details = append(details, slog.String("review_bypass", allowRead))
	}
	logAccess(req.Context(), req.Method, target, "allow", "", details...)
	ctx.RoundTripper = goproxy.RoundTripperFunc(roundTripUpstream)
	return req, nil
}

func (s *Server) prepareUpstream(
	req *http.Request,
	state *egressRequest,
	target destination,
	body []byte,
) (scanResult, *http.Response) {
	enforce := s.enforcesReview() || state.tokens != nil
	rules := s.compiledRules
	if enforce {
		// Match every rule against the validated destination before any path substitutions.
		rules = s.matchingRules(req)
		if problem := s.reviewMetadataProblem(req, target, state.tokens.reviewRules(rules)); problem != "" {
			return scanResult{}, refuseIncompleteReview(req, state, target, problem)
		}
		prepareReviewedMetadata(req, target)
	}
	for _, rule := range rules {
		if !enforce && !rule.matchesRequest(req) {
			continue
		}
		rule.apply(req, enforce, state)
	}
	body, ok := state.tokens.restore(req, state, body, s.bodyScanner.maxBodyBytes)
	if !ok {
		return scanResult{}, refuseIncompleteReview(req, state, target, "invalid_response_token")
	}
	scan := s.bodyScanner.scan(req, body)
	if scan.reason != "" {
		return scan, blockScannedRequest(req, state, target, scan)
	}
	return scan, nil
}

func (s *Server) handleResponse(resp *http.Response, ctx *goproxy.ProxyCtx) *http.Response {
	if resp == nil {
		return nil
	}
	for _, key := range []string{"Authorization", "Proxy-Authorization", "X-Api-Key"} {
		resp.Header.Del(key)
	}
	state, _ := ctx.UserData.(*egressRequest)
	if state != nil && state.tunneled &&
		(resp.StatusCode == http.StatusNoContent || resp.StatusCode == http.StatusNotModified) {
		// goproxy otherwise writes a chunk terminator after the headers,
		// which clients interpret as the start of the next response.
		resp.TransferEncoding = nil
		if resp.Header.Get("Content-Length") == "" {
			resp.Header.Set("Content-Length", "0")
		}
	}
	if state != nil && state.trace != "" && s.enforcesReview() {
		guard := credentialGuard{known: s.reviewSecrets}
		if location := guard.downloadRedirect(ctx.Req, resp); location != nil {
			s.tokens.session(state.trace).rememberRedirect(location)
		}
	}
	if state == nil || !state.refused {
		resp.Header.Del(refusalHeader)
	}
	if state == nil || !state.bodyBlocked {
		resp.Header.Del(egressBlockHeader)
	}
	return resp
}
