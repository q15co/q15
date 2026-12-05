package app

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
)

const (
	defaultIPv4RoutePath = "/proc/net/route"
	defaultIPv6RoutePath = "/proc/net/ipv6_route"

	routeFlagUp     = 0x0001
	routeFlagReject = 0x0200
)

// verifyIsolatedNetwork confirms that the container network namespace has no
// IPv4 or IPv6 default route, ensuring outbound traffic can only traverse the
// configured proxy on the internal execution bridge.
func verifyIsolatedNetwork(routeV4Path, routeV6Path string) error {
	if err := checkNoIPv4DefaultRoute(routeV4Path); err != nil {
		return err
	}
	return checkNoIPv6DefaultRoute(routeV6Path)
}

func checkNoIPv4DefaultRoute(path string) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("read IPv4 route table %q: %w", path, err)
	}
	lines := strings.Split(string(data), "\n")
	for _, line := range lines[1:] {
		fields := strings.Fields(line)
		if len(fields) < 8 {
			continue
		}
		iface, dest, gw, flagsHex, mask := fields[0], fields[1], fields[2], fields[3], fields[7]
		flags, err := strconv.ParseUint(flagsHex, 16, 32)
		if err != nil || flags&routeFlagUp == 0 {
			continue
		}
		if dest == "00000000" && mask == "00000000" {
			return fmt.Errorf(
				"q15-exec requires an isolated network without a default route (found IPv4 default route on %s via %s)",
				iface,
				gw,
			)
		}
	}
	return nil
}

func checkNoIPv6DefaultRoute(path string) error {
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("read IPv6 route table %q: %w", path, err)
	}
	for _, line := range strings.Split(string(data), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 10 {
			continue
		}
		dest, prefix, flagsHex, iface := fields[0], fields[1], fields[8], fields[9]
		if iface == "lo" {
			continue
		}
		flags, err := strconv.ParseUint(flagsHex, 16, 32)
		if err != nil || flags&routeFlagUp == 0 || flags&routeFlagReject != 0 {
			continue
		}
		if dest == "00000000000000000000000000000000" && prefix == "00" {
			return fmt.Errorf(
				"q15-exec requires an isolated network without a default route (found IPv6 default route on %s)",
				iface,
			)
		}
	}
	return nil
}
