package proxy

import (
	"bytes"
	"errors"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"strconv"
)

// Only fixed codes may reach the log. Parser errors can include upstream data.
type tokenRejection string

// Never stream a protected response before the complete envelope has been
// inspected. A failed rewrite cannot fall back to forwarding the original.
func (x *tokenExchange) rewriteResponse(req *http.Request, resp *http.Response) *http.Response {
	reject := func(reason tokenRejection) *http.Response {
		_ = resp.Body.Close()
		slog.WarnContext(
			req.Context(),
			"proxy withheld upstream token response",
			"reason",
			string(reason),
			"upstream_status",
			resp.StatusCode,
			"method",
			decisionMethod(req.Method),
		)
		return proxyResponse(
			req,
			http.StatusBadGateway,
			"q15-proxy withheld the upstream token response. The request was sent.\n",
		)
	}
	if containsCompactToken([]byte(resp.Status)) {
		return reject("token_in_status")
	}
	for name, values := range resp.Header {
		if x.guard.containsKnown([]byte(name)) || containsCompactToken([]byte(name)) {
			return reject("token_in_header")
		}
		for _, value := range values {
			if x.guard.containsKnown([]byte(value)) {
				return reject("token_in_header")
			}
			if containsCompactToken([]byte(value)) &&
				(name != "Location" || x.guard.downloadRedirect(req, resp) == nil) {
				return reject("token_in_header")
			}
		}
	}
	kind, _, err := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if !isJSON(kind) || resp.Body == http.NoBody || req.Method == http.MethodHead ||
		resp.StatusCode == http.StatusNoContent ||
		resp.StatusCode == http.StatusNotModified {
		return resp
	}
	switch {
	case resp.TLS == nil || len(resp.TLS.VerifiedChains) == 0:
		return reject("unverified_tls")
	case resp.ContentLength > tokenResponseLimit:
		return reject("response_too_large")
	case err != nil:
		return reject("invalid_content_type")
	case len(bodyCodings(resp.Header)) > 0:
		return reject("response_encoding")
	case resp.StatusCode == http.StatusPartialContent || resp.Header.Get("Content-Range") != "":
		return reject("partial_response")
	}
	data, err := readScanBytes(resp.Body, tokenResponseLimit)
	switch {
	case errors.Is(err, errScanOversize):
		return reject("response_too_large")
	case err != nil:
		return reject("response_read_failed")
	case resp.ContentLength >= 0 && int64(len(data)) != resp.ContentLength:
		return reject("length_mismatch")
	}
	slots, problem := jsonTokenSlots(data)
	if problem != "" {
		return reject(problem)
	}
	if len(slots) == 0 {
		_ = resp.Body.Close()
		resp.Body = io.NopCloser(bytes.NewReader(data))
		return resp
	}
	switch {
	case x.session == nil:
		return reject("missing_session")
	case x.binding.source.Host == "":
		return reject("unsafe_route")
	case resp.StatusCode < 200 || resp.StatusCode >= 300:
		return reject("upstream_error")
	}
	var out bytes.Buffer
	start := 0
	for _, slot := range slots {
		binding := x.binding
		binding.source.Field = slot.field
		if x.guard.sensitive([]byte(slot.field)) {
			return reject("sensitive_field")
		}
		alias, problem := x.session.issue(binding, slot.value)
		if problem != "" {
			return reject(problem)
		}
		out.Write(data[start : slot.start+1])
		out.WriteString(alias)
		start = slot.end - 1
	}
	out.Write(data[start:])
	data = out.Bytes()
	_ = resp.Body.Close()
	resp.Header.Set("Cache-Control", "no-store")
	for _, name := range []string{"ETag", "Digest", "Content-MD5", "Content-Digest", "Repr-Digest", "Transfer-Encoding"} {
		resp.Header.Del(name)
	}
	resp.TransferEncoding = nil
	resp.ContentLength = int64(len(data))
	resp.Header.Set("Content-Length", strconv.Itoa(len(data)))
	resp.Body = io.NopCloser(bytes.NewReader(data))
	return resp
}
