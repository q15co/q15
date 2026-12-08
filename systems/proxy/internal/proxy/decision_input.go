package proxy

import (
	"bytes"
	"encoding/base64"
	"errors"
	"mime"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	maxDecisionURLBytes         = 2 << 10
	maxDecisionBodyBytes        = 8 << 10
	maxDecisionHeaderBytes      = 8 << 10
	maxDecisionContentTypeBytes = 256
	managedCredential           = "[managed credential]"
)

// ReviewInput is the request evidence gathered before proxy request rules run.
type ReviewInput struct {
	Schema      string      `json:"schema"`
	Scheme      string      `json:"scheme"`
	Host        string      `json:"host"`
	Port        uint16      `json:"port"`
	Method      string      `json:"method"`
	Path        string      `json:"path,omitempty"`
	Query       url.Values  `json:"query,omitempty"`
	Headers     http.Header `json:"headers,omitempty"`
	ContentType string      `json:"content_type,omitempty"`
	BodyText    string      `json:"body_text,omitempty"`
	Omissions   []string    `json:"omissions,omitempty"`
}

func buildDecisionInput(
	req *http.Request,
	target destination,
	body []byte,
	rules []compiledRule,
) ReviewInput {
	input := ReviewInput{
		Schema: "q15.egress.v1",
		Scheme: req.URL.Scheme,
		Host:   target.host,
		Port:   target.port,
		Method: decisionMethod(req.Method),
		Path:   req.URL.Path,
	}
	if input.Path == "" {
		input.Path = "/"
	}
	switch {
	case len(input.Path) > maxDecisionURLBytes:
		input.Path = ""
		input.Omissions = append(input.Omissions, "path_too_large")
	case !utf8.ValidString(input.Path):
		input.Path = ""
		input.Omissions = append(input.Omissions, "path_invalid_utf8")
	}
	if len(req.URL.RawQuery) > maxDecisionURLBytes {
		input.Omissions = append(input.Omissions, "query_too_large")
	} else if query, err := url.ParseQuery(req.URL.RawQuery); err != nil || !validDecisionQuery(query) {
		input.Omissions = append(input.Omissions, "malformed_query")
	} else {
		input.Query = query
	}
	if contentType := req.Header.Get("Content-Type"); contentType != "" {
		if len(contentType) > maxDecisionContentTypeBytes {
			input.Omissions = append(input.Omissions, "content_type_too_large")
		} else if mediaType, params, err := mime.ParseMediaType(contentType); err != nil {
			input.Omissions = append(input.Omissions, "malformed_content_type")
		} else {
			input.ContentType = mime.FormatMediaType(mediaType, params)
		}
	}
	headers, headerProblem := decisionHeaders(req.Header, rules)
	input.Headers = headers
	if headerProblem != "" {
		input.Omissions = append(input.Omissions, headerProblem)
	}
	text, omission := decisionBodyText(body, req.Header)
	input.BodyText = text
	if omission != "" {
		input.Omissions = append(input.Omissions, omission)
	}
	maskReviewCredentials(&input, rules)
	return input
}

func decisionHeaders(headers http.Header, rules []compiledRule) (http.Header, string) {
	evidence := make(http.Header, len(headers))
	remaining := maxDecisionHeaderBytes
	options := connectionOptions(headers)
	for name, values := range headers {
		if reviewDropsHeader(name, options) || name == "Content-Type" {
			continue
		}
		if reviewManagedHeader(name, values, rules) {
			values = []string{managedCredential}
		}
		for _, value := range values {
			remaining -= len(name) + len(value) + 2
			if remaining < 0 {
				return nil, "headers_too_large"
			}
			if !utf8.ValidString(value) {
				return nil, "headers_invalid_utf8"
			}
		}
		evidence[name] = slices.Clone(values)
	}
	return evidence, ""
}

func maskReviewCredentials(input *ReviewInput, rules []compiledRule) {
	for _, rule := range rules {
		for _, replacement := range rule.replacePlaceholder {
			if replacement.inPath {
				input.Path = strings.ReplaceAll(
					input.Path,
					replacement.placeholder,
					managedCredential,
				)
			}
			if replacement.inQuery {
				for _, values := range input.Query {
					for i, value := range values {
						values[i] = strings.ReplaceAll(
							value,
							replacement.placeholder,
							managedCredential,
						)
					}
				}
			}
		}
	}
	if len(input.Path) > maxDecisionURLBytes || len(input.Query.Encode()) > maxDecisionURLBytes {
		input.Omissions = append(input.Omissions, "masked_url_too_large")
	}
}

func validDecisionQuery(query url.Values) bool {
	for key, values := range query {
		if !utf8.ValidString(key) {
			return false
		}
		for _, value := range values {
			if !utf8.ValidString(value) {
				return false
			}
		}
	}
	return true
}

func decisionMethod(method string) string {
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut, http.MethodPatch,
		http.MethodDelete, http.MethodOptions, http.MethodTrace:
		return method
	default:
		return "other"
	}
}

func decisionBodyText(body []byte, headers http.Header) (text, omission string) {
	if len(body) == 0 {
		return "", ""
	}
	if len(body) > maxDecisionBodyBytes {
		return "", "body_too_large"
	}
	codings := bodyCodings(headers)
	if len(codings) > maxDecodeLayers {
		return "", "body_encoding_depth"
	}
	for _, coding := range codings {
		decoded, omission := decodeDecisionCoding(body, coding)
		if omission != "" {
			return "", omission
		}
		body = decoded
	}
	for depth := len(codings); ; depth++ {
		if isGzipBody(body) {
			if depth >= maxDecodeLayers {
				return "", "body_encoding_depth"
			}
			decoded, omission := decodeDecisionCoding(body, "gzip")
			if omission != "" {
				return "", omission
			}
			body = decoded
			continue
		}
		decoded, wrapped := decodeDecisionBase64(body)
		if !wrapped {
			break
		}
		if depth >= maxDecodeLayers {
			return "", "body_encoding_depth"
		}
		body = decoded
	}
	if !utf8.Valid(body) || bytes.IndexByte(body, 0) >= 0 {
		return "", "body_binary"
	}
	return string(body), ""
}

func decodeDecisionCoding(body []byte, coding string) ([]byte, string) {
	decoded, err := decodeBody(body, coding, maxDecisionBodyBytes)
	switch {
	case errors.Is(err, errScanOversize):
		return nil, "body_too_large"
	case err != nil:
		return nil, "body_encoding_unreadable"
	default:
		return decoded, ""
	}
}

func isGzipBody(body []byte) bool {
	return bytes.HasPrefix(body, []byte{0x1f, 0x8b})
}

func decodeDecisionBase64(body []byte) ([]byte, bool) {
	token := bytes.TrimSpace(body)
	if len(token) == 0 || !isBase64Byte(token[0]) {
		return nil, false
	}
	padded := token[len(token)-1] == '='
	// Unpadded tokens overlap with ordinary words and identifiers. Only treat a
	// long token as a wrapper when it decodes to text or a recognizable gzip body.
	if !padded && len(token) < 16 {
		return nil, false
	}
	encoding := rawBase64TokenEncoding(token)
	if encoding == nil {
		return nil, false
	}
	if padded {
		encoding = encoding.WithPadding(base64.StdPadding)
	}
	decoded, err := encoding.Strict().DecodeString(string(token))
	if err != nil {
		return nil, false
	}
	return decoded, padded || isGzipBody(decoded) || readableDecodedText(decoded)
}

func readableDecodedText(body []byte) bool {
	if !utf8.Valid(body) {
		return false
	}
	return bytes.IndexFunc(body, func(r rune) bool {
		return unicode.IsControl(r) && r != '\n' && r != '\r' && r != '\t'
	}) < 0
}
