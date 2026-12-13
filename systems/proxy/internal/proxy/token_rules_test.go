package proxy

import (
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/q15co/q15/libs/proxy-contract/approval"
)

func sampleFlow() boundFlow {
	return boundFlow{
		Binding: strings.Repeat("ab", 32),
		Flow: approval.TokenFlow{
			Source: approval.TokenEndpoint{
				Host:   "api.example.com:443",
				Method: "POST",
				Path:   "/accounts/0123456789abcdef/session",
				Field:  "result.jwt",
			},
			Destination: approval.TokenEndpoint{
				Host:   "upload.example.com:443",
				Method: "PUT",
				Path:   "/files/0123456789abcdef",
				Part:   "metadata",
				Field:  "assets.jwt",
			},
		},
	}
}

func TestRememberedTokenScope(t *testing.T) {
	dir := t.TempDir()
	flow := sampleFlow()
	other := flow
	other.Flow.Destination.Path = "/files/aaaaaaaaaaaaaaaa"
	var initial, restored, revoked tokenRules
	if err := initial.load(dir); err != nil {
		t.Fatal(err)
	}
	if err := initial.remember(flow, false); err != nil {
		t.Fatal(err)
	}
	if !initial.permits(flow) || initial.permits(other) {
		t.Fatal("exact scope widened")
	}
	if info, err := os.Stat(initial.file); err != nil || info.Mode().Perm() != 0600 {
		t.Fatal("rules are not private")
	}
	if err := restored.load(dir); err != nil || !restored.permits(flow) {
		t.Fatalf("restart lost rule: %v", err)
	}
	restored.manage(approval.EgressRequest{Action: "revoke_rule", ID: restored.saved[0].ID})
	if restored.permits(flow) {
		t.Fatal("revocation did not take immediate effect")
	}
	if err := revoked.load(dir); err != nil || revoked.permits(flow) {
		t.Fatal("revocation lost on restart")
	}
	if err := revoked.remember(flow, true); err != nil {
		t.Fatal(err)
	}
	if !revoked.permits(other) || revoked.saved[0].Flow.Source.Path != flow.Flow.Source.Path ||
		revoked.saved[0].Flow.Destination.Path != "/files/{hex:16}" {
		t.Fatal("pattern scope mismatch")
	}
	for _, change := range []func(*boundFlow){
		func(f *boundFlow) { f.Flow.Source.Host = "other.example.com:443" },
		func(f *boundFlow) { f.Flow.Source.Path = "/accounts/aaaaaaaaaaaaaaaa/session" },
		func(f *boundFlow) { f.Flow.Source.Field = "admin.jwt" },
		func(f *boundFlow) { f.Flow.Destination.Host = "api.example.com:443" },
		func(f *boundFlow) { f.Flow.Destination.Method = "DELETE" },
		func(f *boundFlow) { f.Flow.Destination.Path = "/files/aaaaaaaaaaaaaaaa/extra" },
		func(f *boundFlow) { f.Flow.Destination.Path = "/files/aaaaaaaaaaaaaaa" },
		func(f *boundFlow) { f.Flow.Destination.Path = "/files/aaaaaaaaaaaaaaax" },
		func(f *boundFlow) { f.Flow.Destination.Field = "admin.jwt" },
		func(f *boundFlow) { f.Flow.Destination.Part = "other" },
		func(f *boundFlow) { f.Flow.WithCredential = true },
		func(f *boundFlow) { f.Binding = strings.Repeat("cd", 32) },
	} {
		changed := flow
		change(&changed)
		if revoked.permits(changed) {
			t.Fatalf("scope widened: %v", changed)
		}
	}
}

func TestTokenApprovalExpiryAndFailure(t *testing.T) {
	dir := t.TempDir()
	synctest.Test(t, func(t *testing.T) {
		s := Server{tokenRules: &tokenRules{}}
		action := func(action, id string) approval.EgressResult {
			return s.EgressApproval(t.Context(), approval.EgressRequest{Action: action, ID: id})
		}
		flow := sampleFlow()
		hold := func() *pendingRequest {
			req := httptest.NewRequest(
				"PUT",
				"https://upload.example.com/files/0123456789abcdef?private=value",
				nil,
			)
			return s.saveHeldRequest(
				req, "",
				destination{"upload.example.com", 443},
				ReviewInput{BodyText: "private"},
				nil,
				nil,
				&flow,
			)
		}
		pending := hold()
		if got := action("remember", pending.entry.ID); got.Status != "rule_error" ||
			s.tokenRules.permits(flow) {
			t.Fatal("failed persistence granted rule")
		}
		if got := action("deny", pending.entry.ID); got.Status != "denied" || <-pending.decision ||
			len(action("rules", "").Suggestions) != 0 {
			t.Fatal("denied request retained")
		}
		if err := s.tokenRules.load(dir); err != nil {
			t.Fatal(err)
		}
		pending = hold()
		time.Sleep(approvalLifetime)
		synctest.Wait()
		if <-pending.decision || action("remember", pending.entry.ID).Status != "expired" {
			t.Fatal("expired request approved")
		}
		missed := action("rules", "").Suggestions
		public, _ := json.Marshal(missed)
		if len(missed) != 1 || missed[0].Pattern == nil ||
			bytes.Contains(public, []byte("private")) ||
			bytes.Contains(public, []byte(flow.Binding)) {
			t.Fatal("invalid missed approval metadata")
		}
		if result := action("save_pattern", missed[0].ID); len(result.Rules) != 1 ||
			len(result.Suggestions) != 0 ||
			!s.tokenRules.permits(flow) ||
			len(s.approvals.list(false)) != 0 {
			t.Fatal("failed to save future-only rule")
		}
		if action("save_rule", missed[0].ID).Status != "expired" {
			t.Fatal("replayed suggestion")
		}
		flow.Flow.Source.Path = "/different"
		hold().expire()
		time.Sleep(24 * time.Hour)
		if len(action("rules", "").Suggestions) != 0 {
			t.Fatal("stale suggestion survived")
		}
	})
}

func TestRelatedTokenOrigins(t *testing.T) {
	src := destination{"api.example.co.uk", 443}
	if !relatedOrigins(src, src) || !relatedOrigins(src, destination{"cdn.example.co.uk", 443}) {
		t.Fatal("expected related HTTPS hosts")
	}
	for _, pair := range [][2]destination{
		{src, {"api.example.co.uk", 8443}},
		{src, {"cdn.example.co.uk.attacker.com", 443}},
		{src, {"api.another.co.uk", 443}},
		{{"one.github.io", 443}, {"two.github.io", 443}},
		{{"127.0.0.1", 443}, {"127.0.0.2", 443}},
		{{"localhost", 443}, {"other.localhost", 443}},
	} {
		if relatedOrigins(pair[0], pair[1]) {
			t.Errorf("unrelated origins: %v", pair)
		}
	}
}
