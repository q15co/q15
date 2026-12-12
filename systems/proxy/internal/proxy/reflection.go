package proxy

import (
	"bytes"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"
)

func (s *egressRequest) protect(value string) {
	if value != "" && !slices.Contains(s.injected, value) {
		s.injected = append(s.injected, value)
	}
}

func guardResponse(req *http.Request, resp *http.Response, secrets []string) *http.Response {
	reject := func(reason string) *http.Response {
		_ = resp.Body.Close()
		slog.WarnContext(req.Context(), "proxy withheld upstream response", "reason", reason)
		return proxyResponse(
			req,
			http.StatusBadGateway,
			"q15-proxy withheld the upstream response. The request was sent.\n",
		)
	}
	for _, secret := range secrets {
		if strings.Contains(resp.Status, secret) {
			return reject("credential_reflected")
		}
		for name, values := range resp.Header {
			for _, value := range values {
				if strings.Contains(name, secret) || strings.Contains(value, secret) {
					return reject("credential_reflected")
				}
			}
		}
	}
	// The transport fills trailers at EOF, after the response headers have
	// already gone to the client. Never advertise or relay them here.
	guarded := *resp
	resp = &guarded
	resp.Trailer = nil
	resp.Header.Del("Trailer")
	if resp.StatusCode == http.StatusSwitchingProtocols || req.Method == http.MethodHead ||
		resp.Body == http.NoBody {
		return resp
	}
	// goproxy strips Accept-Encoding and net/http transparently decodes the
	// gzip it negotiates. Refuse any remaining uninspectable representation.
	if len(bodyCodings(resp.Header)) != 0 {
		return reject("response_encoding")
	}
	resp.Body = newReflectionFilter(resp.Body, secrets)
	return resp
}

type reflectionFilter struct {
	io.ReadCloser
	secrets     [][]byte
	buffer      []byte
	sent, ready int
	err         error
	logged      bool
}

func newReflectionFilter(body io.ReadCloser, secrets []string) *reflectionFilter {
	f := &reflectionFilter{ReadCloser: body}
	longest := 0
	for _, secret := range secrets {
		f.secrets = append(f.secrets, []byte(secret))
		longest = max(longest, len(secret))
	}
	f.buffer = make([]byte, 0, (32<<10)+longest)
	return f
}

// Hold back only a suffix that could complete a secret in the next read.
// Equal-length masking preserves Content-Length and streaming responses.
func (f *reflectionFilter) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	for f.sent == f.ready && f.err == nil {
		f.buffer = f.buffer[:copy(f.buffer, f.buffer[f.sent:])]
		f.sent = 0
		n, err := f.ReadCloser.Read(f.buffer[len(f.buffer):cap(f.buffer)])
		f.err = err
		f.buffer = f.buffer[:len(f.buffer)+n]
		f.ready = len(f.buffer)
		for _, secret := range f.secrets {
			f.filter(secret)
		}
	}
	n := copy(p, f.buffer[f.sent:f.ready])
	f.sent += n
	if f.sent == len(f.buffer) {
		return n, f.err
	}
	return n, nil
}

func (f *reflectionFilter) filter(secret []byte) {
	for start := 0; start < len(f.buffer); {
		i := bytes.IndexByte(f.buffer[start:], secret[0])
		if i < 0 {
			return
		}
		start += i
		tail := f.buffer[start:]
		if len(tail) < len(secret) && f.err == nil && bytes.HasPrefix(secret, tail) {
			f.ready = min(f.ready, start)
			return
		}
		if bytes.HasPrefix(tail, secret) {
			for j := range secret {
				tail[j] = '*'
			}
			if !f.logged {
				slog.Warn("proxy masked reflected credential in response body")
				f.logged = true
			}
			start += len(secret)
		} else {
			start++
		}
	}
}
