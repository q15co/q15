package proxy

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/q15co/q15/libs/proxy-contract/policy"
)

func TestEnforceGitPushAndPartialClone(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("Git is not installed")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	root := t.TempDir()
	env := []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + root,
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_TERMINAL_PROMPT=0",
	}
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.CommandContext(ctx, "git", args...)
		cmd.Dir, cmd.Env = root, env
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	backend := filepath.Join(git("--exec-path"), "git-http-backend")
	if _, err := os.Stat(backend); err != nil {
		t.Skip("git-http-backend is not installed")
	}
	git("init", "--bare", "-b", "main", "project.git")
	git("-C", "project.git", "config", "http.receivepack", "true")
	git("-C", "project.git", "config", "uploadpack.allowFilter", "true")
	git("-C", "project.git", "config", "uploadpack.allowAnySHA1InWant", "true")
	git("init", "-b", "main", "source")
	// Distinct blobs force a large list of wants during the lazy checkout.
	for i := range 600 {
		path := filepath.Join(root, "source", fmt.Sprintf("%d.txt", i))
		if err := os.WriteFile(path, fmt.Appendf(nil, "fixture %d\n", i), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	git("-C", "source", "add", ".")
	git(
		"-C",
		"source",
		"-c",
		"user.name=Fixture",
		"-c",
		"user.email=test@example.test",
		"commit",
		"-m",
		"fixture",
	)

	upstream := httptest.NewTLSServer(&cgi.Handler{
		Path: backend, Dir: root, Env: []string{"GIT_PROJECT_ROOT=" + root, "GIT_HTTP_EXPORT_ALL=1", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null"},
	})
	t.Cleanup(upstream.Close)
	var push, fetch atomic.Int64
	transportReady := make(chan struct{})
	server, err := startTestProxy(ctx, t, Config{
		ListenAddr: "127.0.0.1:0",
		Egress: policy.Egress{
			MarkersFile: scanMarkerFile(t),
			Decision:    &policy.Decision{Mode: policy.DecisionEnforce, Model: "review-test"},
		},
		Reviewer: reviewerFunc(func(_ context.Context, input ReviewInput) (ReviewResult, error) {
			<-transportReady
			if input.BodyBytes > 8192 {
				switch input.ContentType {
				case "application/x-git-receive-pack-request":
					push.Store(int64(input.BodyBytes))
				case "application/x-git-upload-pack-request":
					fetch.Store(int64(input.BodyBytes))
				}
			}
			return ReviewResult{Recommendation: ReviewAllow}, nil
		}),
	})
	if err != nil {
		t.Fatal(err)
	}
	tr := server.forwardProxy.Tr
	tr.TLSClientConfig = upstream.Client().Transport.(*http.Transport).TLSClientConfig.Clone()
	tr.TLSClientConfig.ServerName = "127.0.0.1"
	tr.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		if addr != "git-fixture.test:443" {
			return nil, fmt.Errorf("unexpected Git destination %s", addr)
		}
		return dialUpstream(ctx, network, upstream.Listener.Addr().String())
	}
	close(transportReady)
	env = append(
		env,
		"https_proxy=http://"+server.Addr(),
		"GIT_SSL_CAINFO="+server.CACertHostPath(),
	)
	const remote = "https://git-fixture.test/project.git"
	git("-C", "source", "push", remote, "main")
	git("clone", "--filter=blob:none", remote, "checkout")
	if push.Load() == 0 || fetch.Load() == 0 ||
		git("-C", "checkout", "status", "--porcelain") != "" ||
		git("-C", "checkout", "rev-parse", "HEAD") != git("-C", "source", "rev-parse", "HEAD") {
		t.Fatalf(
			"large push (%d) and lazy fetch (%d) did not produce a clean checkout",
			push.Load(),
			fetch.Load(),
		)
	}
	t.Logf("reviewed push %d bytes, lazy fetch %d bytes", push.Load(), fetch.Load())
}
