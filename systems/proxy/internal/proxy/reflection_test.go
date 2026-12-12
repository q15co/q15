package proxy

import (
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/iotest"
)

func TestReflectionHandlesReadBoundaries(t *testing.T) {
	const text = "prefix password + session-token and session-tok"
	for _, r := range []io.Reader{
		strings.NewReader(text), iotest.OneByteReader(strings.NewReader(text)), iotest.DataErrReader(strings.NewReader(text)),
	} {
		filter := newReflectionFilter(io.NopCloser(r), []string{"password", "session-token"})
		data, err := io.ReadAll(filter)
		if string(data) != "prefix ******** + ************* and session-tok" || err != nil {
			t.Fatalf("unexpected filtered stream %q: %v", data, err)
		}
	}
}

func TestReflectedCredentialsStayOutOfSandbox(t *testing.T) {
	const secret = "sample-token"
	const placeholder = "stand-in"
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/public" &&
			!strings.Contains(
				r.Header.Get("Authorization")+r.Header.Get("X-Api-Key")+r.URL.RawQuery,
				secret,
			) &&
			r.URL.Path != "/basic" {
			t.Errorf("missing injection on %s", r.URL.Path)
		}
		switch r.URL.Path {
		case "/header":
			w.Header().Set("Location", "/next?token="+secret)
		case "/encoded":
			w.Header().Set("Content-Encoding", "unknown")
		case "/trailer":
			w.Header().Set("Trailer", "X-Diagnostics")
			_, _ = io.WriteString(w, "ok")
			w.Header().Set("X-Diagnostics", secret)
			return
		case "/gzip":
			w.Header().Set("Content-Encoding", "gzip")
			z := gzip.NewWriter(w)
			_, _ = io.WriteString(z, "before "+secret+" after")
			_ = z.Close()
			return
		case "/basic":
			_, _ = io.WriteString(w, r.Header.Get("Authorization")+" "+secret)
			return
		}
		_, _ = io.WriteString(w, secret)
	}))
	t.Cleanup(upstream.Close)
	s, err := startTestProxy(t.Context(), t, Config{
		SecretValues: map[string]string{"api": secret},
		Rules: []Rule{
			{
				MatchHosts: []string{"127.0.0.1"},
				ReplacePlaceholder: []PlaceholderReplacement{
					{Placeholder: placeholder, Secret: "api", In: []string{"header", "query"}},
				},
			},
			{
				MatchHosts:        []string{"127.0.0.1"},
				MatchPathPrefixes: []string{"/gzip"},
				SetHeader:         map[string]string{"X-Api-Key": "{{secret.api}}"},
			},
			{
				MatchHosts:        []string{"127.0.0.1"},
				MatchPathPrefixes: []string{"/basic"},
				SetBasicAuth:      &BasicAuth{Username: "client", Secret: "api"},
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	client := newProxyClient(t, s)
	t.Cleanup(client.CloseIdleConnections)
	for _, path := range []string{"/header", "/encoded", "/basic", "/gzip", "/query?auth=" + placeholder, "/trailer", "/public"} {
		req := httptest.NewRequest("GET", upstream.URL+path, nil)
		req.RequestURI = ""
		if path == "/header" || path == "/encoded" || path == "/trailer" {
			req.Header.Set("Authorization", "Bearer "+placeholder)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if err != nil {
			t.Fatal(err)
		}
		if path == "/public" {
			if string(body) != secret {
				t.Error("response changed for a request without injection")
			}
			continue
		}
		if strings.Contains(string(body), secret) ||
			strings.Contains(string(body), basicAuthHeader("client", secret)) ||
			resp.Header.Get("Location") != "" ||
			resp.Trailer.Get("X-Diagnostics") != "" {
			t.Errorf("credential exposed for %s", path)
		}
		want := http.StatusOK
		if path == "/encoded" || path == "/header" {
			want = http.StatusBadGateway
		}
		if resp.StatusCode != want ||
			path == "/gzip" && string(body) != "before ************ after" {
			t.Errorf("unexpected response for %s: %s %q", path, resp.Status, body)
		}
	}
}
