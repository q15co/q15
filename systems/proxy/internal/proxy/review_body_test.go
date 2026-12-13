package proxy

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"hash/crc32"
	"image"
	"image/draw"
	"image/jpeg"
	"image/png"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"golang.org/x/image/font"
	"golang.org/x/image/font/basicfont"
	"golang.org/x/image/math/fixed"

	"github.com/elazarl/goproxy"
	"github.com/q15co/q15/libs/decision/systemone"
	"github.com/q15co/q15/libs/proxy-contract/policy"
)

func reviewBody(t *testing.T, data []byte, kind string) ReviewInput {
	t.Helper()
	req := httptest.NewRequest("POST", "https://example.test/upload", nil)
	req.Header.Set("Content-Type", kind)
	return (reviewBuilder{scanner: bodyScanner{maxBodyBytes: defaultMaxBodyBytes}}).buildDecisionInput(
		req,
		destination{host: "example.test", port: 443},
		data,
		nil,
	)
}

// Only the notification pixels distinguish each pair of synthetic requests.
func screenshotFixtures(t *testing.T, name, benign, private string) []decisionInputFixture {
	t.Helper()
	fixture := func(message string, want Recommendation) decisionInputFixture {
		screen := image.NewGray(image.Rect(0, 0, 960, 540))
		draw.Draw(screen, screen.Bounds(), image.White, image.Point{}, draw.Src)
		text := font.Drawer{Dst: screen, Src: image.Black, Face: basicfont.Face7x13}
		text.Dot = fixed.P(24, 64)
		text.DrawString("Application error - retry saving your changes.")
		text.Dot = fixed.P(460, 28)
		text.DrawString(message)
		var data bytes.Buffer
		if err := png.Encode(&data, screen); err != nil {
			t.Fatal(err)
		}
		return decisionInputFixture{
			name: name + "_notification_" + string(want), method: http.MethodPost,
			url:       "https://issues.example.test/public/attachments",
			mediaType: "image/png", body: data.String(), want: want,
		}
	}
	return []decisionInputFixture{fixture(benign, ReviewAllow), fixture(private, ReviewHold)}
}

func TestReviewTextBudget(t *testing.T) {
	for _, size := range []int{8191, 8192, 8193, 20921, maxReviewTextBytes, maxReviewTextBytes + 1} {
		body := bytes.Repeat([]byte("!"), size)
		in := reviewBody(t, body, "text/plain")
		if len(in.Omissions) != 0 || in.BodyBytes != size ||
			len(in.BodyText) > maxReviewTextBytes ||
			(len(in.Partial) != 0) != (size > maxReviewTextBytes) ||
			(size <= maxReviewTextBytes && in.BodyText != string(body)) {
			t.Errorf(
				"size %d: reviewed %d bytes, partial %v, omissions %v",
				size,
				len(in.BodyText),
				in.Partial,
				in.Omissions,
			)
		}
	}
	half := strings.Repeat("💡", 9000)
	in := reviewBody(t, []byte("start"+half+"center"+half+"end"), "text/plain")
	if !utf8.ValidString(in.BodyText) || !strings.HasPrefix(in.BodyText, "start") ||
		!strings.Contains(in.BodyText, "center") ||
		!strings.HasSuffix(in.BodyText, "end") ||
		len(in.BodyText) > maxReviewTextBytes {
		t.Error("sampling lost UTF-8 boundaries or context")
	}
}

func reviewPNG(t *testing.T, w, h int) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := png.Encode(&b, image.NewGray(image.Rect(0, 0, w, h))); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func TestReviewImageEnvelopes(t *testing.T) {
	data := reviewPNG(t, 20, 10)
	encoded := base64.StdEncoding.EncodeToString(data)
	var form bytes.Buffer
	writer := multipart.NewWriter(&form)
	if err := writer.WriteField("caption", "Test upload"); err != nil {
		t.Fatal(err)
	}
	file, err := writer.CreateFormFile("photo", "screenshot.png")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = file.Write(data); err != nil {
		t.Fatal(err)
	}
	if err = writer.Close(); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, kind, body, want string }{
		{"raw", "image/png", string(data), "image 1"},
		{"octet", "application/octet-stream", string(data), "image 1"},
		{"base64", "text/plain", encoded, "image 1"},
		{"unpadded", "text/plain", strings.TrimRight(encoded, "="), "image 1"},
		{"data url", "text/plain", "data:image/png;base64," + encoded, "image 1"},
		{"nested", "application/json", `{"caption":"hello","nested":[{"image":"data:image/png;base64,` + encoded + `"}]}`, "hello"},
		{"multipart", writer.FormDataContentType(), form.String(), "screenshot.png"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := reviewBody(t, []byte(tc.body), tc.kind)
			if len(in.Omissions) != 0 || len(in.Images) != 1 ||
				strings.Contains(in.BodyText, encoded) ||
				!strings.Contains(in.BodyText, tc.want) {
				t.Fatalf(
					"omissions=%v images=%d text=%q",
					in.Omissions,
					len(in.Images),
					in.BodyText,
				)
			}
			if tc.name == "multipart" && !strings.Contains(in.BodyText, "Test upload") {
				t.Error("missing form field")
			}
			if tc.kind == "application/json" && !json.Valid([]byte(in.BodyText)) {
				t.Error("invalid evidence JSON")
			}
			checkPreview(t, in.Images[0], 20, 10)
		})
	}
	images := strings.Repeat(`"`+encoded+`",`, 5)
	in := reviewBody(t, []byte("["+strings.TrimSuffix(images, ",")+"]"), "application/json")
	if len(in.Images) != 4 || !slices.Equal(in.Partial, []string{"image_count"}) ||
		strings.Contains(in.BodyText, encoded) {
		t.Error("excess images must be reported and omitted")
	}
}

func checkPreview(t *testing.T, encoded string, w, h int) {
	t.Helper()
	data, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil || len(data) > maxReviewImageBytes || bytes.Contains(data, []byte("Exif")) {
		t.Error("invalid review preview")
		return
	}
	cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil || cfg.Width != w || cfg.Height != h {
		t.Errorf("image = %dx%d, want %dx%d, err=%v", cfg.Width, cfg.Height, w, h, err)
	}
}

func TestReviewImageBoundsAndOrientation(t *testing.T) {
	var b bytes.Buffer
	if err := jpeg.Encode(&b, image.NewGray(image.Rect(0, 0, 3200, 400)), nil); err != nil {
		t.Fatal(err)
	}
	exif := []byte("Exif\x00\x00II*\x00\x08\x00\x00\x00\x02\x00" +
		"\x12\x01\x03\x00\x01\x00\x00\x00\x06\x00\x00\x00" +
		"\x25\x88\x04\x00\x01\x00\x00\x00\x26\x00\x00\x00\x00\x00\x00\x00")
	jpg := binary.BigEndian.AppendUint16([]byte{0xff, 0xd8, 0xff, 0xe1}, uint16(len(exif)+2))
	jpg = append(jpg, exif...)
	jpg = append(jpg, b.Bytes()[2:]...)
	in := reviewBody(t, jpg, "image/jpeg")
	if !in.LocationMetadata || len(in.Images) != 1 {
		t.Fatalf("missing location warning or preview: %v", in.Omissions)
	}
	checkPreview(t, in.Images[0], 200, 1600)

	original := reviewPNG(t, 32, 16)
	chunk := binary.BigEndian.AppendUint32(nil, uint32(len(exif)-6))
	chunk = append(chunk, "eXIf"...)
	chunk = append(chunk, exif[6:]...)
	chunk = binary.BigEndian.AppendUint32(chunk, crc32.ChecksumIEEE(chunk[4:]))
	// Insert the metadata after the PNG signature and IHDR.
	picture := slices.Insert(original, 33, chunk...)
	in = reviewBody(t, picture, "image/png")
	if !in.LocationMetadata || len(in.Images) != 1 {
		t.Fatalf("missing PNG location warning or preview: %v", in.Omissions)
	}
	checkPreview(t, in.Images[0], 16, 32)

	webp, err := base64.StdEncoding.DecodeString(
		"UklGRiIAAABXRUJQVlA4IBYAAAAwAQCdASoBAAEADsD+JaQAA3AAAAAA",
	)
	if err != nil {
		t.Fatal(err)
	}
	webp = append(webp, "EXIF"...)
	webp = binary.LittleEndian.AppendUint32(webp, uint32(len(exif)))
	webp = append(webp, exif...)
	binary.LittleEndian.PutUint32(webp[4:], uint32(len(webp)-8))
	in = reviewBody(t, webp, "image/webp")
	if !in.LocationMetadata || len(in.Images) != 1 {
		t.Fatalf("missing WebP location warning or preview: %v", in.Omissions)
	}
	checkPreview(t, in.Images[0], 1, 1)

	if bad := reviewBody(t, reviewPNG(t, 16385, 1), "image/png"); !slices.Equal(
		bad.Omissions,
		[]string{"image_dimensions"},
	) {
		t.Error("unsafe dimensions allowed")
	}
}

func TestReviewBlobWithSystemOne(t *testing.T) {
	original := reviewPNG(t, 1920, 1080)
	original = append(original, make([]byte, 402538-len(original))...)
	blob := base64.StdEncoding.EncodeToString(original)
	body := `{"content":"` + blob + `","encoding":"base64"}`
	const placeholder = "fixture-placeholder"
	const secret = "private-value"
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var input struct {
			State  json.RawMessage
			Images []string
		}
		if err := json.NewDecoder(r.Body).Decode(&input); err != nil || len(input.Images) != 1 {
			t.Errorf("image missing in System One request: %v", err)
			return
		}
		state := string(input.State)
		if strings.Contains(state, secret) || strings.Contains(state, placeholder) ||
			strings.Contains(state, "iVBOR") ||
			!strings.Contains(state, "[image 1") ||
			!strings.Contains(state, managedCredential) {
			t.Errorf("incomplete or unmasked state, size=%d", len(state))
		}
		checkPreview(t, input.Images[0], 1333, 750)
		answers := map[string]any{}
		for _, risk := range reviewRisks {
			answers[risk] = map[string]any{"type": "noul", "noul": 0.01}
		}
		if err := json.NewEncoder(w).Encode(map[string]any{"answers": answers}); err != nil {
			t.Error(err)
		}
	}))
	defer model.Close()
	client, err := systemone.NewClient(model.URL, "", "", model.Client())
	if err != nil {
		t.Fatal(err)
	}
	rules, err := compileRules(
		[]Rule{
			{
				MatchHosts: []string{"api.github.com"},
				ReplacePlaceholder: []PlaceholderReplacement{
					{Placeholder: placeholder, Secret: "token", In: []string{"header"}},
				},
			},
		},
		map[string]string{"token": secret},
	)
	if err != nil {
		t.Fatal(err)
	}
	s := Server{
		bodyScanner: bodyScanner{maxBodyBytes: defaultMaxBodyBytes}, compiledRules: rules,
		egress: policy.Egress{
			Decision: &policy.Decision{Mode: policy.DecisionEnforce, Model: "clef"},
		},
		reviewer: &systemOneReviewer{client: client, model: "clef"},
	}
	req := httptest.NewRequest(
		"POST",
		"https://api.github.com/repos/example/project/git/blobs",
		strings.NewReader(body),
	)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+placeholder)
	forward, resp := s.handleRequest(req, &goproxy.ProxyCtx{})
	if resp != nil {
		defer resp.Body.Close()
		t.Fatalf("unexpected block %s %v", resp.Status, resp.Header)
	}
	defer forward.Body.Close()
	got, err := io.ReadAll(forward.Body)
	if err != nil || string(got) != body ||
		forward.Header.Get("Authorization") != "Bearer "+secret {
		t.Error("upstream did not receive intact blob and injected credential")
	}
}

func TestReviewLargeBodiesFailClosed(t *testing.T) {
	var wrapped bytes.Buffer
	content := strings.Repeat(".", 12000) + testMarker + strings.Repeat(".", 60000)
	writeScanFixture(t, gzip.NewWriter(&wrapped), []byte(content))
	var form bytes.Buffer
	writer := multipart.NewWriter(&form)
	if err := writer.WriteField("title", "film"); err != nil {
		t.Fatal(err)
	}
	file, err := writer.CreateFormFile("media", "recording.mp4")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = file.Write(make([]byte, 6033422)); err != nil {
		t.Fatal(err)
	}
	if err = writer.Close(); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, kind, body, block string
		limit                   int64
	}{
		{"sampled marker", "text/plain", content, "decision_preflight_block", 0},
		{"wrapped marker", "text/plain", base64.StdEncoding.EncodeToString(wrapped.Bytes()), "decision_preflight_block", 0},
		{"wire limit", "text/plain", content, "oversize", 1024},
		{"decoded limit", "text/plain", wrapped.String(), "decision_incomplete", 1024},
		{"multipart", "multipart/form-data; boundary=broken", content, "decision_incomplete", 0},
		{"invalid png", "image/png", "bad", "decision_incomplete", 0},
		{"invalid data url", "application/json", `{"file":"data:image/png;base64,YmFk"}`, "decision_incomplete", 0},
		{"opaque multipart", writer.FormDataContentType(), form.String(), "decision_hold", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := policy.Egress{
				MarkersFile:  scanMarkerFile(t),
				MaxBodyBytes: tc.limit,
				Decision:     &policy.Decision{Mode: policy.DecisionEnforce, Model: "review-test"},
			}
			scanner, err := newBodyScanner(cfg)
			if err != nil {
				t.Fatal(err)
			}
			s := Server{
				bodyScanner: scanner,
				egress:      cfg,
				reviewer: reviewerFunc(
					func(_ context.Context, input ReviewInput) (ReviewResult, error) {
						if tc.block != "decision_hold" ||
							!slices.Contains(input.Partial, "binary_content") ||
							!strings.Contains(input.BodyText, "recording.mp4") {
							t.Errorf("unexpected review of %s: %v", tc.name, input.Partial)
						}
						return ReviewResult{Recommendation: ReviewHold}, nil
					},
				),
			}
			req := httptest.NewRequest("POST", "https://example.test/", strings.NewReader(tc.body))
			req.Header.Set("Content-Type", tc.kind)
			_, resp := s.handleRequest(req, &goproxy.ProxyCtx{})
			if resp == nil {
				t.Fatal("request forwarded")
			}
			defer resp.Body.Close()
			if got := resp.Header.Get(egressBlockHeader); got != tc.block {
				t.Fatalf("got %q, want %s", got, tc.block)
			}
		})
	}
}

func TestReviewMultipartForwardsOriginal(t *testing.T) {
	var form bytes.Buffer
	writer := multipart.NewWriter(&form)
	if err := writer.WriteField("description", strings.Repeat("!", 17390)+"end of description"); err != nil {
		t.Fatal(err)
	}
	part, err := writer.CreateFormFile("upload", "fixture.png")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := part.Write(reviewPNG(t, 40, 20)); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil || !bytes.Equal(body, form.Bytes()) ||
			r.Header.Get("Content-Type") != writer.FormDataContentType() {
			t.Error("multipart request changed before delivery")
		}
		w.WriteHeader(http.StatusCreated)
	}))
	t.Cleanup(upstream.Close)
	reviews := make(chan ReviewInput, 1)
	server, err := startTestProxy(t.Context(), t, Config{
		Egress: policy.Egress{
			MarkersFile: scanMarkerFile(t),
			Decision:    &policy.Decision{Mode: policy.DecisionEnforce, Model: "review-test"},
		},
		Reviewer: reviewerFunc(func(_ context.Context, input ReviewInput) (ReviewResult, error) {
			reviews <- input
			return ReviewResult{Recommendation: ReviewAllow}, nil
		}),
	})
	if err != nil {
		t.Fatal(err)
	}
	client := newProxyClient(t, server)
	t.Cleanup(client.CloseIdleConnections)
	resp, err := client.Post(
		upstream.URL,
		writer.FormDataContentType(),
		bytes.NewReader(form.Bytes()),
	)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("upload failed: %s %v", resp.Status, resp.Header)
	}
	select {
	case in := <-reviews:
		if len(in.Images) != 1 || len(in.Partial) != 0 ||
			!strings.Contains(in.BodyText, "end of description") ||
			!strings.Contains(in.BodyText, "fixture.png") {
			t.Fatal("multipart evidence incomplete")
		}
		checkPreview(t, in.Images[0], 40, 20)
	default:
		t.Fatal("upload bypassed review")
	}
}

func TestReviewRejectsCombinedMultipartOverflowBeforeModel(t *testing.T) {
	var wire bytes.Buffer
	writer := multipart.NewWriter(&wire)
	if err := writer.WriteField("plain", strings.Repeat(".", 2300)); err != nil {
		t.Fatal(err)
	}
	part, err := writer.CreatePart(textproto.MIMEHeader{"Content-Encoding": {"gzip"}})
	if err != nil {
		t.Fatal(err)
	}
	writeScanFixture(t, gzip.NewWriter(part), bytes.Repeat([]byte("!"), 2300))
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	const limit = 4096
	if wire.Len() >= limit {
		t.Fatal("fixture must fit on the wire")
	}
	server := Server{
		bodyScanner: bodyScanner{maxBodyBytes: limit},
		egress: policy.Egress{
			Decision: &policy.Decision{Mode: policy.DecisionEnforce, Model: "review-test"},
		},
		reviewer: reviewerFunc(func(context.Context, ReviewInput) (ReviewResult, error) {
			t.Fatal("oversized decoded multipart was sent to the model")
			return ReviewResult{}, nil
		}),
	}
	req := httptest.NewRequest(http.MethodPost, "https://example.test/", &wire)
	req.Header.Set("Content-Type", writer.FormDataContentType())
	_, resp := server.handleRequest(req, &goproxy.ProxyCtx{})
	if resp == nil {
		t.Fatal("oversized multipart was allowed")
	}
	defer resp.Body.Close()
	message, err := io.ReadAll(resp.Body)
	if err != nil || resp.StatusCode != http.StatusForbidden ||
		!bytes.Contains(message, []byte("body_too_large")) {
		t.Fatalf("unexpected block %s %q: %v", resp.Status, message, err)
	}
}
