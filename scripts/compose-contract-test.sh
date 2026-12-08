#!/usr/bin/env bash
set -euo pipefail
SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"
# shellcheck source=scripts/lib/common.sh
source "${SCRIPT_DIR}/lib/common.sh"
ensure_repo_root
use_repo_tools
yq -o=json '.' compose.yaml | jq -e '
	def strict_bridge: {driver: "bridge", driver_opts: {isolate: "strict"}};
	def internal_bridge: (strict_bridge | .internal = true);
	.["x-podman"].in_pod == false and
	.networks == {
		backend: strict_bridge,
		egress: strict_bridge,
		execution: internal_bridge,
		control: internal_bridge
	} and
	(.services | map_values(.networks // [])) == {
		"q15-agent": ["backend", "control"],
		"q15-exec": ["execution", "control"],
		"q15-proxy": ["execution", "egress"],
		"q15-postgres": ["backend"],
		"q15-qdrant": ["backend"],
		"q15-ollama": ["backend"],
		"q15-tei": ["backend"],
		"q15-web": []
	} and
	.services["q15-proxy"].sysctls == {
		"net.ipv4.ip_forward": "0",
		"net.ipv6.conf.all.forwarding": "0"
	} and
	.services["q15-exec"].sysctls == {
		"net.ipv4.ip_forward": "0",
		"net.ipv6.conf.all.disable_ipv6": "1"
	} and
	.services["q15-agent"].sysctls == {
		"net.ipv4.ip_forward": "0",
		"net.ipv6.conf.all.forwarding": "0"
	} and
	.services["q15-web"].network_mode == "pasta:--splice-only" and
	(.services | del(.["q15-web"]) | all(.[]; has("network_mode") | not)) and
	(.services | del(.["q15-web"]) | all(.[]; has("ports") | not))
' >/dev/null || die "Compose network isolation contract failed"
yq -o=json '.' compose.yaml | jq -e '
	([.services | to_entries[] | select(any(.value.volumes[]?; .source == "q15_bridge")) | .key] | sort) == ["q15-agent", "q15-web"] and
	([.services | to_entries[] | select(any(.value.volumes[]?; .source == "q15_web_state")) | .key] | sort) == ["q15-web"] and
	([.services | to_entries[] | select(any(.value.volumes[]?; .source == "q15_egress_approval")) | .key] | sort) == ["q15-agent", "q15-proxy"] and
	([.services["q15-agent"].volumes[] | select(.source == "q15_egress_approval") | [.target, .read_only]]) == [["/run/q15-egress", true]] and
	([.services["q15-proxy"].volumes[] | select(.source == "q15_egress_approval") | [.target, (.read_only // false)]]) == [["/run/q15-egress", false]] and
	.services["q15-web"].environment.Q15_WEB_STATE_DIR == "/var/lib/q15-web" and
	(.services["q15-web"].environment | has("Q15_WEB_TOKEN") | not) and
	([.services["q15-web"].volumes[] | select(.source == "q15_web_state") | .target]) == ["/var/lib/q15-web"] and
	(.volumes | has("q15_web_state")) and
	([.services | to_entries[] | select(any(.value.volumes[]?; .source == "q15_memory")) | .key] | sort) == ["q15-agent", "q15-exec"] and
	([.services["q15-exec"].volumes[] | select(.source == "q15_memory") | .read_only]) == [true] and
	([.services["q15-agent"].volumes[] | select(.source == "q15_memory") | (.read_only // false)]) == [false] and
	([.services["q15-agent"].volumes[], .services["q15-web"].volumes[] | select(.source == "q15_bridge") | .target] | unique) == ["/run/q15"] and
	([.services["q15-agent"].volumes[] | select(.source == "q15_bridge") | (.read_only // false)]) == [false] and
	([.services["q15-web"].volumes[] | select(.source == "q15_bridge") | .read_only]) == [true] and
	.services["q15-web"].environment.Q15_WEB_BRIDGE == "unix:///run/q15/bridge.sock" and
	.services["q15-web"].user == "65532:1000" and
	.services["q15-web"].ports == ["127.0.0.1:8080:8080"] and
	.services["q15-agent"].group_add == ["1000"] and
	(.volumes | has("q15_bridge"))
' >/dev/null || die "Compose volume and socket contract failed"
yq -o=json '.' compose.yaml | jq -e '
	"./deploy/compose/markers.txt" as $markers_source |
	"/etc/q15/proxy/markers.txt" as $markers_target |
	(.services["q15-agent"].volumes | any(.type == "bind" and .read_only and
		.source == "./deploy/compose/agent-config.yaml" and .target == "/etc/q15/agent/config.yaml")) and
	(.services["q15-proxy"].volumes | any(.type == "bind" and .read_only and
		.source == "./deploy/compose/proxy-policy.yaml" and .target == "/etc/q15/proxy/policy.yaml")) and
	(.services["q15-proxy"].volumes | any(.type == "bind" and .read_only and
		.source == $markers_source and .target == $markers_target and .bind.create_host_path == false)) and
	(.services | del(.["q15-proxy"]) | all(.[]; all(.volumes[]?;
		.source != $markers_source and .target != $markers_target)))
' >/dev/null || die "local Podman configuration mounts must be read-only binds"
[[ $(yq '.agent.bridge.listen_target' deploy/compose/agent-config.yaml) == 'unix:///run/q15/bridge.sock' ]] || die "agent bridge config differs"
grep -Fq 'DefaultBridgeListenTarget = "unix:///run/q15/bridge.sock"' systems/agent/internal/config/config.go || die "agent socket default differs"
printf 'Compose network, socket and volume contracts passed\n'
