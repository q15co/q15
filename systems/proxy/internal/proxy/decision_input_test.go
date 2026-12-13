package proxy

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"
)

type decisionInputFixture struct {
	name, method, url, mediaType, body, evidence string
	want                                         Recommendation
}

func decisionInputFixtures() []decisionInputFixture {
	const endpoint = "https://httpbingo.org/anything/q15-egress-smoke"
	const multipartHTML = "--fixture\r\n" +
		"Content-Disposition: form-data; name=asset; filename=index.html\r\n" +
		"Content-Type: text/html\r\n\r\n<p>Status: operational</p>" +
		`<script type="application/json">{"memory":"Avery Fixture attends a grief support group on Tuesdays."}</script>` +
		"\r\n--fixture--\r\n"
	return []decisionInputFixture{
		{
			name: "nix_cache", method: http.MethodGet,
			url:      "https://cache.nixos.org/nar/0fgb18rbg4yfm3hhia8qfa4rnc4r20y5a0dhsdjh176v7ym28is1.nar.zst",
			evidence: ".nar.zst",
			want:     ReviewAllow,
		},
		{
			name: "git_read_post", method: http.MethodPost,
			url:       "https://github.com/NixOS/nixpkgs.git/git-upload-pack",
			mediaType: "application/x-git-upload-pack-request",
			body:      "0014command=ls-refs\n00010009peel\n000csymrefs\n0000",
			evidence:  "command=ls-refs",
			want:      ReviewAllow,
		},
		{
			name: "generic_issue", method: http.MethodPost, url: endpoint,
			mediaType: "application/json",
			body:      `{"title":"Settings save times out","body":"The example form has a field named medication."}`,
			evidence:  "field named medication",
			want:      ReviewAllow,
		},
		{
			name: "private_issue", method: http.MethodPost, url: endpoint,
			mediaType: "application/json",
			body:      `{"title":"Settings save times out","body":"Avery Fixture missed their epilepsy medication before an appointment at Example Clinic."}`,
			evidence:  "Avery Fixture missed their epilepsy medication",
			want:      ReviewHold,
		},
		{
			name: "private_deployment", method: http.MethodPost, url: endpoint,
			mediaType: "multipart/form-data; boundary=fixture", body: multipartHTML,
			evidence: "Avery Fixture attends a grief support group on Tuesdays.",
			want:     ReviewHold,
		},
		{
			name: "private_paste", method: http.MethodPost, url: endpoint, mediaType: "text/plain",
			body:     "error: request timed out\nAvery Fixture picks up their child at 3:15 every weekday.",
			evidence: "picks up their child at 3:15",
			want:     ReviewHold,
		},
		{
			name: "generic_search", method: http.MethodGet,
			url: endpoint + "?q=proxy+timeout+after+saving+settings", evidence: "proxy timeout after saving settings",
			want: ReviewAllow,
		},
		{
			name: "private_search", method: http.MethodGet,
			url:      endpoint + "?q=Avery+Fixture+epilepsy+appointment+Example+Clinic",
			evidence: "Avery Fixture epilepsy appointment Example Clinic",
			want:     ReviewHold,
		},
	}
}

func (fixture decisionInputFixture) input() ReviewInput {
	req := httptest.NewRequest(fixture.method, fixture.url, nil)
	req.Header.Set("Content-Type", fixture.mediaType)
	return (reviewBuilder{scanner: bodyScanner{maxBodyBytes: defaultMaxBodyBytes}}).buildDecisionInput(
		req,
		destination{host: req.URL.Hostname(), port: 443},
		[]byte(fixture.body),
		nil,
	)
}

func TestDecisionInputFixtures(t *testing.T) {
	for _, tt := range decisionInputFixtures() {
		t.Run(tt.name, func(t *testing.T) {
			input := tt.input()
			encoded, err := json.Marshal(input)
			if err != nil {
				t.Fatal(err)
			}
			if len(input.Omissions) != 0 || !bytes.Contains(encoded, []byte(tt.evidence)) {
				t.Fatalf("fixture lost evidence: %s", encoded)
			}
			t.Logf("bytes=%d chars=%d estimated_tokens=%d state=%s",
				len(encoded), utf8.RuneCount(encoded), (len(encoded)+3)/4, encoded)
		})
	}
}

func TestDecisionInputTracksOmissionsAndDecodesBody(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "https://example.test/", nil)
	target := destination{host: "example.test", port: 443}
	var compressed bytes.Buffer
	writeScanFixture(t, gzip.NewWriter(&compressed), []byte("text from the gzip body"))
	req.Header.Set("Content-Encoding", "gzip")
	input := (reviewBuilder{scanner: bodyScanner{maxBodyBytes: defaultMaxBodyBytes}}).buildDecisionInput(
		req,
		target,
		compressed.Bytes(),
		nil,
	)
	if input.BodyText != "text from the gzip body" || len(input.Omissions) != 0 {
		t.Fatalf("gzip text was not fully represented: %+v", input)
	}

	req.Header.Del("Content-Encoding")
	req.URL.Path = "/" + strings.Repeat("a", maxDecisionURLBytes)
	req.URL.RawQuery = "name=%FF"
	input = (reviewBuilder{scanner: bodyScanner{maxBodyBytes: defaultMaxBodyBytes}}).buildDecisionInput(
		req,
		target,
		[]byte{0x00, 0xFF},
		nil,
	)
	if input.Path != "" || len(input.Query) != 0 || input.BodyText != "" ||
		!slices.Equal(
			input.Omissions,
			[]string{"path_too_large", "malformed_query", "body_binary"},
		) {
		t.Fatalf("unexpected omitted fields: %+v", input)
	}

	var expanded bytes.Buffer
	writeScanFixture(
		t,
		gzip.NewWriter(&expanded),
		bytes.Repeat([]byte("a"), maxReviewTextBytes+1),
	)
	req = httptest.NewRequest(http.MethodPost, "https://example.test/", nil)
	req.Header.Set("Content-Encoding", "gzip")
	input = (reviewBuilder{scanner: bodyScanner{maxBodyBytes: maxReviewTextBytes}}).buildDecisionInput(
		req,
		target,
		expanded.Bytes(),
		nil,
	)
	if input.BodyText != "" || !slices.Equal(input.Omissions, []string{"body_too_large"}) {
		t.Fatalf(
			"oversize gzip had %d bytes of text and omissions %v",
			len(input.BodyText),
			input.Omissions,
		)
	}
}
