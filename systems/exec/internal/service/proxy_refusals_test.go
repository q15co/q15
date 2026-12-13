package service

import (
	"context"
	"net/url"
	"strings"
	"testing"
	"time"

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
		OpenTokenSession: func(_ context.Context, trace string) (<-chan *proxypb.Refusal, func(), error) {
			registered = trace
			return nil, func() { close(revoked) }, nil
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

func TestApprovalChangesWakeWatcherAndSurviveExitOnce(t *testing.T) {
	updates := make(chan *proxypb.Refusal, 2)
	hold := &proxypb.Refusal{
		Code:        "decision_hold",
		ApprovalId:  "test-hold",
		Destination: "example.test:443",
	}
	manager, err := NewManager(ManagerConfig{
		DefaultWorkingDir: t.TempDir(),
		DefaultEnv:        []string{"HTTPS_PROXY=http://proxy:18080"},
		Executor:          ShellExecutor{},
		OpenTokenSession: func(context.Context, string) (<-chan *proxypb.Refusal, func(), error) {
			return updates, func() { close(updates) }, nil
		},
		TakeProxyRefusals: func(context.Context, string) ([]*proxypb.Refusal, error) {
			return []*proxypb.Refusal{hold}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	started, err := manager.StartSession(ctx, "read -r line", nil, "", true)
	if err != nil {
		t.Fatal(err)
	}
	id := started.GetSessionId()
	defer func() { _, _, _ = manager.WriteSessionStdin(id, nil, true) }()
	updates <- hold
	changes := 0
	err = manager.WatchSession(ctx, id, 0, func(event *execpb.SessionEvent) error {
		if event.GetApprovalChanged() == nil {
			return nil
		}
		changes++
		session, err := manager.GetSession(id)
		if err != nil {
			return err
		}
		if session.GetState() != execpb.SessionState_SESSION_STATE_RUNNING ||
			len(session.GetProxyRefusals()) != 1 ||
			session.GetProxyRefusals()[0].GetApprovalId() != "test-hold" {
			t.Fatalf("unexpected live session: %v", session)
		}
		if changes == 1 {
			updates <- hold
			return nil
		}
		_, _, err = manager.WriteSessionStdin(id, []byte("done\n"), true)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	final, err := manager.GetSession(id)
	if err != nil || changes != 2 || len(final.GetProxyRefusals()) != 1 || !final.GetHasExitCode() {
		t.Fatalf("changes=%d final=%v err=%v", changes, final, err)
	}
}
