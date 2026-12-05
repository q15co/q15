package proxy

import (
	"bufio"
	"bytes"
	"compress/flate"
	"compress/gzip"
	"compress/zlib"
	"crypto/tls"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/iotest"

	"github.com/andybalholm/brotli"
	"github.com/elazarl/goproxy"
	"github.com/q15co/q15/libs/proxy-contract/policy"
)

const testMarker = "Q15TESTMARKER-1"

func TestBodyScanBlocksMarkedBodyAndForwardsCleanBody(t *testing.T) {
	var requests atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		_, _ = io.Copy(w, r.Body)
	}))
	t.Cleanup(upstream.Close)
	client := newProxyClient(t, startBodyScanProxy(t, 0))
	t.Cleanup(client.CloseIdleConnections)

	const cleanBody = "fixture="
	marked := newScanRequest(t, upstream.URL, strings.NewReader(cleanBody+testMarker))
	assertScanBlock(t, client, marked, blockMarker)
	if got := requests.Load(); got != 0 {
		t.Fatalf("upstream received %d marked requests", got)
	}

	clean := newScanRequest(t, upstream.URL, strings.NewReader(cleanBody))
	resp, err := client.Do(clean)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK || string(body) != cleanBody || err != nil {
		t.Fatalf("clean upload got %s, body %q, error %v", resp.Status, body, err)
	}
}

func TestBodyScanBlocksMarkersBeforeForwarding(t *testing.T) {
	var requests atomic.Int32
	upstream := httptest.NewTLSServer(
		http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			requests.Add(1)
			_, _ = io.WriteString(w, "ok")
		}),
	)
	t.Cleanup(upstream.Close)
	previousTransport := http.DefaultTransport
	http.DefaultTransport = upstream.Client().Transport
	t.Cleanup(func() { http.DefaultTransport = previousTransport })
	server := startBodyScanProxy(t, 0)
	client := newMITMProxyClient(t, server)
	t.Cleanup(client.CloseIdleConnections)
	marker := []byte(testMarker)
	payload := bytes.Repeat([]byte("fixture="+testMarker+"\n"), 256)
	hexMarker := []byte(hex.EncodeToString(marker))
	var gzipBody, deflateBody, rawDeflateBody, brotliBody, nested, layered bytes.Buffer
	writeScanFixture(t, gzip.NewWriter(&gzipBody), payload)
	writeScanFixture(t, zlib.NewWriter(&deflateBody), payload)
	rawDeflate, err := flate.NewWriter(&rawDeflateBody, flate.DefaultCompression)
	if err != nil {
		t.Fatal(err)
	}
	writeScanFixture(t, rawDeflate, payload)
	writeScanFixture(t, brotli.NewWriter(&brotliBody), payload)
	writeScanFixture(t, gzip.NewWriter(&nested), bytes.Repeat(hexMarker, 256))
	writeScanFixture(t, brotli.NewWriter(&layered), nested.Bytes())
	for name, compressed := range map[string][]byte{
		"gzip": gzipBody.Bytes(), "deflate": deflateBody.Bytes(), "raw-deflate": rawDeflateBody.Bytes(),
		"Brotli": brotliBody.Bytes(), "nested": nested.Bytes(), "three-layers": layered.Bytes(),
	} {
		if bytes.Contains(compressed, marker) || bytes.Contains(compressed, hexMarker) {
			t.Fatalf("%s fixture exposes the marker without decompression", name)
		}
	}
	split, splitType := scanMultipartFixture(t, nil, "Q15TEST", "MARKER-1")
	partHeader, partHeaderType := scanMultipartFixture(
		t,
		textproto.MIMEHeader{"X-Test": {testMarker}},
		"clean",
	)
	transferEncoded, transferType := scanMultipartFixture(
		t,
		textproto.MIMEHeader{"Content-Transfer-Encoding": {"base64"}},
		"UTE1VEVT\r\nVE1BUktFUi0x",
	)
	for _, tt := range []struct {
		name, encoding, contentType, target, header string
		body                                        []byte
	}{
		{name: "literal", body: marker},
		{name: "gzip", encoding: "gzip", body: gzipBody.Bytes()},
		{name: "deflate", encoding: "deflate", body: deflateBody.Bytes()},
		{name: "raw-deflate", encoding: "deflate", body: rawDeflateBody.Bytes()},
		{name: "Brotli", encoding: "br", body: brotliBody.Bytes()},
		{name: "form", contentType: "application/x-www-form-urlencoded", body: []byte("value=%5115TESTMARKER-1")},
		{name: "base64", body: []byte(`{"value":"` + base64.StdEncoding.EncodeToString(marker) + `"}`)},
		{name: "base64-url", body: []byte(base64.RawURLEncoding.EncodeToString(append([]byte{0xff}, marker...)))},
		{name: "hex", body: []byte("0x" + hex.EncodeToString(marker))},
		{name: "nested", encoding: "gzip", body: nested.Bytes()},
		{name: "three-layers", encoding: "gzip, br", body: layered.Bytes()},
		{name: "multipart-split", contentType: splitType, body: split},
		{name: "multipart-header", contentType: partHeaderType, body: partHeader},
		{name: "multipart-transfer-encoding", contentType: transferType, body: transferEncoded},
		{name: "query", target: "?value=%5115TESTMARKER-1&bad=%xx"},
		{name: "path", target: "/%5115TESTMARKER-1"},
		{name: "header", header: testMarker},
		{name: "percent-encoded-header", header: "%5115TESTMARKER-1"},
		{name: "form-with-unknown-coding", encoding: "unrecognized", contentType: "application/x-www-form-urlencoded", body: []byte("value=%5115TESTMARKER-1")},
		{name: "after-64-KiB", body: append(bytes.Repeat([]byte{'a'}, 64<<10), marker...)},
	} {
		t.Run(tt.name, func(t *testing.T) {
			req := newScanRequest(t, upstream.URL+tt.target, bytes.NewReader(tt.body))
			if tt.encoding != "" {
				req.Header.Set("Content-Encoding", tt.encoding)
			}
			if tt.contentType != "" {
				req.Header.Set("Content-Type", tt.contentType)
			}
			if tt.header != "" {
				req.Header.Set("X-Test", tt.header)
			}
			assertScanBlock(t, client, req, blockMarker)
		})
	}
	if got := requests.Load(); got != 0 {
		t.Fatalf("upstream received %d blocked requests", got)
	}
	t.Run("gzip-without-content-encoding", func(t *testing.T) {
		req := newScanRequest(t, upstream.URL, bytes.NewReader(gzipBody.Bytes()))
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK || requests.Load() != 1 {
			t.Fatalf(
				"unlabeled binary body got %s, upstream requests = %d",
				resp.Status,
				requests.Load(),
			)
		}
	})
}

func TestBodyScanRunsAfterRequestMutation(t *testing.T) {
	log := captureScanLog(t)
	upstream := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("upstream received a request with an injected marker")
	}))
	t.Cleanup(upstream.Close)
	host, _ := targetHostPort(t, upstream.Listener.Addr())
	server, err := startTestProxy(t.Context(), t, Config{
		Egress: policy.Egress{MarkersFile: scanMarkerFile(t)},
		Rules: []Rule{
			{MatchHosts: []string{host}, SetHeader: map[string]string{"X-Test": testMarker}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	client := newProxyClient(t, server)
	t.Cleanup(client.CloseIdleConnections)
	assertScanBlock(t, client, newScanRequest(t, upstream.URL, nil), blockMarker)
	entry := log.take()
	if !strings.Contains(entry, `"marker_line":3`) || strings.Contains(entry, testMarker) {
		t.Fatal("egress decision must identify the marker file line without including its contents")
	}
}

func TestBodyScanForwardsCleanUploadsAndLogsAnomalies(t *testing.T) {
	log := captureScanLog(t)
	badMultipart, badMultipartType := scanMultipartFixture(
		t,
		textproto.MIMEHeader{"Content-Type": {"image/png"}},
		"plain text",
	)
	uploads := map[string][]byte{
		"/binary":    bytes.Repeat([]byte{0xff, 0x00, 0x01, 0x02}, 2<<20),
		"/chunked":   []byte(strings.ToLower(testMarker)),
		"/multipart": badMultipart,
	}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		want := uploads[r.URL.Path]
		if err != nil || !bytes.Equal(body, want) || r.ContentLength != int64(len(want)) {
			t.Errorf(
				"upstream %s got %d bytes with length %d and error %v, want %d unchanged bytes",
				r.URL.Path,
				len(body),
				r.ContentLength,
				err,
				len(want),
			)
		}
		w.Header().Set(egressBlockHeader, blockMarker)
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(upstream.Close)
	client := newProxyClient(t, startBodyScanProxy(t, 0))
	t.Cleanup(client.CloseIdleConnections)
	for _, tt := range []struct{ path, contentType, anomaly string }{
		{path: "/binary", anomaly: anomalyUTF8},
		{path: "/chunked"},
		{path: "/multipart", contentType: badMultipartType, anomaly: anomalyPartType},
	} {
		t.Run(tt.path[1:], func(t *testing.T) {
			var body io.Reader = bytes.NewReader(uploads[tt.path])
			if tt.path == "/chunked" {
				body = io.NopCloser(body)
			}
			req := newScanRequest(t, upstream.URL+tt.path, body)
			if tt.contentType != "" {
				req.Header.Set("Content-Type", tt.contentType)
			}
			resp, err := client.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			if resp.StatusCode != http.StatusNoContent || resp.Header.Get(egressBlockHeader) != "" {
				t.Fatalf("clean upload got %s, headers %v", resp.Status, resp.Header)
			}
			if tt.anomaly != "" &&
				!strings.Contains(
					log.take(),
					`"action":"allow","rule":"","anomalies":["`+tt.anomaly+`"]`,
				) {
				t.Fatalf("egress decision missing anomaly %q", tt.anomaly)
			}
		})
	}
}

func TestBodyScanRefusesIncompleteInspection(t *testing.T) {
	log := captureScanLog(t)
	upstream := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("upstream received a request that could not be inspected")
	}))
	t.Cleanup(upstream.Close)
	client := newProxyClient(t, startBodyScanProxy(t, 0))
	t.Cleanup(client.CloseIdleConnections)
	deepBody := []byte("clean")
	deepBase64, deepHex := testMarker, testMarker
	for range maxDecodeLayers + 1 {
		var encoded bytes.Buffer
		writeScanFixture(t, gzip.NewWriter(&encoded), deepBody)
		deepBody = encoded.Bytes()
		deepBase64 = base64.StdEncoding.EncodeToString([]byte(deepBase64))
		deepHex = hex.EncodeToString([]byte(deepHex))
	}
	var corrupt bytes.Buffer
	writeScanFixture(t, gzip.NewWriter(&corrupt), []byte("clean"))
	corruptBody := corrupt.Bytes()
	corruptBody[len(corruptBody)-8] ^= 1
	for _, tt := range []struct {
		name, target, failure, coding string
		headers                       http.Header
		body                          []byte
	}{
		{
			name: "corrupt-gzip", failure: "invalid_encoding", coding: "gzip",
			headers: http.Header{"Content-Encoding": {"gzip"}}, body: corruptBody,
		},
		{
			name: "unknown-coding", failure: "unsupported_encoding", coding: "zstd",
			headers: http.Header{"Content-Encoding": {"zstd"}}, body: []byte("clean"),
		},
		{
			name: "four-codings", failure: "decode_depth_exceeded", coding: "gzip",
			headers: http.Header{"Content-Encoding": {"gzip, gzip, gzip, gzip"}}, body: deepBody,
		},
		{
			name: "four-base64-encodings", failure: "decode_depth_exceeded", coding: "base64",
			body: []byte(deepBase64),
		},
		{
			name: "four-hex-encodings", failure: "decode_depth_exceeded", coding: "hex",
			body: []byte(deepHex),
		},
		{
			name: "malformed-multipart", failure: "malformed_multipart",
			headers: http.Header{"Content-Type": {"multipart/form-data; boundary=example"}},
			body:    []byte("--example\r\nX-Test: part\r\n\r\nclean"),
		},
		{
			name: "four-query-encodings", failure: "decode_depth_exceeded",
			target: "/?value=%25252541",
		},
		{
			name: "four-header-encodings", failure: "decode_depth_exceeded", coding: "percent-encoding",
			headers: http.Header{"X-Test": {"%25252551" + testMarker[1:]}},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			req := newScanRequest(t, upstream.URL+tt.target, bytes.NewReader(tt.body))
			if len(tt.body) == 0 {
				req.Method = http.MethodGet
			}
			if tt.headers != nil {
				req.Header = tt.headers
			}
			assertScanBlock(t, client, req, blockUnreadable)
			entry := log.take()
			if !strings.Contains(entry, `"inspection_failure":"`+tt.failure+`"`) ||
				tt.coding != "" && !strings.Contains(entry, `"content_coding":"`+tt.coding+`"`) {
				t.Fatalf(
					"egress decision missing inspection failure %q or coding %q",
					tt.failure,
					tt.coding,
				)
			}
		})
	}
}

func TestBodyScanScansWebSocketHandshake(t *testing.T) {
	const key = "dGhlIHNhbXBsZSBub25jZQ=="
	const accept = "s3pPLMBiTxaQ9kYGzzhZRbK+xOo="
	log := captureScanLog(t)
	var requests atomic.Int32
	upstream := httptest.NewTLSServer(
		http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			requests.Add(1)
			if r.Method != http.MethodGet || r.Header.Get("Upgrade") != "websocket" ||
				r.Header.Get("Sec-WebSocket-Key") != key {
				t.Errorf("upstream received an invalid WebSocket handshake")
			}
			w.Header().Set("Connection", "Upgrade")
			w.Header().Set("Upgrade", "websocket")
			w.Header().Set("Sec-WebSocket-Accept", accept)
			w.WriteHeader(http.StatusSwitchingProtocols)
		}),
	)
	t.Cleanup(upstream.Close)
	previousTransport := http.DefaultTransport
	http.DefaultTransport = upstream.Client().Transport
	t.Cleanup(func() { http.DefaultTransport = previousTransport })
	client := newMITMProxyClient(t, startBodyScanProxy(t, 0))
	t.Cleanup(client.CloseIdleConnections)
	handshake, err := http.NewRequestWithContext(t.Context(), http.MethodGet, upstream.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	handshake.Header.Set("Connection", "keep-alive, Upgrade")
	handshake.Header.Set("Upgrade", "websocket")
	handshake.Header.Set("Sec-WebSocket-Key", key)
	handshake.Header.Set("Sec-WebSocket-Version", "13")
	t.Run("forwarded-with-advisory", func(t *testing.T) {
		resp, err := client.Do(handshake.Clone(t.Context()))
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusSwitchingProtocols ||
			resp.Header.Get("Sec-WebSocket-Accept") != accept ||
			resp.Header.Get(egressBlockHeader) != "" {
			t.Fatalf("clean handshake got %s, headers %v", resp.Status, resp.Header)
		}
		if !strings.Contains(
			log.take(),
			`"action":"allow","rule":"","anomalies":["protocol_upgrade"]`,
		) {
			t.Fatal("allowed handshake missing advisory protocol_upgrade anomaly")
		}
	})
	t.Run("marker-in-header", func(t *testing.T) {
		req := handshake.Clone(t.Context())
		req.Header.Set("X-Test", testMarker)
		assertScanBlock(t, client, req, blockMarker)
		if !strings.Contains(log.take(), `"reason":"marker","location":"header"`) {
			t.Fatal("egress decision missing handshake header match")
		}
	})
	t.Run("marker-in-method", func(t *testing.T) {
		req := handshake.Clone(t.Context())
		req.Method = testMarker
		assertScanBlock(t, client, req, blockMarker)
		entry := log.take()
		if !strings.Contains(entry, `"location":"method"`) || strings.Contains(entry, testMarker) {
			t.Fatal("egress decision must identify the method match without logging its value")
		}
	})
	if got := requests.Load(); got != 1 {
		t.Fatalf("upstream received %d handshakes, want the one clean handshake", got)
	}
}

func TestBodyScanBlocksOversizeAndUnreadableBodies(t *testing.T) {
	const limit = 1024
	upstream := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("upstream received a blocked request")
	}))
	t.Cleanup(upstream.Close)
	server := startBodyScanProxy(t, limit)
	client := newProxyClient(t, server)
	t.Cleanup(client.CloseIdleConnections)
	t.Run("cap-plus-one", func(t *testing.T) {
		req := newScanRequest(t, upstream.URL, bytes.NewReader(make([]byte, limit+1)))
		assertScanBlock(t, client, req, blockOversize)
	})
	t.Run("gzip-expansion", func(t *testing.T) {
		var compressed bytes.Buffer
		writeScanFixture(t, gzip.NewWriter(&compressed), make([]byte, limit*32))
		req := newScanRequest(t, upstream.URL, &compressed)
		req.Header.Set("Content-Encoding", "gzip")
		assertScanBlock(t, client, req, blockOversize)
	})
	t.Run("cumulative-decode-expansion", func(t *testing.T) {
		var inner, outer bytes.Buffer
		writeScanFixture(t, gzip.NewWriter(&inner), make([]byte, limit-1))
		writeScanFixture(t, gzip.NewWriter(&outer), inner.Bytes())
		req := newScanRequest(t, upstream.URL, &outer)
		req.Header.Set("Content-Encoding", "gzip, gzip")
		assertScanBlock(t, client, req, blockOversize)
	})
	t.Run("unreadable", func(t *testing.T) {
		req := newScanRequest(t, upstream.URL, iotest.ErrReader(errors.New("test read failure")))
		_, resp := server.handleRequest(req, &goproxy.ProxyCtx{Req: req})
		assertScanBlockResponse(t, resp, blockUnreadable)
	})
	t.Run("request-metadata", func(t *testing.T) {
		req := newScanRequest(t, upstream.URL, nil)
		req.Header.Set("X-Test", strings.Repeat("a", http.DefaultMaxHeaderBytes))
		_, resp := server.handleRequest(req, &goproxy.ProxyCtx{Req: req})
		assertScanBlockResponse(t, resp, blockOversize)
	})
}

func TestBodyScanStopsReadingOversizeMITMUpload(t *testing.T) {
	const limit = 1024
	server := startBodyScanProxy(t, limit)
	const host = "example.test"
	conn, _, connect := connectThroughProxy(t, server, host+":443", "")
	if connect.StatusCode != http.StatusOK {
		t.Fatalf("CONNECT = %s", connect.Status)
	}
	client := newMITMProxyClient(t, server)
	config := client.Transport.(*http.Transport).TLSClientConfig.Clone()
	config.ServerName = host
	tlsConn := tls.Client(conn, config)
	if _, err := fmt.Fprintf(tlsConn, "POST / HTTP/1.1\r\nHost: %s\r\nTransfer-Encoding: chunked\r\n\r\n%x\r\n", host, limit*32); err != nil {
		t.Fatal(err)
	}
	if _, err := tlsConn.Write(make([]byte, limit+1)); err != nil {
		t.Fatal(err)
	}
	reader := bufio.NewReader(tlsConn)
	resp, err := http.ReadResponse(reader, &http.Request{Method: http.MethodPost})
	if err != nil {
		t.Fatal(err)
	}
	assertScanBlockResponse(t, resp, blockOversize)
	if _, err := reader.ReadByte(); err != io.EOF {
		t.Fatalf("connection stayed open after rejecting the unfinished upload: %v", err)
	}
}

func TestBodyScanStreamsLargeResponses(t *testing.T) {
	const size = 40 << 20
	continueResponse := make(chan struct{})
	chunk := make([]byte, 64<<10)
	copy(chunk, testMarker)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", strconv.Itoa(size))
		if _, err := w.Write(chunk); err != nil {
			return
		}
		if err := http.NewResponseController(w).Flush(); err != nil {
			return
		}
		select {
		case <-continueResponse:
		case <-r.Context().Done():
			return
		}
		for sent := len(chunk); sent < size; sent += len(chunk) {
			if _, err := w.Write(chunk); err != nil {
				return
			}
		}
	}))
	t.Cleanup(upstream.Close)
	var release sync.Once
	defer release.Do(func() { close(continueResponse) })
	client := newProxyClient(t, startBodyScanProxy(t, 0))
	t.Cleanup(client.CloseIdleConnections)
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	resp, err := client.Get(upstream.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	first := make([]byte, len(testMarker))
	if _, err := io.ReadFull(resp.Body, first); err != nil || string(first) != testMarker {
		t.Fatalf("read first bytes before releasing response: %q, %v", first, err)
	}
	release.Do(func() { close(continueResponse) })
	rest, err := io.Copy(io.Discard, resp.Body)
	runtime.ReadMemStats(&after)
	if resp.StatusCode != http.StatusOK || rest+int64(len(first)) != size || err != nil {
		t.Fatalf("response %s, copied %d bytes after prefix, error %v", resp.Status, rest, err)
	}
	allocated := after.TotalAlloc - before.TotalAlloc
	if allocated > size/2 {
		t.Fatalf("streaming %d-byte response allocated %d bytes", size, allocated)
	}
	t.Logf("streamed %d bytes with %d bytes allocated during the transfer", size, allocated)
}

func TestBodyScanLogsWhenMarkerFileIsOmitted(t *testing.T) {
	log := captureScanLog(t)
	if _, err := startTestProxy(t.Context(), t, Config{}); err != nil {
		t.Fatal(err)
	}
	entry := log.take()
	if !strings.Contains(entry, `"msg":"no egress marker file configured"`) ||
		strings.Contains(entry, `"markers_file":`) {
		t.Fatalf("unexpected marker startup log: %s", entry)
	}
}

func TestBodyScanLogsEmptyMarkerFileAtStartup(t *testing.T) {
	log := captureScanLog(t)
	path := filepath.Join(t.TempDir(), "markers.txt")
	if err := os.WriteFile(path, []byte("# one marker per line\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := startTestProxy(t.Context(), t, Config{
		Egress: policy.Egress{MarkersFile: path},
	}); err != nil {
		t.Fatal(err)
	}
	var entry struct {
		Message     string `json:"msg"`
		MarkersFile string `json:"markers_file"`
		MarkerCount int    `json:"marker_count"`
	}
	entry.MarkerCount = -1
	if err := json.Unmarshal([]byte(log.take()), &entry); err != nil {
		t.Fatalf("expected one startup log entry: %v", err)
	}
	if entry.Message != "proxy egress markers loaded" || entry.MarkersFile != path ||
		entry.MarkerCount != 0 {
		t.Fatalf("unexpected marker startup log: %+v", entry)
	}
}

func TestBodyScanRejectsUnreadableMarkerFileAtStartup(t *testing.T) {
	dir := t.TempDir()
	for _, path := range []string{filepath.Join(dir, "missing.txt"), dir} {
		_, err := startTestProxy(t.Context(), t, Config{Egress: policy.Egress{MarkersFile: path}})
		if err == nil || !strings.Contains(err.Error(), "load egress markers") ||
			!strings.Contains(err.Error(), path) {
			t.Fatalf("startup with marker path %q returned %v", path, err)
		}
	}
}

type scanLog struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func captureScanLog(t *testing.T) *scanLog {
	t.Helper()
	log := &scanLog{}
	previousLogger := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(log, nil)))
	t.Cleanup(func() { slog.SetDefault(previousLogger) })
	return log
}

func (l *scanLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

func (l *scanLog) take() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := l.buf.String()
	l.buf.Reset()
	return out
}

func scanMarkerFile(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "markers.txt")
	if err := os.WriteFile(path, []byte("  # test markers\r\n\r\n"+testMarker+"\r\nQ15TESTMARKER-2\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func startBodyScanProxy(t *testing.T, limit int64) *Server {
	t.Helper()
	server, err := startTestProxy(t.Context(), t, Config{
		Egress: policy.Egress{MarkersFile: scanMarkerFile(t), MaxBodyBytes: limit},
	})
	if err != nil {
		t.Fatal(err)
	}
	return server
}

func newScanRequest(t *testing.T, url string, body io.Reader) *http.Request {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, url, body)
	if err != nil {
		t.Fatal(err)
	}
	return req
}

func assertScanBlock(t *testing.T, client *http.Client, req *http.Request, reason string) {
	t.Helper()
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	assertScanBlockResponse(t, resp, reason)
}

func assertScanBlockResponse(t *testing.T, resp *http.Response, reason string) {
	t.Helper()
	if resp == nil {
		t.Fatal("request was not blocked")
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusForbidden || resp.Header.Get(egressBlockHeader) != reason ||
		string(body) != "q15-proxy blocked the request: "+reason+"\n" || err != nil {
		t.Fatalf(
			"response = %s, headers = %v, body = %q, error = %v",
			resp.Status,
			resp.Header,
			body,
			err,
		)
	}
}

func writeScanFixture(t *testing.T, writer io.WriteCloser, payload []byte) {
	t.Helper()
	if _, err := writer.Write(payload); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
}

func scanMultipartFixture(
	t *testing.T,
	headers textproto.MIMEHeader,
	payloads ...string,
) ([]byte, string) {
	t.Helper()
	var buf bytes.Buffer
	writer := multipart.NewWriter(&buf)
	for _, payload := range payloads {
		part, err := writer.CreatePart(headers)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(part, payload); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes(), writer.FormDataContentType()
}
