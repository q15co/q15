package proxy

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/q15co/q15/libs/decision/systemone"
	"github.com/q15co/q15/libs/proxy-contract/approval"
	"github.com/q15co/q15/libs/proxy-contract/policy"
	"github.com/q15co/q15/libs/proxy-contract/proxytrace"
)

func syntheticJWT(now time.Time) string {
	encode := func(v string) string { return base64.RawURLEncoding.EncodeToString([]byte(v)) }
	return encode(
		`{"alg":"HS256","typ":"JWT"}`,
	) + "." + encode(
		fmt.Sprintf(
			`{"iss":"issuer-canary","aud":"aud-canary","manifest_id":"claim-canary","iat":%d,"exp":%d}`,
			now.Unix(),
			now.Add(time.Hour).Unix(),
		),
	) + "." + encode(
		"signature-canary",
	)
}

func localDecisionEndpoint(t *testing.T, inspect func([]byte)) Reviewer {
	t.Helper()
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
		}
		inspect(data)
		answers := map[string]any{}
		for _, risk := range reviewRisks {
			answers[risk] = map[string]any{"type": "noul", "noul": 0.01}
		}
		if err := json.NewEncoder(w).Encode(map[string]any{"answers": answers}); err != nil {
			t.Error(err)
		}
	}))
	t.Cleanup(endpoint.Close)
	client, err := systemone.NewClient(endpoint.URL, "", "", endpoint.Client())
	if err != nil {
		t.Fatal(err)
	}
	return &systemOneReviewer{client: client, model: "clef"}
}

func tracedClient(t *testing.T, s *Server, trace string) *http.Client {
	t.Helper()
	client := newMITMProxyClient(t, s)
	client.Transport.(*http.Transport).ProxyConnectHeader = http.Header{
		"Proxy-Authorization": {
			"Basic " + base64.StdEncoding.EncodeToString([]byte(proxytrace.Username+":"+trace)),
		},
	}
	t.Cleanup(client.CloseIdleConnections)
	return client
}

func TestTemporaryTokenRoundTrip(t *testing.T) {
	const secret = "managed-secret-canary"
	const placeholder = "__Q15_PROXY_ENV_0123456789abcdef0123456789abcdef__"
	const trace = "aabbccddaabbccddaabbccddaabbccdd"
	token := "demo1_" + syntheticJWT(time.Now().Add(-time.Second))
	uploadParts := strings.Split(syntheticJWT(time.Now().Add(-time.Minute)), ".")
	uploadParts[0] = noncanonicalHeader
	upload := strings.Join(uploadParts, ".")
	var form bytes.Buffer
	writer := multipart.NewWriter(&form)
	if err := writer.WriteField("metadata", `{"assets":{"jwt":"`+token+`"},"note":"publish the report"}`); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	var upstreamCalls, reviewCalls atomic.Int32
	upstream := httptest.NewTLSServer(
		http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			upstreamCalls.Add(1)
			w.Header().Set("Content-Type", "application/json")
			if strings.HasPrefix(r.URL.Path, "/upload/") {
				if r.Header.Get("Authorization") != "Bearer "+upload {
					t.Error("wrong temporary bearer")
				}
				_, _ = io.WriteString(w, `{"result":{"jwt":"`+token+`"}}`)
				return
			}
			if r.Header.Get("Authorization") != "Bearer "+secret {
				t.Error("missing managed credential")
			}
			w.Header().Set("Content-Type", "application/json")
			if r.URL.Path == "/session" {
				_, _ = io.WriteString(w, `{"result":{"jwt":"`+upload+`"}}`)
				return
			}
			got, err := io.ReadAll(r.Body)
			if err != nil || !bytes.Equal(got, form.Bytes()) {
				t.Error("original multipart payload changed")
			}
			w.WriteHeader(http.StatusCreated)
			_, _ = io.WriteString(w, `{"version":"next-step"}`)
		}),
	)
	t.Cleanup(upstream.Close)
	sensitive := []string{
		secret,
		placeholder,
		aliasPrefix,
		"claim-canary",
		"signature-canary",
		"aud-canary",
		"issuer-canary",
	}
	sensitive = append(sensitive, strings.Split(token, ".")...)
	sensitive = append(sensitive, uploadParts...)
	reviewer := localDecisionEndpoint(t, func(data []byte) {
		reviewCalls.Add(1)
		for _, s := range sensitive {
			if bytes.Contains(data, []byte(s)) {
				t.Error("sensitive value reached serialized model request")
			}
		}
		var state struct{ State ReviewInput }
		if json.Unmarshal(data, &state) != nil {
			t.Error("invalid provider input")
		}
		if state.State.Path == "/version" &&
			(state.State.ReturnedTokens != 1 || !strings.Contains(state.State.BodyText, "publish the report")) {
			t.Error("lost surrounding evidence or provenance")
		}
	})
	cfg := Config{
		StateDir: t.TempDir(), Reviewer: reviewer,
		Egress: policy.Egress{
			Decision: &policy.Decision{Mode: policy.DecisionEnforce, Model: "clef"},
		},
		Rules: []Rule{
			{
				MatchHosts: []string{"127.0.0.1"},
				ReplacePlaceholder: []PlaceholderReplacement{{
					Placeholder: placeholder, Secret: "auth", In: []string{"header"},
				}},
			},
		},
		SecretValues: map[string]string{"auth": secret},
	}
	s, err := start(
		t.Context(),
		cfg,
		upstream.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs,
	)
	if err != nil {
		t.Fatal(err)
	}
	closeSession := s.OpenTokenSession(trace, nil)
	t.Cleanup(closeSession)
	client := tracedClient(t, s, trace)
	request := func(ctx context.Context, method, path string, body io.Reader) *http.Request {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, method, upstream.URL+path, body)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+placeholder)
		if body != nil {
			req.Header.Set("Content-Type", writer.FormDataContentType())
		}
		return req
	}
	resp, err := client.Do(request(t.Context(), "GET", "/session", nil))
	if err != nil {
		t.Fatal(err)
	}
	readAlias := func(resp *http.Response) string {
		t.Helper()
		defer resp.Body.Close()
		var value struct{ Result struct{ JWT string } }
		if resp.StatusCode != 200 || json.NewDecoder(resp.Body).Decode(&value) != nil ||
			!strings.HasPrefix(value.Result.JWT, aliasPrefix) {
			t.Fatalf("expected a local alias, status %d", resp.StatusCode)
		}
		return value.Result.JWT
	}
	initial := readAlias(resp)
	if strings.Split(initial, ".")[1] != uploadParts[1] {
		t.Fatal("upload token claims changed")
	}
	send := request(t.Context(), "POST", "/upload/hash?base64=true", nil)
	send.Header.Set("Authorization", "Bearer "+initial)
	approve := func(req *http.Request, action string) (*http.Response, error) {
		t.Helper()
		type outcome struct {
			response *http.Response
			err      error
		}
		done := make(chan outcome, 1)
		go func() { resp, err := client.Do(req); done <- outcome{resp, err} }()
		id := waitForHold(t, s)
		details := s.EgressApproval(
			t.Context(),
			approval.EgressRequest{Action: "inspect", ID: id},
		).Details
		preview, _ := json.Marshal(details)
		if details == nil || details.Rule == nil || bytes.Contains(preview, []byte(aliasPrefix)) ||
			bytes.Contains(
				preview,
				[]byte("canary"),
			) || bytes.Contains(preview, []byte(placeholder)) {
			t.Fatal("unexpected credential preview")
		}
		result := s.EgressApproval(t.Context(), approval.EgressRequest{Action: action, ID: id})
		if result.Status != "sent" {
			t.Fatalf("approval failed: %s", result.Status)
		}
		got := <-done
		return got.response, got.err
	}
	resp, err = approve(send, "approve")
	if err != nil {
		t.Fatal(err)
	}
	alias := readAlias(resp)
	payload := bytes.Replace(form.Bytes(), []byte(token), []byte(alias), 1)
	resp, err = approve(
		request(t.Context(), "POST", "/version", bytes.NewReader(payload)),
		"remember",
	)
	if err != nil {
		t.Fatal(err)
	}
	data, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if err != nil || resp.StatusCode != http.StatusCreated ||
		!bytes.Contains(data, []byte("next-step")) ||
		reviewCalls.Load() != 3 ||
		upstreamCalls.Load() != 3 {
		t.Fatalf(
			"multi-step upload = %d, reviews = %d, sends = %d",
			resp.StatusCode,
			reviewCalls.Load(),
			upstreamCalls.Load(),
		)
	}

	rules := s.EgressApproval(t.Context(), approval.EgressRequest{Action: "rules"}).Rules
	if len(rules) != 1 || rules[0].Flow.Destination.Part != "metadata" ||
		rules[0].Flow.Destination.Field != "assets.jwt" ||
		rules[0].Flow.Source.Path != "/upload/hash" {
		t.Fatal("wrong permission saved")
	}
	persisted, err := os.ReadFile(s.tokenRules.file)
	if err != nil || bytes.Contains(persisted, []byte("canary")) ||
		bytes.Contains(persisted, []byte(aliasPrefix)) ||
		bytes.Contains(persisted, []byte(placeholder)) ||
		bytes.Contains(persisted, []byte(token)) ||
		bytes.Contains(persisted, []byte("base64")) {
		t.Fatal("saved rules exposed request contents")
	}
	const otherTrace = "ddccbbaaddccbbaaddccbbaaddccbbaa"
	t.Cleanup(s.OpenTokenSession(otherTrace, nil))
	other := tracedClient(t, s, otherTrace)
	for _, tc := range []struct {
		client *http.Client
		path   string
		data   []byte
	}{
		{other, "/version", payload},
		{client, "/version", bytes.Replace(payload, []byte(alias), []byte(alias+"x"), 1)},
	} {
		resp, err = tc.client.Do(request(t.Context(), "POST", tc.path, bytes.NewReader(tc.data)))
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusForbidden || reviewCalls.Load() != 3 ||
			upstreamCalls.Load() != 3 {
			t.Fatal("invalid token use was reviewed or sent")
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	req := request(ctx, "POST", "/version", bytes.NewReader(form.Bytes()))
	done := make(chan error, 1)
	go func() {
		response, err := other.Do(req)
		if response != nil {
			_ = response.Body.Close()
		}
		done <- err
	}()
	id := waitForHold(t, s)
	details := s.EgressApproval(
		t.Context(),
		approval.EgressRequest{Action: "inspect", ID: id},
	).Details
	if details == nil || strings.Contains(details.Body, token) ||
		strings.Contains(strings.Join(details.Headers, "\n"), placeholder) ||
		!strings.Contains(details.Body, withheldCredential) ||
		reviewCalls.Load() != 3 {
		t.Error("unmanaged credential was not isolated")
	}
	cancel()
	if err := <-done; err == nil {
		t.Error("canceled client received a response")
	}
	until := time.Now().Add(2 * time.Second)
	for len(s.approvals.list(false)) > 0 && time.Now().Before(until) {
		time.Sleep(10 * time.Millisecond)
	}
	if got := s.EgressApproval(t.Context(), approval.EgressRequest{Action: "approve", ID: id}); got.Status != "expired" ||
		upstreamCalls.Load() != 3 {
		t.Fatalf("disconnected command was replayed: %v", got)
	}

	approved := request(t.Context(), "POST", "/version", bytes.NewReader(form.Bytes()))
	go func() {
		response, err := other.Do(approved)
		if err == nil {
			defer response.Body.Close()
			var body []byte
			body, err = io.ReadAll(response.Body)
			if response.StatusCode != http.StatusCreated ||
				!bytes.Contains(body, []byte("next-step")) {
				t.Error("approved client lost the upstream response")
			}
		}
		done <- err
	}()
	id = waitForHold(t, s)
	result := s.EgressApproval(t.Context(), approval.EgressRequest{Action: "approve", ID: id})
	if err := <-done; err != nil || result.Status != "sent" ||
		result.UpstreamStatus != http.StatusCreated ||
		upstreamCalls.Load() != 4 ||
		reviewCalls.Load() != 3 {
		t.Fatalf("approval failed to resume the original upload: %v, %v", result, err)
	}
	repeat := request(t.Context(), "POST", "/version", bytes.NewReader(payload))
	repeatCtx, stop := context.WithTimeout(t.Context(), 5*time.Second)
	defer stop()
	resp, err = client.Do(repeat.WithContext(repeatCtx))
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusCreated || reviewCalls.Load() != 4 ||
		upstreamCalls.Load() != 5 {
		t.Fatal("saved credential scope bypassed review or failed to authorize")
	}
	s.EgressApproval(t.Context(), approval.EgressRequest{Action: "revoke_rule", ID: rules[0].ID})
	resp, err = approve(
		request(t.Context(), "POST", "/version", bytes.NewReader(payload)),
		"approve",
	)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusCreated ||
		len(s.EgressApproval(t.Context(), approval.EgressRequest{Action: "rules"}).Rules) != 0 {
		t.Fatal("one-time approval after revocation created a rule")
	}
}

func TestUpstreamCertificateRequired(t *testing.T) {
	var arrived atomic.Bool
	upstream := httptest.NewTLSServer(
		http.HandlerFunc(func(http.ResponseWriter, *http.Request) { arrived.Store(true) }),
	)
	t.Cleanup(upstream.Close)
	s, err := Start(
		t.Context(),
		Config{
			StateDir: t.TempDir(),
			Rules: []Rule{
				{
					MatchHosts: []string{"127.0.0.1"},
					SetHeader:  map[string]string{"Authorization": "Bearer synthetic"},
				},
			},
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	client := newMITMProxyClient(t, s)
	t.Cleanup(client.CloseIdleConnections)
	resp, err := client.Get(upstream.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusBadGateway || arrived.Load() {
		t.Fatal("untrusted upstream received a credential")
	}
}
