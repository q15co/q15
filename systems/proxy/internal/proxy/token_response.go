package proxy

import (
	"bytes"
	"io"
	"mime"
	"net/http"
	"strconv"
)

// Never stream a protected response before the complete envelope has been
// inspected. A failed rewrite cannot fall back to forwarding the original.
func (x *tokenExchange) rewriteResponse(req *http.Request, resp *http.Response) *http.Response {
	reject := func() *http.Response {
		_ = resp.Body.Close()
		return proxyResponse(
			req,
			http.StatusBadGateway,
			"q15-proxy withheld the upstream token response. The request was sent.\n",
		)
	}
	if containsCompactToken([]byte(resp.Status)) {
		return reject()
	}
	for name, values := range resp.Header {
		for _, value := range values {
			if containsCompactToken([]byte(value)) || containsCompactToken([]byte(name)) {
				return reject()
			}
		}
	}
	kind, _, err := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if !isJSON(kind) || resp.Body == http.NoBody || req.Method == http.MethodHead ||
		resp.StatusCode == http.StatusNoContent ||
		resp.StatusCode == http.StatusNotModified {
		return resp
	}
	if resp.TLS == nil || len(resp.TLS.VerifiedChains) == 0 ||
		resp.ContentLength > tokenResponseLimit ||
		err != nil ||
		len(bodyCodings(resp.Header)) > 0 ||
		resp.StatusCode == http.StatusPartialContent ||
		resp.Header.Get("Content-Range") != "" {
		return reject()
	}
	data, err := readScanBytes(resp.Body, tokenResponseLimit)
	if err != nil || resp.ContentLength >= 0 && int64(len(data)) != resp.ContentLength {
		return reject()
	}
	slots, ok := jsonTokenSlots(data)
	if !ok {
		return reject()
	}
	if len(slots) == 0 {
		_ = resp.Body.Close()
		resp.Body = io.NopCloser(bytes.NewReader(data))
		return resp
	}
	if x.session == nil || x.binding.source.Host == "" || resp.StatusCode < 200 ||
		resp.StatusCode >= 300 {
		return reject()
	}
	var out bytes.Buffer
	start := 0
	for _, slot := range slots {
		binding := x.binding
		binding.source.Field = slot.field
		if x.guard.sensitive([]byte(slot.field)) {
			return reject()
		}
		alias, ok := x.session.issue(binding, slot.value)
		if !ok {
			return reject()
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
