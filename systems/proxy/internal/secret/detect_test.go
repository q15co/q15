package secret

import (
	"encoding/base64"
	"strings"
	"testing"
)

// Representative formats exercised against the Gitleaks v8.30.1 rule fixtures.
// Construct synthetic values locally so these tests stay self-contained.
func TestContains(t *testing.T) {
	const sample = "a61HeT3q2Nk5FAjM9RfsP8Qn7Lw2Vp4xY6dS"
	for _, tc := range []struct {
		name string
		text string
		want bool
	}{
		{"provider format", "npm_" + sample, true},
		{"provider token in path", "https://example.test/a/glpat-" + sample[:20] + "/details", true},
		{"base64 punctuation", "fm1a_" + sample[:4] + "+/" + sample, true},
		{"workspace token", "xoxa-2-" + strings.Repeat("123", 3), true},
		{"cloud key", "AKIA" + strings.ToUpper(sample[:16]), true},
		{"letters only", "log: AKIA" + "ABCDEFGHIJKLMNOP.", true},
		{"long lowercase token", "mattermostToken = abcdefghijklmnopqrstuvwxyz", true},
		{"tilde in credential", "~Ab1Q~" + sample, true},
		{"webhook", "https://hooks.slack.com/services/" + sample[:9] + "/" + sample, true},
		{"webhook in pasted JSON", `{"hook":"https://hooks.slack.com/services/` + sample + `"}`, true},
		{"webhook host prefix", "https://nothooks.slack.com/services/" + sample, false},
		{"webhook host suffix", "https://hooks.slack.com.example.test/services/" + sample, false},
		{"later webhook", "hooks.slack.com/help/short then hooks.slack.com/services/" + sample, true},
		{"generic webhook path", "https://example.test/webhooks/" + sample, true},
		{"curl password", `curl --user "demo:` + sample + `" https://example.test`, true},
		{"curl variable", `curl --user "${USER}:${PASSWORD}" https://example.test`, false},
		{"inline suppression ignored", "npm_" + sample + " # gitleaks:allow", true},
		{"generic credential", "serviceCredential = " + sample, true},
		{"pasted JSON", `log: {"clientSecret":"` + sample + `"}`, true},
		{"pasted Go", "var myApiKey string = " + sample, true},
		{"unrelated prefix", "task-" + sample, false},
		{"short token", "npm_" + sample[:10], false},
		{"version", "version = 1.24.0-rc.3", false},
		{"unrelated identifier", "author = " + sample, false},
		{"encoded JWT in a note", "log: " + base64.StdEncoding.EncodeToString([]byte("eyJ"+sample+".eyJ"+sample+".signature")), true},
		{"encoded JSON in a note", "log: " + base64.StdEncoding.EncodeToString([]byte("eyJ"+sample)), false},
		{"low entropy", "npm_" + strings.Repeat("x", len(sample)), false},
		{"later match", "npm_" + strings.Repeat("x", len(sample)) + "\n" + "npm_" + sample, true},
		{"ordinary prose", "The token expired while the API was busy.", false},
		{"unlabeled digest", "sha256: " + strings.Repeat("abc0123456789def", 4), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := Contains([]byte(tc.text)); got != tc.want {
				t.Errorf("Contains = %t, want %t", got, tc.want)
			}
		})
	}
}

func TestAssignment(t *testing.T) {
	const value = "Qn7Lw2Vp4xY6dS"
	if !Assignment("serviceCredential", value) ||
		Assignment("release", value) || Assignment("serviceCredential", "disabled") {
		t.Fatal("expected a credential-shaped field and value together")
	}
}

func BenchmarkContains(b *testing.B) {
	const line = "Please check the changelog and publish the release notes.\n"
	for _, tc := range []struct{ name, text string }{
		{"short", line},
		{"prose", strings.Repeat(line, 560)},
		{"structured", strings.Repeat(`{"name":"release","version":"1.24.0","build":150},`, 650)},
		{"credential", "serviceCredential = a61HeT3q2Nk5FAjM9RfsP8Qn7Lw2Vp4xY6dS"},
	} {
		b.Run(tc.name, func(b *testing.B) {
			data := []byte(tc.text)
			b.SetBytes(int64(len(data)))
			b.ReportAllocs()
			for b.Loop() {
				Contains(data)
			}
		})
	}
}
