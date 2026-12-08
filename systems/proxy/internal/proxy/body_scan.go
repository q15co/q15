package proxy

import (
	"bytes"
	"compress/flate"
	"compress/gzip"
	"compress/zlib"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net/http"
	"os"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/andybalholm/brotli"
	"github.com/q15co/q15/libs/proxy-contract/policy"
)

const (
	defaultMaxBodyBytes = 32 << 20
	maxDecodeLayers     = 3
	blockMarker         = "marker"
	blockOversize       = "oversize"
	blockUnreadable     = "unreadable"
	anomalyUTF8         = "invalid_utf8"
	anomalyDecode       = "decode_failed"
	anomalyPartType     = "multipart_content_type_mismatch"
	anomalyUpgrade      = "protocol_upgrade"
)

type bodyScanner struct {
	markers      []bodyMarker
	minimumMatch int
	maxBodyBytes int64
}

type bodyMarker struct {
	value []byte
	line  int
}

func newBodyScanner(egress policy.Egress) (bodyScanner, error) {
	scanner := bodyScanner{maxBodyBytes: egress.MaxBodyBytes}
	if scanner.maxBodyBytes == 0 {
		scanner.maxBodyBytes = defaultMaxBodyBytes
	}
	if egress.MarkersFile == "" {
		return scanner, nil
	}
	data, err := os.ReadFile(egress.MarkersFile)
	if err != nil {
		return bodyScanner{}, fmt.Errorf("load egress markers: %w", err)
	}
	lineNumber := 0
	for line := range bytes.SplitSeq(data, []byte{'\n'}) {
		lineNumber++
		line = bytes.TrimSuffix(line, []byte{'\r'})
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) == 0 || trimmed[0] == '#' {
			continue
		}
		scanner.markers = append(scanner.markers, bodyMarker{value: line, line: lineNumber})
		if scanner.minimumMatch == 0 || len(line) < scanner.minimumMatch {
			scanner.minimumMatch = len(line)
		}
	}
	return scanner, nil
}

type scanResult struct {
	scanner          bodyScanner
	reason           string
	location         string
	markerLine       int
	anomalies        []string
	bodyIncomplete   bool
	decodedRemaining int64
	inspection       inspectionFailure
}

type inspectionFailure struct {
	kind     string
	location string
	coding   string
}

func (s bodyScanner) bufferBody(req *http.Request) ([]byte, error) {
	if req.Body == nil || req.Body == http.NoBody {
		return nil, nil
	}
	body, err := readScanBytes(req.Body, s.maxBodyBytes)
	if err != nil {
		return nil, err
	}
	_ = req.Body.Close()
	req.Body = http.NoBody
	if len(body) != 0 {
		req.Body = io.NopCloser(bytes.NewReader(body))
	}
	req.ContentLength = int64(len(body))
	if len(req.Trailer) == 0 {
		req.TransferEncoding = nil
	}
	return body, nil
}

func (s bodyScanner) scan(req *http.Request, body []byte) scanResult {
	scan := scanResult{scanner: s, decodedRemaining: s.maxBodyBytes}
	if requestsProtocolUpgrade(req.Header) {
		scan.flag(anomalyUpgrade)
	}
	if !requestMetadataFits(req) {
		scan.reason, scan.location = blockOversize, "request_metadata"
		return scan
	}
	scan.match([]byte(req.Method), "method")
	if body != nil {
		scan.scanBody(body, req.Header, 0, "body")
	}
	scan.scanEscaped([]byte(req.URL.RawQuery), 0, "query", true)
	scan.scanEscaped([]byte(req.URL.EscapedPath()), 0, "path", false)
	scan.scanValue([]byte(req.Host), 0, "header")
	scan.scanHeaders(req.Header, 0, "header")
	scan.scanHeaders(req.Trailer, 0, "trailer")
	if scan.reason == "" && len(s.markers) != 0 && scan.inspection.kind != "" {
		scan.reason, scan.location = blockUnreadable, scan.inspection.location
	}
	return scan
}

func requestMetadataFits(req *http.Request) bool {
	remaining := http.DefaultMaxHeaderBytes - len(
		req.Method,
	) - len(
		req.Host,
	) - len(
		req.URL.RawQuery,
	) -
		max(
			len(req.URL.Path),
			len(req.URL.RawPath),
		)
	for _, headers := range []http.Header{req.Header, req.Trailer} {
		for name, values := range headers {
			remaining -= len(name)
			for _, value := range values {
				remaining -= len(value)
				if remaining < 0 {
					return false
				}
			}
		}
	}
	return remaining >= 0
}

func requestsProtocolUpgrade(headers http.Header) bool {
	if headers.Get("Upgrade") != "" {
		return true
	}
	for _, value := range headers.Values("Connection") {
		for token := range strings.SplitSeq(value, ",") {
			if strings.EqualFold(strings.TrimSpace(token), "upgrade") {
				return true
			}
		}
	}
	return false
}

func (s *scanResult) logAttrs() []slog.Attr {
	var attrs []slog.Attr
	if len(s.anomalies) != 0 {
		attrs = append(attrs, slog.Any("anomalies", s.anomalies))
	}
	if s.reason != "" {
		attrs = append(attrs, slog.String("reason", s.reason), slog.String("location", s.location))
	}
	if s.markerLine != 0 {
		attrs = append(attrs, slog.Int("marker_line", s.markerLine))
	}
	if s.inspection.kind != "" {
		attrs = append(attrs, slog.String("inspection_failure", s.inspection.kind))
		if s.reason == "" {
			attrs = append(attrs, slog.String("location", s.inspection.location))
		}
		if coding := s.inspection.coding; s.markerLine == 0 && isLoggableCoding(coding) {
			attrs = append(attrs, slog.String("content_coding", coding))
		}
	}
	return attrs
}

func isLoggableCoding(coding string) bool {
	if len(coding) == 0 || len(coding) > 64 {
		return false
	}
	for _, c := range coding {
		if !('a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' || c == '-' || c == '_' || c == '.') {
			return false
		}
	}
	return true
}

func (s *scanResult) failDecode(kind, location, coding string) {
	s.flag(anomalyDecode)
	if s.inspection.kind == "" {
		s.inspection = inspectionFailure{kind: kind, location: location, coding: coding}
	}
}

func (s *scanResult) canDecode(depth int, location, coding string) bool {
	if depth < maxDecodeLayers {
		return true
	}
	s.failDecode("decode_depth_exceeded", location, coding)
	return false
}

func (s *scanResult) flag(anomaly string) {
	if !slices.Contains(s.anomalies, anomaly) {
		s.anomalies = append(s.anomalies, anomaly)
	}
}

func (s *scanResult) match(data []byte, location string) bool {
	if s.reason != "" {
		return true
	}
	for _, marker := range s.scanner.markers {
		if bytes.Contains(data, marker.value) {
			s.reason = blockMarker
			s.location = location
			s.markerLine = marker.line
			return true
		}
	}
	return false
}

var (
	errScanOversize  = errors.New("scan byte limit exceeded")
	errUnknownCoding = errors.New("unsupported content encoding")
)

func readScanBytes(r io.Reader, limit int64) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(r, limit+1))
	if int64(len(data)) > limit {
		return nil, errScanOversize
	}
	return data, err
}

func (s *scanResult) scanBody(
	data []byte,
	headers http.Header,
	depth int,
	location string,
) []byte {
	if s.match(data, location) {
		return data
	}
	for _, coding := range bodyCodings(headers) {
		if !s.canDecode(depth, location, coding) {
			break
		}
		depth++
		decoded, err := decodeBody(data, coding, s.decodedRemaining)
		s.decodedRemaining -= int64(len(decoded))
		if errors.Is(err, errScanOversize) {
			s.reason, s.location = blockOversize, location
			return nil
		}
		if err != nil {
			kind := "invalid_encoding"
			if errors.Is(err, errUnknownCoding) {
				kind = "unsupported_encoding"
			}
			s.failDecode(kind, location, coding)
			s.scanValue(decoded, depth, location)
			break
		}
		data = decoded
		if s.match(data, location) {
			return data
		}
	}
	mediaType, params, err := mime.ParseMediaType(headers.Get("Content-Type"))
	if err != nil && headers.Get("Content-Type") != "" {
		s.failDecode("invalid_content_type", location, "")
	}
	switch {
	case strings.HasPrefix(mediaType, "multipart/"):
		switch {
		case params["boundary"] == "":
			s.failDecode("malformed_multipart", location, "")
		case s.canDecode(depth, location, "multipart"):
			return s.scanMultipart(data, params["boundary"], depth+1)
		}
	case mediaType == "application/x-www-form-urlencoded":
		data = s.scanEscaped(data, depth, location, true)
	default:
		s.scanValue(data, depth, location)
	}
	if !utf8.Valid(data) {
		s.flag(anomalyUTF8)
	}
	return data
}

func bodyCodings(headers http.Header) []string {
	var codings []string
	for _, value := range headers.Values("Content-Encoding") {
		for coding := range strings.SplitSeq(value, ",") {
			coding = strings.TrimSpace(coding)
			if coding != "" && !strings.EqualFold(coding, "identity") {
				codings = append(codings, coding)
			}
		}
	}
	transfer := strings.TrimSpace(headers.Get("Content-Transfer-Encoding"))
	switch strings.ToLower(transfer) {
	case "", "7bit", "8bit", "binary":
	default:
		codings = append(codings, transfer)
	}
	slices.Reverse(codings)
	return codings
}

func decodeBody(data []byte, coding string, limit int64) ([]byte, error) {
	input := bytes.NewReader(data)
	var reader io.ReadCloser
	var err error
	switch strings.ToLower(coding) {
	case "gzip":
		reader, err = gzip.NewReader(input)
	case "deflate":
		reader, err = zlib.NewReader(input)
		if errors.Is(err, zlib.ErrHeader) {
			input.Reset(data)
			reader, err = flate.NewReader(input), nil
		}
	case "br":
		reader = io.NopCloser(brotli.NewReader(input))
	case "base64":
		reader = io.NopCloser(base64.NewDecoder(base64.StdEncoding, input))
	case "quoted-printable":
		reader = io.NopCloser(quotedprintable.NewReader(input))
	default:
		return nil, errUnknownCoding
	}
	if err != nil {
		return nil, err
	}
	defer reader.Close()
	return readScanBytes(reader, limit)
}

func (s *scanResult) scanMultipart(data []byte, boundary string, depth int) []byte {
	reader := multipart.NewReader(bytes.NewReader(data), boundary)
	limit := s.scanner.maxBodyBytes
	var joined []byte
	for s.reason == "" {
		part, err := reader.NextRawPart()
		if err != nil {
			if err != io.EOF {
				s.failDecode("malformed_multipart", "multipart_body", "")
			}
			break
		}
		headers := http.Header(part.Header)
		s.scanHeaders(headers, depth, "multipart_header")
		if s.reason != "" {
			break
		}
		payload, err := readScanBytes(part, limit)
		if errors.Is(err, errScanOversize) {
			s.reason, s.location = blockOversize, "multipart_body"
			break
		}
		if err != nil {
			s.failDecode("malformed_multipart", "multipart_body", "")
		}
		payload = s.scanBody(payload, headers, depth, "multipart_body")
		if partTypeMismatch(headers.Get("Content-Type"), payload) {
			s.flag(anomalyPartType)
		}
		if int64(len(payload)) > limit-int64(len(joined)) {
			s.reason, s.location = blockOversize, "multipart_body"
			break
		}
		joined = append(joined, payload...)
		if err != nil {
			break
		}
	}
	s.scanValue(joined, depth, "multipart_body")
	return joined
}

func partTypeMismatch(declared string, payload []byte) bool {
	mediaType, _, err := mime.ParseMediaType(declared)
	if err != nil || len(payload) == 0 || mediaType == "application/octet-stream" ||
		strings.HasPrefix(mediaType, "multipart/") {
		return false
	}
	detected, _, _ := strings.Cut(http.DetectContentType(payload), ";")
	switch {
	case strings.HasPrefix(mediaType, "text/"),
		mediaType == "application/json",
		strings.HasSuffix(mediaType, "+json"):
		return detected == "application/octet-stream" || !utf8.Valid(payload)
	case strings.HasPrefix(mediaType, "image/"),
		strings.HasPrefix(mediaType, "audio/"),
		strings.HasPrefix(mediaType, "video/"):
		return detected != "application/octet-stream" && detected != mediaType
	default:
		return false
	}
}

func (s *scanResult) scanHeaders(headers http.Header, depth int, location string) {
	for _, name := range slices.Sorted(maps.Keys(headers)) {
		s.scanValue([]byte(name), depth, location)
		for _, value := range headers[name] {
			s.scanEscaped([]byte(value), depth, location, false)
		}
		if s.reason != "" {
			return
		}
	}
}

func (s *scanResult) scanEscaped(data []byte, depth int, location string, form bool) []byte {
	for first := true; ; first = false {
		s.scanValue(data, depth, location)
		formPlus := form && first && bytes.IndexByte(data, '+') >= 0
		if s.reason != "" || bytes.IndexByte(data, '%') < 0 && !formPlus {
			return data
		}
		if depth == maxDecodeLayers && !formPlus && !hasPercentEscape(data) {
			return data
		}
		if !s.canDecode(depth, location, "percent-encoding") {
			return data
		}
		decoded, malformed := unescapeValue(data, form && first)
		if malformed && first && form {
			s.failDecode("malformed_percent_encoding", location, "")
		}
		if bytes.Equal(decoded, data) {
			return data
		}
		data = decoded
		depth++
	}
}

func hasPercentEscape(data []byte) bool {
	for i := 0; i+2 < len(data); i++ {
		if data[i] == '%' && isHexDigit(data[i+1]) && isHexDigit(data[i+2]) {
			return true
		}
	}
	return false
}

func unescapeValue(data []byte, plusAsSpace bool) ([]byte, bool) {
	decoded := make([]byte, 0, len(data))
	malformed := false
	for i := 0; i < len(data); i++ {
		switch data[i] {
		case '+':
			value := byte('+')
			if plusAsSpace {
				value = ' '
			}
			decoded = append(decoded, value)
		case '%':
			if i+2 < len(data) && isHexDigit(data[i+1]) && isHexDigit(data[i+2]) {
				var value [1]byte
				_, _ = hex.Decode(value[:], data[i+1:i+3])
				decoded = append(decoded, value[0])
				i += 2
				continue
			}
			malformed = true
			decoded = append(decoded, '%')
		default:
			decoded = append(decoded, data[i])
		}
	}
	return decoded, malformed
}

func (s *scanResult) scanValue(data []byte, depth int, location string) {
	if s.match(data, location) || len(s.scanner.markers) == 0 {
		return
	}
	for start, end := 0, 0; end < len(data); start = end + 1 {
		end = start
		for end < len(data) && isBase64Byte(data[end]) {
			end++
		}
		token := data[start:end]
		if len(token) < s.scanner.minimumMatch {
			continue
		}
		hexToken := token
		if len(token) > 2 && token[0] == '0' && (token[1] == 'x' || token[1] == 'X') {
			hexToken = token[2:]
		}
		if len(hexToken)%2 == 0 && hex.DecodedLen(len(hexToken)) >= s.scanner.minimumMatch &&
			slices.IndexFunc(hexToken, func(b byte) bool { return !isHexDigit(b) }) == -1 {
			if !s.canDecode(depth, location, "hex") {
				return
			}
			decoded := make([]byte, hex.DecodedLen(len(hexToken)))
			_, _ = hex.Decode(decoded, hexToken)
			s.scanValue(decoded, depth+1, location)
			if s.reason != "" {
				return
			}
		}
		encoding := rawBase64TokenEncoding(token)
		if encoding == nil {
			continue
		}
		size := encoding.DecodedLen(len(token))
		if len(token)%4 == 1 || size < s.scanner.minimumMatch {
			continue
		}
		if !s.canDecode(depth, location, "base64") {
			return
		}
		decoded := make([]byte, size)
		if n, err := encoding.Decode(decoded, token); err == nil {
			s.scanValue(decoded[:n], depth+1, location)
			if s.reason != "" {
				return
			}
		}
	}
}

func rawBase64TokenEncoding(token []byte) *base64.Encoding {
	if !bytes.ContainsAny(token, "-_") {
		return base64.RawStdEncoding
	}
	if bytes.ContainsAny(token, "+/") {
		return nil
	}
	return base64.RawURLEncoding
}

func isBase64Byte(b byte) bool {
	return 'A' <= b && b <= 'Z' || 'a' <= b && b <= 'z' || '0' <= b && b <= '9' ||
		b == '+' || b == '/' || b == '-' || b == '_'
}

func isHexDigit(b byte) bool {
	return '0' <= b && b <= '9' || 'a' <= b && b <= 'f' || 'A' <= b && b <= 'F'
}
