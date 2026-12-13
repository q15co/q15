package proxy

import (
	"bytes"
	"encoding/json"
	"io"
	"mime"
	"net/http"
	"strconv"
)

// Never stream a protected response before the complete envelope has been
// inspected. A failed rewrite cannot fall back to forwarding the original.
func (x *tokenExchange) rewriteResponse(req *http.Request, resp *http.Response) *http.Response {
	defer resp.Body.Close()
	reject := func() *http.Response {
		return proxyResponse(
			req,
			http.StatusBadGateway,
			"q15-proxy withheld the upstream token response. The request was sent.\n",
		)
	}
	kind, _, err := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if resp.TLS == nil || len(resp.TLS.VerifiedChains) == 0 ||
		resp.ContentLength > tokenResponseLimit || err != nil || !isJSON(kind) ||
		len(bodyCodings(resp.Header)) > 0 ||
		resp.StatusCode == http.StatusPartialContent ||
		resp.Header.Get("Content-Range") != "" ||
		containsCompactToken([]byte(resp.Status)) {
		return reject()
	}
	for name, values := range resp.Header {
		for _, value := range values {
			if containsCompactToken([]byte(value)) || containsCompactToken([]byte(name)) {
				return reject()
			}
		}
	}
	data, err := readScanBytes(resp.Body, tokenResponseLimit)
	if err != nil || resp.ContentLength >= 0 && int64(len(data)) != resp.ContentLength {
		return reject()
	}
	slot, ok := jsonTokenSlot(data, x.binding.issuer.Field)
	if !ok || unexpectedToken(data, slot) {
		return reject()
	}
	if slot.value != "" {
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return reject()
		}
		alias, ok := x.session.issue(x.binding, slot.value)
		if !ok {
			return reject()
		}
		data = slot.replace(data, alias)
	}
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

func unexpectedToken(data []byte, slot tokenSlot) bool {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	for {
		token, err := dec.Token()
		if err != nil {
			return err != io.EOF
		}
		if int(dec.InputOffset()) == slot.end {
			continue
		}
		if v, ok := token.(string); ok && containsCompactToken([]byte(v)) {
			return true
		}
	}
}
