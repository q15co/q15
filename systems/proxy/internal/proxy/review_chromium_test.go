package proxy

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/q15co/q15/libs/proxy-contract/policy"
)

func TestEnforceChromiumNavigation(t *testing.T) {
	const fixtureHost = "browser-fixture.test"
	chromium := os.Getenv("Q15_TEST_CHROMIUM")
	if chromium == "" {
		t.Skip("set Q15_TEST_CHROMIUM to a Chromium executable")
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.Header().Add("Set-Cookie", "session=browser-fixture; Secure; HttpOnly; Path=/")
		w.Header().Add("Set-Cookie", "theme=dark; Secure; Path=/")
		_, _ = io.WriteString(w, `<!doctype html>
<link rel="icon" href="data:,">
<link rel="stylesheet" href="/style.css">
<p id="status">Starting</p>
<img src="/image.svg" id="picture">
<script src="/script.js"></script>
<script>
window.addEventListener("load", () => {
  const status = document.getElementById("status");
  const picture = document.getElementById("picture");
  if (window.scriptLoaded && picture.naturalWidth && getComputedStyle(status).color === "rgb(1, 2, 3)") {
    status.textContent = "Document and resources loaded";
  }
});
</script>`)
	})
	mux.HandleFunc("GET /style.css", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/css")
		_, _ = io.WriteString(w, "#status { color: rgb(1, 2, 3); }")
	})
	mux.HandleFunc("GET /script.js", func(w http.ResponseWriter, r *http.Request) {
		session, err := r.Cookie("session")
		theme, themeErr := r.Cookie("theme")
		if err != nil || themeErr != nil || session.Value != "browser-fixture" ||
			theme.Value != "dark" {
			t.Error("Chromium did not replay the document cookies")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "text/javascript")
		_, _ = io.WriteString(w, "window.scriptLoaded = true;")
	})
	mux.HandleFunc("GET /image.svg", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "image/svg+xml")
		_, _ = io.WriteString(w, `<svg xmlns="http://www.w3.org/2000/svg" width="1" height="1"/>`)
	})
	upstream := httptest.NewTLSServer(
		http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !strings.Contains(r.UserAgent(), "Chrome/") ||
				r.Header.Get("Accept-Language") == "" {
				t.Errorf("Chromium metadata did not reach %s", r.URL.Path)
			}
			mux.ServeHTTP(w, r)
		}),
	)
	t.Cleanup(upstream.Close)
	server, err := startTestProxy(t.Context(), t, Config{
		ListenAddr: "127.0.0.1:0",
		Egress: policy.Egress{
			Decision: &policy.Decision{Mode: policy.DecisionEnforce, Model: "review-test"},
		},
		Reviewer: reviewerFunc(func(context.Context, ReviewInput) (ReviewResult, error) {
			return ReviewResult{Recommendation: ReviewAllow}, nil
		}),
	})
	if err != nil {
		t.Fatal(err)
	}
	upstreamAddr := upstream.Listener.Addr().(*net.TCPAddr)
	authority := net.JoinHostPort(fixtureHost, strconv.Itoa(upstreamAddr.Port))
	server.forwardProxy.Tr.TLSClientConfig = upstream.Client().Transport.(*http.Transport).TLSClientConfig.Clone()
	server.forwardProxy.Tr.TLSClientConfig.ServerName = upstreamAddr.IP.String()
	server.forwardProxy.Tr.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		if addr != authority {
			return nil, fmt.Errorf("destination %s is outside the browser fixture", addr)
		}
		return dialUpstream(ctx, network, upstreamAddr.String())
	}
	// Keep Chromium's background requests out of the fixture proxy and its review rate limit.
	pac := fmt.Sprintf(`function FindProxyForURL(url, host) {
  return host === %q ? %q : "PROXY 127.0.0.1:1";
}`, fixtureHost, "PROXY "+server.Addr())
	certHash := sha256.Sum256(server.ca.TLSCert.Leaf.RawSubjectPublicKeyInfo)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(
		ctx,
		chromium,
		"--headless",
		"--no-sandbox",
		"--no-first-run",
		"--disable-gpu",
		"--disable-background-networking",
		"--disable-component-update",
		"--user-data-dir="+t.TempDir(),
		"--proxy-pac-url=data:application/x-ns-proxy-autoconfig;base64,"+base64.StdEncoding.EncodeToString(
			[]byte(pac),
		),
		"--host-resolver-rules=MAP * ~NOTFOUND, EXCLUDE 127.0.0.1",
		"--ignore-certificate-errors-spki-list="+base64.StdEncoding.EncodeToString(certHash[:]),
		"--dump-dom",
		"https://"+authority,
	)
	output, err := cmd.CombinedOutput()
	if err != nil ||
		!strings.Contains(string(output), `id="status">Document and resources loaded</p>`) {
		t.Fatalf("Chromium did not load the document and its resources: %v\n%s", err, output)
	}
}
