package policy

import (
	"fmt"
	"math"
	"net"
	"net/netip"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/net/idna"
)

// Egress configures destination rules and outbound request scanning.
type Egress struct {
	Deny         []DenyRule      `yaml:"deny,omitempty"`
	AllowReads   []ReadAllowRule `yaml:"allow_reads,omitempty"    json:",omitempty"`
	Tunnel       []TunnelRule    `yaml:"tunnel,omitempty"`
	MarkersFile  string          `yaml:"markers_file,omitempty"`
	MaxBodyBytes int64           `yaml:"max_body_bytes,omitempty"`
	Decision     *Decision       `yaml:"decision,omitempty"       json:",omitempty"`
}

// Review modes determine whether a recommendation affects forwarding.
const (
	DecisionShadow  = "shadow"
	DecisionEnforce = "enforce"
)

// Decision selects the model and whether its recommendations affect forwarding.
type Decision struct {
	Model string `yaml:"model"`
	Mode  string `yaml:"mode"`
}

// DenyRule matches HTTP requests and CONNECT destinations.
type DenyRule struct {
	Name       string   `yaml:"name"`
	MatchHosts []string `yaml:"match_hosts"`
	Ports      []uint16 `yaml:"ports,omitempty"`
}

// TunnelRule selects a single raw TCP destination for CONNECT.
type TunnelRule struct {
	Name   string `yaml:"name"`
	Host   string `yaml:"host"`
	Port   uint16 `yaml:"port"`
	Reason string `yaml:"reason"`
}

// ReadAllowRule skips model review for narrowly matched HTTPS reads.
type ReadAllowRule struct {
	Name      string `yaml:"name"`
	Host      string `yaml:"host"`
	MatchPath string `yaml:"match_path"`
	path      *regexp.Regexp
}

// MatchesPath matches the full escaped path after the rule has been normalized.
func (r ReadAllowRule) MatchesPath(path string) bool {
	if r.path == nil {
		return false
	}
	match := r.path.FindStringIndex(path)
	return match != nil && match[0] == 0 && match[1] == len(path)
}

// NixCacheReadRule is the shipped rule for official binary cache reads.
func NixCacheReadRule() ReadAllowRule {
	return ReadAllowRule{
		Name:      "nix_cache_read",
		Host:      "cache.nixos.org",
		MatchPath: `/(nix-cache-info|[0-9abcdfghijklmnpqrsvwxyz]{32}\.narinfo|nar/[0-9abcdfghijklmnpqrsvwxyz]{52}\.nar(\.(xz|zst|bz2|gz))?)`,
	}
}

var (
	egressNameRE = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,127}$`)
	dnsLabelRE   = regexp.MustCompile(`^[a-z0-9_]([a-z0-9_-]{0,61}[a-z0-9_])?$`)
)

// Normalize validates the scan settings and canonicalizes the destination rules.
func (e Egress) Normalize() (Egress, error) {
	if e.MaxBodyBytes < 0 || e.MaxBodyBytes == math.MaxInt64 {
		return Egress{}, fmt.Errorf(
			"egress.max_body_bytes must be zero or a positive byte count below %d",
			int64(math.MaxInt64),
		)
	}
	normalized := Egress{MarkersFile: e.MarkersFile, MaxBodyBytes: e.MaxBodyBytes}
	if e.Decision != nil {
		decision := *e.Decision
		decision.Model = strings.TrimSpace(decision.Model)
		if decision.Model == "" {
			return Egress{}, fmt.Errorf("egress.decision.model is required")
		}
		if decision.Mode != DecisionShadow && decision.Mode != DecisionEnforce {
			return Egress{}, fmt.Errorf("egress.decision.mode must be shadow or enforce")
		}
		normalized.Decision = &decision
	}
	names := make(map[string]struct{}, len(e.Deny)+len(e.Tunnel)+len(e.AllowReads))
	for i, rule := range e.Deny {
		rule, err := normalizeDenyRule(rule)
		if err != nil {
			return Egress{}, fmt.Errorf("egress.deny[%d]: %w", i, err)
		}
		if err := addEgressName(names, rule.Name); err != nil {
			return Egress{}, fmt.Errorf("egress.deny[%d]: %w", i, err)
		}
		normalized.Deny = append(normalized.Deny, rule)
	}
	for i, rule := range e.AllowReads {
		rule, err := normalizeReadAllowRule(rule)
		if err != nil {
			return Egress{}, fmt.Errorf("egress.allow_reads[%d]: %w", i, err)
		}
		if err := addEgressName(names, rule.Name); err != nil {
			return Egress{}, fmt.Errorf("egress.allow_reads[%d]: %w", i, err)
		}
		normalized.AllowReads = append(normalized.AllowReads, rule)
	}
	tunnels := make(map[string]struct{}, len(e.Tunnel))
	for i, rule := range e.Tunnel {
		rule, err := normalizeTunnelRule(rule)
		if err != nil {
			return Egress{}, fmt.Errorf("egress.tunnel[%d]: %w", i, err)
		}
		if err := addEgressName(names, rule.Name); err != nil {
			return Egress{}, fmt.Errorf("egress.tunnel[%d]: %w", i, err)
		}
		target := net.JoinHostPort(rule.Host, strconv.Itoa(int(rule.Port)))
		if _, ok := tunnels[target]; ok {
			return Egress{}, fmt.Errorf("egress.tunnel[%d] repeats a tunnel destination", i)
		}
		tunnels[target] = struct{}{}
		normalized.Tunnel = append(normalized.Tunnel, rule)
	}
	return normalized, nil
}

func normalizeReadAllowRule(rule ReadAllowRule) (ReadAllowRule, error) {
	rule.Name = strings.TrimSpace(rule.Name)
	host, err := CanonicalDestinationHost(strings.TrimSpace(rule.Host))
	if err != nil {
		return ReadAllowRule{}, fmt.Errorf("host: %w", err)
	}
	rule.Host = host
	if len(rule.MatchPath) > 512 || !strings.HasPrefix(rule.MatchPath, "/") {
		return ReadAllowRule{}, fmt.Errorf(
			"match_path must start with / and contain at most 512 bytes",
		)
	}
	rule.path, err = regexp.Compile(rule.MatchPath)
	if err != nil {
		return ReadAllowRule{}, fmt.Errorf("match_path: %w", err)
	}
	rule.path.Longest()
	return rule, nil
}

func normalizeDenyRule(rule DenyRule) (DenyRule, error) {
	rule.Name = strings.TrimSpace(rule.Name)
	if len(rule.MatchHosts) == 0 {
		return DenyRule{}, fmt.Errorf("match_hosts must contain at least one host")
	}
	hosts := make([]string, 0, len(rule.MatchHosts))
	for i, raw := range rule.MatchHosts {
		name, wildcard := strings.CutPrefix(strings.TrimSpace(raw), "*.")
		host, err := CanonicalDestinationHost(name)
		if err != nil {
			return DenyRule{}, fmt.Errorf("match_hosts[%d]: %w", i, err)
		}
		if wildcard {
			if _, err := netip.ParseAddr(host); err == nil {
				return DenyRule{}, fmt.Errorf("match_hosts[%d]: wildcard requires a DNS name", i)
			}
			host = "*." + host
		}
		hosts = append(hosts, host)
	}
	slices.Sort(hosts)
	rule.MatchHosts = slices.Compact(hosts)
	if len(rule.Ports) == 0 {
		rule.Ports = []uint16{80, 443}
	} else {
		rule.Ports = slices.Clone(rule.Ports)
		slices.Sort(rule.Ports)
		if rule.Ports[0] == 0 {
			return DenyRule{}, fmt.Errorf("ports must be in the range 1–65535")
		}
		rule.Ports = slices.Compact(rule.Ports)
	}
	return rule, nil
}

func normalizeTunnelRule(rule TunnelRule) (TunnelRule, error) {
	rule.Name = strings.TrimSpace(rule.Name)
	host, err := CanonicalDestinationHost(strings.TrimSpace(rule.Host))
	if err != nil {
		return TunnelRule{}, fmt.Errorf("host: %w", err)
	}
	rule.Host = host
	if rule.Port == 0 {
		return TunnelRule{}, fmt.Errorf("port is required and must be in the range 1–65535")
	}
	rule.Reason = strings.TrimSpace(rule.Reason)
	if rule.Reason == "" {
		return TunnelRule{}, fmt.Errorf("reason is required")
	}
	return rule, nil
}

func addEgressName(names map[string]struct{}, name string) error {
	if !egressNameRE.MatchString(name) {
		return fmt.Errorf(
			"name must contain 1–128 letters, digits, dots, underscores or dashes and start with a letter or digit",
		)
	}
	if _, ok := names[name]; ok {
		return fmt.Errorf("name duplicates %q", name)
	}
	names[name] = struct{}{}
	return nil
}

// CanonicalDestinationHost returns the matching form of a DNS name or IP literal.
func CanonicalDestinationHost(host string) (string, error) {
	if addr, err := netip.ParseAddr(host); err == nil && addr.Zone() == "" {
		return addr.Unmap().String(), nil
	}
	ascii, err := idna.Punycode.ToASCII(strings.ToLower(host))
	ascii = strings.TrimSuffix(ascii, ".")
	if err == nil && len(ascii) <= 253 {
		for label := range strings.SplitSeq(ascii, ".") {
			if !dnsLabelRE.MatchString(label) {
				return "", fmt.Errorf("expected a DNS name or IP literal")
			}
		}
		if addr, err := netip.ParseAddr(ascii); err == nil {
			return addr.Unmap().String(), nil
		}
		return ascii, nil
	}
	return "", fmt.Errorf("expected a DNS name or IP literal")
}
