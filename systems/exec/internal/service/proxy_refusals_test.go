package service

import (
	"context"
	"net/url"
	"strings"
	"testing"

	"github.com/q15co/q15/libs/exec-contract/execpb"
	"github.com/q15co/q15/libs/proxy-contract/proxypb"
	"github.com/q15co/q15/libs/proxy-contract/proxytrace"
)

func TestManagerIncludesProxyRefusalsInFinishedSession(t *testing.T) {
	traceUsed := make(chan string, 1)
	var registered string
	revoked := make(chan struct{})
	manager, err := NewManager(ManagerConfig{
		DefaultWorkingDir: t.TempDir(),
		DefaultEnv:        []string{"HTTPS_PROXY=http://proxy:18080"},
		Executor:          ShellExecutor{},
		OpenTokenSession: func(_ context.Context, trace string) (func(), error) {
			registered = trace
			return func() { close(revoked) }, nil
		},
		TakeProxyRefusals: func(_ context.Context, trace string) ([]*proxypb.Refusal, error) {
			traceUsed <- trace
			return []*proxypb.Refusal{{
				Destination: "example.com:443", Code: proxytrace.DestinationDenied, Rule: "blocked",
			}}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	session, err := manager.StartSession(
		t.Context(),
		`printf 'q15-test-proxy=%s\n' "$HTTPS_PROXY"; exit 1`,
		nil,
		"",
		false,
	)
	if err != nil {
		t.Fatal(err)
	}
	var output strings.Builder
	err = manager.WatchSession(
		t.Context(),
		session.GetSessionId(),
		0,
		func(event *execpb.SessionEvent) error {
			output.Write(event.GetStdout().GetData())
			return nil
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case trace := <-traceUsed:
		if registered != trace {
			t.Fatal("token session and HTTP trace differ")
		}
		select {
		case <-revoked:
		default:
			t.Fatal("command exit retained temporary credentials")
		}
		if !proxytrace.ValidToken(trace) {
			t.Fatal("retrieved trace is invalid")
		}
		_, value, ok := strings.Cut(output.String(), "q15-test-proxy=")
		if !ok {
			t.Fatal("command did not print its proxy URL")
		}
		value, _, _ = strings.Cut(value, "\n")
		proxyURL, err := url.Parse(value)
		if err != nil || proxyURL.Scheme != "http" || proxyURL.Host != "proxy:18080" {
			t.Fatalf(
				"command did not receive the expected proxy URL (%d output bytes)",
				output.Len(),
			)
		}
		password, _ := proxyURL.User.Password()
		if proxyURL.User.Username() != proxytrace.Username || password != trace {
			t.Fatal("command proxy credentials did not match the retrieved trace")
		}
	default:
		t.Fatal("expected proxy refusals to be requested before session completion")
	}
	finished, err := manager.GetSession(session.GetSessionId())
	if err != nil {
		t.Fatal(err)
	}
	if got := finished.GetProxyRefusals(); len(got) != 1 ||
		got[0].GetDestination() != "example.com:443" ||
		got[0].GetRule() != "blocked" ||
		finished.GetExitCode() != 1 {
		t.Fatalf("session = %v", finished)
	}
}
