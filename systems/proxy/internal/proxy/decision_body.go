package proxy

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/q15co/q15/systems/proxy/internal/secret"
)

const maxReviewParts = 128

type bodyEvidence struct {
	done             <-chan struct{}
	input            *ReviewInput
	scanner          bodyScanner
	guard            credentialGuard
	decodedRemaining int64
	payloadRemaining int64
	parts            int
}

func (e *bodyEvidence) partial(reason string) {
	if !slices.Contains(e.input.Partial, reason) {
		e.input.Partial = append(e.input.Partial, reason)
	}
}

// A wrapper may reveal a marker outside the sampled text, even when the
// scanner couldn't recognize the encoding on the wire.
func (e *bodyEvidence) checkMarkers(data []byte) {
	scan := scanResult{scanner: e.scanner}
	if scan.match(data, "body") {
		e.input.markerMatch = true
	}
}

func (e *bodyEvidence) extract(body []byte, headers http.Header, depth int) ([]byte, string) {
	codings := bodyCodings(headers)
	var sensitiveWrapper bool
	for {
		var decoded []byte
		var err error
		switch {
		case len(codings) > 0 || isGzipBody(body):
			coding := "gzip"
			if len(codings) > 0 {
				coding, codings = codings[0], codings[1:]
			}
			if depth >= maxDecodeLayers {
				return nil, "body_encoding_depth"
			}
			decoded, err = decodeBody(body, coding, e.decodedRemaining)
		default:
			var wrapped bool
			decoded, wrapped = decodeDecisionBase64(body)
			if !wrapped {
				content, problem := e.content(body, headers.Get("Content-Type"), depth)
				if sensitiveWrapper {
					e.input.localCredential = true
					return []byte(withheldCredential), problem
				}
				return content, problem
			}
			// A complete credential can itself be syntactically valid Base64.
			if len(body) <= maxReviewTextBytes && secret.Contains(body) {
				sensitiveWrapper = true
			}
			if depth >= maxDecodeLayers {
				return nil, "body_encoding_depth"
			}
		}
		e.decodedRemaining -= int64(len(decoded))
		if errors.Is(err, errScanOversize) || e.decodedRemaining < 0 {
			return nil, "body_too_large"
		}
		if err != nil {
			return nil, "body_encoding_unreadable"
		}
		e.checkMarkers(decoded)
		body = decoded
		depth++
	}
}

func (e *bodyEvidence) content(body []byte, contentType string, depth int) ([]byte, string) {
	kind, params, err := mime.ParseMediaType(contentType)
	if err != nil && contentType != "" {
		return nil, "malformed_content_type"
	}
	if strings.HasPrefix(kind, "multipart/") {
		if depth >= maxDecodeLayers {
			return nil, "body_encoding_depth"
		}
		return e.multipart(body, params["boundary"], depth+1)
	}
	// Count leaf parts once, including plain parts that spent no decoder budget.
	e.payloadRemaining -= int64(len(body))
	if e.payloadRemaining < 0 {
		return nil, "body_too_large"
	}
	switch {
	case kind == "application/x-www-form-urlencoded" && e.guard.form(body):
		e.input.localCredential = true
		return []byte(withheldCredential), ""
	case imageFormat(body) != "" || supportedImage(kind):
		return e.image(body)
	case bytes.HasPrefix(body, []byte("data:image/")):
		return e.inlineImage(body, depth)
	case !utf8.Valid(body) || bytes.IndexByte(body, 0) >= 0:
		if kind == "" || strings.HasPrefix(kind, "text/") || isJSON(kind) {
			return nil, "body_binary"
		}
		// Keep any readable envelope (for example Git ref updates) ahead of the binary data.
		n := 0
		for n < len(body) && n < maxReviewTextBytes/4 {
			r, size := utf8.DecodeRune(body[n:])
			if r == utf8.RuneError || r < ' ' && r != '\t' && r != '\n' && r != '\r' {
				break
			}
			n += size
		}
		e.partial("binary_content")
		// Check past the cutoff so a credential split by sampling cannot leak
		// a prefix. Avoid scanning the opaque payload of large attachments.
		if n >= maxReviewTextBytes/4 && e.guard.sensitive(body[:min(len(body), n+maxTokenSize)]) {
			e.input.localCredential = true
			return []byte(withheldCredential), ""
		}
		return fmt.Appendf(nil, "%s[binary %s, %d bytes]", body[:n], kind, len(body)), ""
	case isJSON(kind) || json.Valid(body):
		return e.jsonEvidence(body, depth)
	default:
		return body, ""
	}
}

func isJSON(kind string) bool {
	return kind == "application/json" || strings.HasSuffix(kind, "+json")
}

func (e *bodyEvidence) multipart(body []byte, boundary string, depth int) ([]byte, string) {
	reader := multipart.NewReader(bytes.NewReader(body), boundary)
	var text bytes.Buffer
	for {
		part, err := reader.NextRawPart()
		if err == io.EOF && text.Len() > 0 && utf8.Valid(text.Bytes()) {
			return text.Bytes(), ""
		}
		if err != nil {
			return nil, "malformed_multipart"
		}
		e.parts++
		if e.parts > maxReviewParts {
			return nil, "too_many_parts"
		}
		headers := http.Header(part.Header)
		if e.guard.metadata(ReviewInput{Headers: headers}) {
			e.input.localCredential = true
			text.WriteString(withheldCredential)
		} else if err := headers.Write(&text); err != nil {
			return nil, "malformed_multipart"
		}
		data, err := io.ReadAll(part)
		if err != nil {
			return nil, "malformed_multipart"
		}
		content, problem := e.extract(data, headers, depth)
		name := part.FormName()
		if credentialField(name) ||
			secret.Assignment(name, string(data[:min(len(data), maxTokenSize)])) {
			content = e.credential(string(data))
		}
		if problem != "" {
			return nil, problem
		}
		text.WriteByte('\n')
		text.Write(content)
		text.WriteByte('\n')
	}
}

func decodeBase64Bytes(encoding *base64.Encoding, data []byte) ([]byte, error) {
	out := make([]byte, encoding.DecodedLen(len(data)))
	n, err := encoding.Strict().Decode(out, data)
	return out[:n], err
}

func (e *bodyEvidence) inlineImage(token []byte, depth int) ([]byte, string) {
	var declared string
	if bytes.HasPrefix(token, []byte("data:image/")) {
		header, data, ok := bytes.Cut(token, []byte(","))
		if !ok || !bytes.HasSuffix(header, []byte(";base64")) {
			return nil, "body_encoding_unreadable"
		}
		declared, _, _ = strings.Cut(string(header[len("data:"):]), ";")
		token = data
	} else if !bytes.HasPrefix(token, []byte("iVBORw0KGgo")) &&
		!bytes.HasPrefix(token, []byte("/9j/")) && !bytes.HasPrefix(token, []byte("_9j_")) &&
		!bytes.HasPrefix(token, []byte("UklGR")) {
		return nil, ""
	}
	enc := rawBase64TokenEncoding(token)
	if enc == nil {
		return nil, "body_encoding_unreadable"
	}
	if bytes.HasSuffix(token, []byte("=")) {
		enc = enc.WithPadding(base64.StdPadding)
	}
	data, err := decodeBase64Bytes(enc, token)
	if err != nil {
		if declared == "" {
			return nil, ""
		}
		return nil, "body_encoding_unreadable"
	}
	kind := imageFormat(data)
	if declared == "" && kind == "" {
		return nil, ""
	}
	if depth >= maxDecodeLayers {
		return nil, "body_encoding_depth"
	}
	e.decodedRemaining -= int64(len(data))
	if e.decodedRemaining < 0 {
		return nil, "body_too_large"
	}
	e.checkMarkers(data)
	if kind == "" && !supportedImage(declared) {
		e.partial("unsupported_image")
		return []byte("[unsupported image]"), ""
	}
	return e.image(data)
}

// Keep duplicate keys, numeric precision and order. Only replace sensitive
// strings and image payloads, before selecting any text samples.
func (e *bodyEvidence) jsonEvidence(body []byte, depth int) ([]byte, string) {
	if !json.Valid(body) {
		return nil, "malformed_json"
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	var out bytes.Buffer
	var last int64
	var key string
	for {
		before := dec.InputOffset()
		token, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, "malformed_json"
		}
		name := key
		key = ""
		value, ok := token.(string)
		if !ok {
			if credentialField(name) && token != nil {
				e.input.localCredential = true
				return []byte(withheldCredential), ""
			}
			continue
		}
		e.checkMarkers([]byte(value))
		var replacement []byte
		if jsonKey(body, dec.InputOffset()) {
			key = value
		} else if value != "" && (credentialField(name) || secret.Assignment(name, value)) {
			replacement = e.credential(value)
		} else if len(value) >= 12 {
			var problem string
			replacement, problem = e.inlineImage([]byte(value), depth)
			if problem != "" {
				return nil, problem
			}
		}
		if replacement == nil && e.guard.sensitive([]byte(value)) {
			replacement = e.credential(value)
		}
		if replacement != nil {
			end := dec.InputOffset()
			start := before + int64(bytes.IndexByte(body[before:end], '"'))
			out.Write(body[last : start+1])
			out.Write(replacement)
			last = end - 1
		}
	}
	if last == 0 {
		return body, ""
	}
	out.Write(body[last:])
	return out.Bytes(), ""
}

func (e *bodyEvidence) sample(text []byte) string {
	if len(text) <= maxReviewTextBytes {
		return string(text)
	}
	e.partial("sampled_text")
	const gap = "\n[…omitted…]\n"
	const size = (maxReviewTextBytes - 2*len(gap)) / 3
	var out strings.Builder
	for i, start := range []int{0, (len(text) - size) / 2, len(text) - size} {
		if i > 0 {
			out.WriteString(gap)
		}
		end := start + size
		for !utf8.RuneStart(text[start]) {
			start++
		}
		for end < len(text) && !utf8.RuneStart(text[end]) {
			end--
		}
		// Never expose a credential prefix just because a sample cuts through it.
		window := text[max(0, start-maxTokenSize):min(len(text), end+maxTokenSize)]
		if secret.Contains(window) {
			e.input.localCredential = true
			return withheldCredential
		}
		out.Write(text[start:end])
	}
	return out.String()
}
