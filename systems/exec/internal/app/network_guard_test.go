package app

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/q15co/q15/systems/exec/internal/service"
)

func TestVerifyIsolatedNetworkAllowsInternalOnlyRoutes(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	v4 := filepath.Join(dir, "route")
	v6 := filepath.Join(dir, "ipv6_route")

	v4Content := strings.Join([]string{
		"Iface\tDestination\tGateway\tFlags\tRefCnt\tUse\tMetric\tMask\tMTU\tWindow\tIRTT",
		"eth1\t0002590A\t00000000\t0001\t0\t0\t0\t00FFFFFF\t0\t0\t0",
		"eth0\t0003590A\t00000000\t0001\t0\t0\t0\t00FFFFFF\t0\t0\t0",
	}, "\n") + "\n"
	v6Content := strings.Join([]string{
		"00000000000000000000000000000000 00 00000000000000000000000000000000 00 00000000000000000000000000000000 ffffffff 00000001 00000000 00200200 lo",
		"00000000000000000000000000000001 80 00000000000000000000000000000000 00 00000000000000000000000000000000 00000000 00000002 00000000 80200001 lo",
		"fe800000000000000000000000000000 40 00000000000000000000000000000000 00 00000000000000000000000000000000 00000100 00000001 00000000 00000001 eth0",
	}, "\n") + "\n"

	if err := os.WriteFile(v4, []byte(v4Content), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(v6, []byte(v6Content), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := verifyIsolatedNetwork(v4, v6); err != nil {
		t.Fatalf("verifyIsolatedNetwork() unexpected error: %v", err)
	}
}

func TestVerifyIsolatedNetworkAllowsMissingIPv6Table(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	v4 := filepath.Join(dir, "route")
	v4Content := "Iface\tDestination\tGateway\tFlags\tRefCnt\tUse\tMetric\tMask\tMTU\tWindow\tIRTT\n" +
		"eth0\t0003590A\t00000000\t0001\t0\t0\t0\t00FFFFFF\t0\t0\t0\n"
	if err := os.WriteFile(v4, []byte(v4Content), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := verifyIsolatedNetwork(v4, filepath.Join(dir, "missing_v6")); err != nil {
		t.Fatalf("verifyIsolatedNetwork() unexpected error when IPv6 table absent: %v", err)
	}
}

func TestVerifyIsolatedNetworkRejectsIPv4DefaultRoute(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	v4 := filepath.Join(dir, "route")
	v4Content := strings.Join([]string{
		"Iface\tDestination\tGateway\tFlags\tRefCnt\tUse\tMetric\tMask\tMTU\tWindow\tIRTT",
		"eth0\t00000000\t0103590A\t0003\t0\t0\t100\t00000000\t0\t0\t0",
		"eth0\t0003590A\t00000000\t0001\t0\t0\t0\t00FFFFFF\t0\t0\t0",
	}, "\n") + "\n"
	if err := os.WriteFile(v4, []byte(v4Content), 0o600); err != nil {
		t.Fatal(err)
	}

	err := verifyIsolatedNetwork(v4, filepath.Join(dir, "missing_v6"))
	if err == nil || !strings.Contains(err.Error(), "IPv4 default route on eth0") {
		t.Fatalf("verifyIsolatedNetwork() = %v, want IPv4 default route rejection", err)
	}
}

func TestVerifyIsolatedNetworkRejectsIPv6DefaultRoute(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	v4 := filepath.Join(dir, "route")
	v6 := filepath.Join(dir, "ipv6_route")
	v4Content := "Iface\tDestination\tGateway\tFlags\tRefCnt\tUse\tMetric\tMask\tMTU\tWindow\tIRTT\n"
	v6Content := "00000000000000000000000000000000 00 00000000000000000000000000000000 00 fe800000000000000000000000000001 00000064 00000001 00000000 00000003 eth0\n"
	if err := os.WriteFile(v4, []byte(v4Content), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(v6, []byte(v6Content), 0o600); err != nil {
		t.Fatal(err)
	}

	err := verifyIsolatedNetwork(v4, v6)
	if err == nil || !strings.Contains(err.Error(), "IPv6 default route on eth0") {
		t.Fatalf("verifyIsolatedNetwork() = %v, want IPv6 default route rejection", err)
	}
}

func TestVerifyIsolatedNetworkFailsClosedWhenIPv4TableUnreadable(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	err := verifyIsolatedNetwork(filepath.Join(dir, "missing_v4"), filepath.Join(dir, "missing_v6"))
	if err == nil {
		t.Fatal("verifyIsolatedNetwork() = nil, want error when IPv4 route table is unreadable")
	}
}

func TestServeRequireIsolatedNetworkRequiresProxyAdminAddress(t *testing.T) {
	t.Parallel()

	err := Serve(context.Background(), Settings{
		ListenAddr:             "127.0.0.1:0",
		Executor:               service.ShellExecutor{},
		RequireIsolatedNetwork: true,
	})
	if err == nil || !strings.Contains(err.Error(), "proxy admin address is required") {
		t.Fatalf("Serve() = %v, want missing proxy admin address error", err)
	}
}
