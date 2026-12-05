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
)

type bodyScanner struct {
	markers      [][]byte
	minimumMatch int
	maxBodyBytes int64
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
	for line := range bytes.SplitSeq(data, []byte{'\n'}) {
		line = bytes.TrimSuffix(line, []byte{'\r'})
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) == 0 || trimmed[0] == '#' {
			continue
		}
		scanner.markers = append(scanner.markers, line)
		if scanner.minimumMatch == 0 || len(line) < scanner.minimumMatch {
			scanner.minimumMatch = len(line)
		}
	}
	return scanner, nil
}

type scanResult struct {
	scanner        bodyScanner
	reason         string
	location       string
	marker         string
	anomalies      []string
	bodyIncomplete bool
}

func (s bodyScanner) scan(req *http.Request) scanResult {
	scan := scanResult{scanner: s}
	if req.Body != nil && req.Body != http.NoBody {
		body, err := readScanBytes(req.Body, s.maxBodyBytes)
		switch {
		case errors.Is(err, errScanOversize):
			scan.reason = blockOversize
		case err != nil:
			scan.reason = blockUnreadable
		}
		if err != nil {
			scan.location = "body"
			scan.bodyIncomplete = true
			return scan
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
		scan.scanBody(body, req.Header, 0, s.maxBodyBytes, "body")
	}
	scan.scanForm([]byte(req.URL.RawQuery), 0, "query")
	scan.scanValue([]byte(req.Host), 0, "header")
	scan.scanHeaders(req.Header, 0, "header", false)
	scan.scanHeaders(req.Trailer, 0, "trailer", false)
	return scan
}

func (s *scanResult) logAttrs() []slog.Attr {
	var attrs []slog.Attr
	if len(s.anomalies) != 0 {
		attrs = append(attrs, slog.Any("anomalies", s.anomalies))
	}
	if s.reason != "" {
		attrs = append(attrs, slog.String("reason", s.reason), slog.String("location", s.location))
	}
	if s.marker != "" {
		attrs = append(attrs, slog.String("marker", s.marker))
	}
	return attrs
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
		if bytes.Contains(data, marker) {
			s.reason = blockMarker
			s.location = location
			s.marker = string(marker)
			return true
		}
	}
	return false
}

var errScanOversize = errors.New("scan byte limit exceeded")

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
	limit int64,
	location string,
) []byte {
	if s.match(data, location) {
		return data
	}
	for _, coding := range bodyCodings(headers) {
		if depth == maxDecodeLayers {
			s.flag(anomalyDecode)
			return data
		}
		depth++
		decoded, err := decodeBody(data, coding, limit)
		if errors.Is(err, errScanOversize) {
			s.reason, s.location = blockOversize, location
			return nil
		}
		if err != nil {
			s.flag(anomalyDecode)
			s.scanValue(decoded, depth, location)
			s.scanValue(data, depth, location)
			return data
		}
		data = decoded
		if s.match(data, location) {
			return data
		}
	}
	mediaType, params, err := mime.ParseMediaType(headers.Get("Content-Type"))
	if err != nil && headers.Get("Content-Type") != "" {
		s.flag(anomalyDecode)
	}
	switch {
	case strings.HasPrefix(mediaType, "multipart/"):
		if depth < maxDecodeLayers && params["boundary"] != "" {
			return s.scanMultipart(data, params["boundary"], depth+1, limit)
		}
		s.flag(anomalyDecode)
	case mediaType == "application/x-www-form-urlencoded":
		data = s.scanForm(data, depth, location)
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
			coding = strings.ToLower(strings.TrimSpace(coding))
			if coding != "" && coding != "identity" {
				codings = append(codings, coding)
			}
		}
	}
	switch transfer := strings.ToLower(strings.TrimSpace(headers.Get("Content-Transfer-Encoding"))); transfer {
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
	switch coding {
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
		return nil, fmt.Errorf("unsupported content encoding")
	}
	if err != nil {
		return nil, err
	}
	defer reader.Close()
	return readScanBytes(reader, limit)
}

func (s *scanResult) scanMultipart(data []byte, boundary string, depth int, limit int64) []byte {
	reader := multipart.NewReader(bytes.NewReader(data), boundary)
	var joined []byte
	for s.reason == "" {
		part, err := reader.NextRawPart()
		if err != nil {
			if err != io.EOF {
				s.flag(anomalyDecode)
			}
			break
		}
		headers := http.Header(part.Header)
		s.scanHeaders(headers, depth, "multipart_header", true)
		if s.reason != "" {
			break
		}
		payload, err := readScanBytes(part, limit)
		if errors.Is(err, errScanOversize) {
			s.reason, s.location = blockOversize, "multipart_body"
			break
		}
		if err != nil {
			s.flag(anomalyDecode)
		}
		payload = s.scanBody(payload, headers, depth, limit, "multipart_body")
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

func (s *scanResult) scanHeaders(
	headers http.Header,
	depth int,
	location string,
	includeNames bool,
) {
	for _, name := range slices.Sorted(maps.Keys(headers)) {
		if includeNames {
			s.scanValue([]byte(name), depth, location)
		}
		for _, value := range headers[name] {
			s.scanValue([]byte(value), depth, location)
		}
		if s.reason != "" {
			return
		}
	}
}

func (s *scanResult) scanForm(data []byte, depth int, location string) []byte {
	first := true
	for {
		s.scanValue(data, depth, location)
		if s.reason != "" || depth == maxDecodeLayers || !bytes.ContainsAny(data, "%+") {
			return data
		}
		decoded, malformed := unescapeForm(data)
		if malformed && first {
			s.flag(anomalyDecode)
		}
		if bytes.Equal(decoded, data) {
			return data
		}
		data = decoded
		depth++
		first = false
	}
}

func unescapeForm(data []byte) ([]byte, bool) {
	decoded := make([]byte, 0, len(data))
	malformed := false
	for i := 0; i < len(data); i++ {
		switch data[i] {
		case '+':
			decoded = append(decoded, ' ')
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
	if s.match(data, location) || depth == maxDecodeLayers || len(s.scanner.markers) == 0 {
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
			decoded := make([]byte, hex.DecodedLen(len(hexToken)))
			_, _ = hex.Decode(decoded, hexToken)
			s.scanValue(decoded, depth+1, location)
			if s.reason != "" {
				return
			}
		}
		encoding := base64.RawStdEncoding
		if bytes.ContainsAny(token, "-_") {
			encoding = base64.RawURLEncoding
		}
		size := encoding.DecodedLen(len(token))
		if len(token)%4 == 1 || size < s.scanner.minimumMatch {
			continue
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

func isBase64Byte(b byte) bool {
	return 'A' <= b && b <= 'Z' || 'a' <= b && b <= 'z' || '0' <= b && b <= '9' ||
		b == '+' || b == '/' || b == '-' || b == '_'
}

func isHexDigit(b byte) bool {
	return '0' <= b && b <= '9' || 'a' <= b && b <= 'f' || 'A' <= b && b <= 'F'
}
